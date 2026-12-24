package drive

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const Chunk = 4 << 20
const prefix = ".panasms-drive-"

var (
	Invalid     = errors.New("invalid request")
	Conflict    = errors.New("revision conflict")
	Unavailable = errors.New("folder unavailable, check mount and permissions")
	Quota       = errors.New("insufficient space for version or upload")
	Reset       = errors.New("refresh snapshot before applying changes")
)

type Request struct {
	Op       string `json:"op"`
	Path     string `json:"path,omitempty"`
	To       string `json:"to,omitempty"`
	Revision string `json:"revision,omitempty"`
	Version  string `json:"version,omitempty"`
	Offset   int64  `json:"offset,omitempty"`
	Size     int64  `json:"size,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Data     []byte `json:"data,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
}

type Policy struct {
	MaxUploadGiB int `json:"maxUploadGiB"`
	BudgetGiB    int `json:"budgetGiB"`
	KeepVersions int `json:"keepVersions"`
}

func DefaultPolicy() Policy {
	return Policy{MaxUploadGiB: 64, BudgetGiB: 128}
}

func (p Policy) Valid() bool {
	return p.MaxUploadGiB >= 1 && p.MaxUploadGiB <= 64 &&
		p.BudgetGiB >= p.MaxUploadGiB && p.BudgetGiB <= 128 &&
		p.KeepVersions >= 0 && p.KeepVersions <= 1000
}

type Job struct {
	Home     string
	Root     string
	Identity string
	Device   string
	Request  Request
	Panel    bool
	Policy   Policy
}

type Result struct {
	Identity string        `json:"identity,omitempty"`
	Entry    *Entry        `json:"entry,omitempty"`
	Changes  []Entry       `json:"changes,omitempty"`
	Cursor   string        `json:"cursor,omitempty"`
	More     bool          `json:"more,omitempty"`
	Versions []Version     `json:"versions,omitempty"`
	History  []HistoryItem `json:"history,omitempty"`
	Used     int64         `json:"used"`
	Legacy   bool          `json:"legacy,omitempty"`
	Offset   int64         `json:"offset"`
	Done     bool          `json:"done,omitempty"`
	Data     []byte        `json:"data,omitempty"`
	SHA256   string        `json:"sha256,omitempty"`
}

func RandomID() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func digest(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }

func ValidID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 64 && err == nil && id == strings.ToLower(id)
}

func valid(path string) bool {
	if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\x00\\") || len(path) > 4095 || !utf8.ValidString(path) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".git" || strings.HasPrefix(part, ".panasms-") || len(part) > 255 {
			return false
		}
	}
	return true
}

type folder struct {
	home bool
	*os.File
	private *os.File
	device  string
	policy  Policy
}

func (f *folder) allowed(path string) bool {
	return valid(path) && !(f.home && strings.HasPrefix(path, "."))
}

