package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PaNasMs/module-drive/internal/drive"
	"github.com/PaNasMs/module-sdk/auth"
	"github.com/PaNasMs/module-sdk/modulehost"
	"github.com/PaNasMs/module-sdk/userfiles"
)

type reply struct {
	Status int    `json:"status"`
	Error  string `json:"error,omitempty"`
	drive.Result
}

func worker() {
	if os.Geteuid() == 0 {
		os.Exit(1)
	}
	mask, err := userfiles.DefaultUmask()
	if err != nil {
		os.Exit(1)
	}
	syscall.Umask(mask)
	var job drive.Job
	if drive.Decode(os.Stdin, &job) != nil {
		os.Exit(1)
	}
	result, err := drive.Run(job)
	status, message := drive.ErrorStatus(err)
	if json.NewEncoder(os.Stdout).Encode(reply{status, message, result}) != nil {
		os.Exit(1)
	}
}

func run(ctx context.Context, id auth.Identity, job drive.Job) (reply, error) {
	u, err := user.Lookup(id.Username)
	if err != nil || id.UID <= 0 || u.Uid != strconv.Itoa(id.UID) {
		return reply{}, drive.Unavailable
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return reply{}, err
	}
	groups, err := u.GroupIds()
	if err != nil {
		return reply{}, err
	}
	cred := &syscall.Credential{Uid: uint32(id.UID), Gid: uint32(gid)}
	for _, g := range groups {
		n, err := strconv.ParseUint(g, 10, 32)
		if err != nil {
			return reply{}, err
		}
		cred.Groups = append(cred.Groups, uint32(n))
	}
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/proc/self/exe", "worker")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred, Pdeathsig: syscall.SIGKILL}
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if filepath.Dir(job.Root) == "/home" && job.Root != u.HomeDir {
		return reply{}, drive.Invalid
	}
	job.Home = u.HomeDir
	raw, err := json.Marshal(job)
	if err != nil {
		return reply{}, err
	}
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.Output()
	if err != nil {
		return reply{}, err
	}
	var v reply
	if json.Unmarshal(out, &v) != nil || v.Status < 200 || v.Status > 599 {
		return reply{}, drive.Unavailable
	}
	return v, nil
}

type server struct {
	dir      string
	lookup   func(string) (auth.Identity, error)
	execute  func(context.Context, auth.Identity, drive.Job) (reply, error)
	mu       sync.RWMutex
	devices  map[string]grant
	accounts map[string]account
	logMu    sync.Mutex
}

type device struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Folder  string `json:"folder"`
	Created int64  `json:"created"`
}

type grant struct {
	Device   device
	Owner    auth.Identity
	Identity string
}

func sameOwner(a, b auth.Identity) bool {
	return a.Username == b.Username && a.UID == b.UID && a.Principal == b.Principal && a.Created == b.Created
}

func load(dir string) (*server, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, drive.Unavailable
	}
	s := &server{dir: dir, devices: map[string]grant{}, execute: run}
	raw, err := os.ReadFile(filepath.Join(dir, "devices.json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil && (json.Unmarshal(raw, &s.devices) != nil || s.devices == nil) {
		return nil, drive.Unavailable
	}
	for key, g := range s.devices {
		if !drive.ValidID(key) || !drive.ValidID(g.Identity) || !drive.ValidID(g.Device.ID) || g.Owner.UID <= 0 {
			return nil, drive.Unavailable
		}
	}
	if err := s.loadAccounts(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *server) save(next map[string]grant) error {
	return s.persist("devices.json", next, func() { s.devices = next })
}

func (s *server) persist(name string, state any, commit func()) error {
	file, err := os.CreateTemp(s.dir, "drive-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err = json.NewEncoder(file).Encode(state); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), filepath.Join(s.dir, name)); err != nil {
		return err
	}
	if commit != nil {
		commit()
	}
	parent, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func send(w http.ResponseWriter, status int, data any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, status int, message string) {
	send(w, status, map[string]string{"error": message})
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if (r.URL.Path == "/sync" || r.URL.Path == "/authorize") && r.Method == "POST" {
		s.sync(w, r)
		return
	}
	id, err := s.lookup(r.URL.Query().Get("user"))
	if err != nil {
		fail(w, 403, "access denied")
		return
	}
	switch r.URL.Path {
	case "/devices":
		s.devicesAPI(w, r, id)
		return
	case "/panel":
		if r.Method == "GET" {
			s.panelAPI(w, id)
			return
		}
	case "/folders":
		if r.Method == "POST" || r.Method == "DELETE" {
			s.foldersAPI(w, r, id)
			return
		}
	case "/settings":
		if r.Method == "POST" {
			s.settingsAPI(w, r, id)
			return
		}
	case "/history", "/restore":
		if r.Method == "POST" {
			s.versionsAPI(w, r, id)
			return
		}
	default:
		fail(w, 404, "unknown route")
		return
	}
	fail(w, 405, "unsupported method")
}

func (s *server) sync(w http.ResponseWriter, r *http.Request) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !drive.ValidID(secret) || len(r.Header.Values("Authorization")) != 1 || r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Cookie")) != 0 {
		fail(w, 401, "device unavailable")
		return
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))
	// Revocation waits for accepted work. No subsequent request may start with a stale grant.
	s.mu.RLock()
	defer s.mu.RUnlock()
	g, ok := s.devices[key]
	if !ok {
		fail(w, 401, "device unavailable")
		return
	}
	id, err := s.lookup(g.Owner.Username)
	if err != nil || !sameOwner(id, g.Owner) || id.Epoch != g.Owner.Epoch {
		fail(w, 403, "account access changed")
		return
	}
	if r.URL.Path == "/authorize" {
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			fail(w, 400, "expected an empty request")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var request drive.Request
	if drive.Decode(http.MaxBytesReader(w, r.Body, 6<<20), &request) != nil {
		fail(w, 400, "invalid sync request")
		return
	}
	if len(request.Path) > 4095 || request.Op == "history" || request.Op == "check" {
		fail(w, 400, "invalid sync request")
		return
	}
	s.operation(w, r, id, drive.Job{Root: g.Device.Folder, Identity: g.Identity, Device: g.Device.ID, Policy: s.account(id).Settings, Request: request}, g.Device.Name)
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "worker" {
		worker()
		return
	}
	s, err := load("/var/lib/panasms-drive")
	if err != nil {
		log.Fatal(err)
	}
	modulehost.Serve("drive", func(allowed map[string]bool) http.Handler {
		s.lookup = func(username string) (auth.Identity, error) { return auth.LookupPanel(username, allowed) }
		return s
	})
}