func openAt(dir *os.File, name string, flags int, mode uint64) (*os.File, error) {
	if flags&unix.O_PATH == 0 {
		flags |= unix.O_NONBLOCK
	}
	fd, err := unix.Openat2(int(dir.Fd()), name, &unix.OpenHow{
		Flags: uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW),
		Mode:  mode, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func inspect(f *os.File) (unix.Statx_t, error) {
	var s unix.Statx_t
	err := unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &s)
	return s, err
}

func objectID(s unix.Statx_t) string {
	return digest(fmt.Sprint(s.Dev_major, s.Dev_minor, s.Ino, s.Btime.Sec, s.Btime.Nsec))
}

func openFolder(job Job) (*folder, string, error) {
	if !filepath.IsAbs(job.Root) || !valid(strings.TrimPrefix(job.Root, "/")) {
		return nil, "", Invalid
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, job.Root, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, "", Unavailable
	}
	root := os.NewFile(uintptr(fd), job.Root)
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	if unix.Faccessat(fd, ".", unix.R_OK|unix.W_OK|unix.X_OK, unix.AT_EACCESS) != nil {
		return nil, "", Unavailable
	}
	st, err := inspect(root)
	if err != nil {
		return nil, "", Unavailable
	}
	name := fmt.Sprintf("%s%d", prefix, os.Geteuid())
	if job.Identity == "" {
		if err := unix.Mkdirat(fd, name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, "", Unavailable
		}
	}
	private, err := openAt(root, name, unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, "", Unavailable
	}
	meta, err := inspect(private)
	id := digest(objectID(st) + objectID(meta))
	if err != nil || meta.Uid != uint32(os.Geteuid()) || meta.Mode&0777 != 0700 || job.Identity != "" && job.Identity != id {
		private.Close()
		return nil, "", Unavailable
	}
	f := &folder{job.Root == job.Home, root, private, job.Device, job.Policy}
	root = nil
	return f, id, nil
}

func Run(job Job) (Result, error) {
	if job.Policy == (Policy{}) {
		job.Policy = DefaultPolicy()
	}
	if !job.Policy.Valid() || job.Identity == "" && job.Request.Op != "" {
		return Result{}, Invalid
	}
	f, id, err := openFolder(job)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()
	defer f.private.Close()
	if job.Identity == "" || job.Panel && job.Request.Op == "check" {
		return Result{Identity: id}, nil
	}
	if err := unix.Flock(int(f.private.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return Result{}, Unavailable
	}
	r := job.Request
	if job.Panel && r.Op == "history" {
		return f.browseHistory(r)
	}
	var locks folderLocks
	defer locks.close()
	if r.Op == "changes" {
		if err = locks.parents(job.Root); err != nil {
			return Result{}, err
		}
		return f.changes(r.Cursor)
	}
	if !f.allowed(r.Path) || r.Op == "move" && !f.allowed(r.To) || r.Revision != "" && !ValidID(r.Revision) {
		return Result{}, Invalid
	}
	if err = locks.access(job); err != nil {
		return Result{}, err
	}
	parent, err := openAt(f.File, filepath.Dir(r.Path), unix.O_DIRECTORY, 0)
	if err != nil {
		return Result{}, Unavailable
	}
	defer parent.Close()
	switch r.Op {
	case "read":
		return f.read(r)
	case "upload", "status", "cancel", "commit":
		return f.upload(parent, r)
	case "versions":
		return f.versions(r)
	case "restore":
		return f.restore(parent, r)
	case "delete", "move", "mkdir":
		return f.mutate(parent, r)
	}
	return Result{}, Invalid
}

func (f *folder) read(r Request) (Result, error) {
	file, err := openAt(f.File, r.Path, unix.O_RDONLY, 0)
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	e, err := entry(file, r.Path)
	if err != nil {
		return Result{}, err
	}
	if e.Directory || r.Offset < 0 || r.Offset > e.Size {
		return Result{}, Invalid
	}
	if e.Revision != r.Revision {
		return Result{}, Conflict
	}
	b := make([]byte, min(Chunk, e.Size-r.Offset))
	if _, err = file.ReadAt(b, r.Offset); err != nil {
		return Result{}, err
	}
	after, err := entry(file, r.Path)
	if err != nil || after.Revision != e.Revision {
		return Result{}, Conflict
	}
	end := r.Offset + int64(len(b))
	return Result{Entry: &e, Offset: end, Done: end == e.Size, Data: b, SHA256: fmt.Sprintf("%x", sha256.Sum256(b))}, nil
}

func ErrorStatus(err error) (int, string) {
	switch {
	case err == nil:
		return 200, ""
	case errors.Is(err, Invalid), errors.Is(err, unix.ELOOP), errors.Is(err, unix.EXDEV):
		return 400, Invalid.Error()
	case errors.Is(err, fs.ErrPermission):
		return 403, "access denied"
	case errors.Is(err, fs.ErrNotExist):
		return 404, "file unavailable"
	case errors.Is(err, Conflict), errors.Is(err, fs.ErrExist), errors.Is(err, unix.ENOTEMPTY):
		return 409, Conflict.Error()
	case errors.Is(err, Reset):
		return 410, Reset.Error()
	case errors.Is(err, Quota), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return 507, Quota.Error()
	default:
		return 503, Unavailable.Error()
	}
}

func Decode(in io.Reader, v any) error {
	d := json.NewDecoder(in)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return Invalid
	}
	return nil
}
