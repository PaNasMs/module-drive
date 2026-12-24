package drive

import (
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Entry struct {
	Path      string `json:"path"`
	ID        string `json:"id"`
	Revision  string `json:"revision"`
	Size      int64  `json:"size"`
	Modified  int64  `json:"modifiedNs"`
	Directory bool   `json:"directory"`
	Deleted   bool   `json:"deleted,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
}

func entry(file *os.File, path string) (Entry, error) {
	st, err := inspect(file)
	if err != nil {
		return Entry{}, err
	}
	dir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	if !dir && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1) {
		return Entry{}, Invalid
	}
	id := objectID(st)
	rev := digest(fmt.Sprintf("%s:%d:%v:%v:%d", id, st.Size, st.Mtime, st.Ctime, st.Mode))
	return Entry{Path: path, ID: id, Revision: rev, Directory: dir, Size: int64(st.Size), Modified: st.Mtime.Sec*1e9 + int64(st.Mtime.Nsec)}, nil
}

type index struct {
	Generation string
	Last       uint64
	Entries    map[string]Entry
}

const maxEntries = 100000
const maxIndex = 96 << 20

func (f *folder) loadIndex() (index, error) {
	file, err := openAt(f.private, "index", unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return index{RandomID(), 0, map[string]Entry{}}, nil
	}
	if err != nil {
		return index{}, err
	}
	defer file.Close()
	var idx index
	if Decode(io.LimitReader(file, maxIndex+1), &idx) != nil || !ValidID(idx.Generation) || idx.Entries == nil {
		return index{}, Unavailable
	}
	return idx, nil
}

func (f *folder) saveIndex(idx index) error {
	raw, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	if len(raw) > maxIndex {
		return Quota
	}
	fd := int(f.private.Fd())
	name := "index-" + RandomID()
	file, err := openAt(f.private, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	defer unix.Unlinkat(fd, name, 0)
	if _, err = file.Write(raw); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = unix.Renameat(fd, name, fd, "index"); err != nil {
		return err
	}
	return f.private.Sync()
}

func (idx *index) record(e Entry) {
	idx.Last++
	e.Seq = idx.Last
	idx.Entries[e.Path] = e
}

// A partial walk can never authorize deletions. Publish only a complete scan.
func (f *folder) scan(dir *os.File, base string, idx *index, seen map[string]bool) error {
	if err := share(dir); err != nil {
		return err
	}
	before, err := inspect(dir)
	if err != nil {
		return err
	}
	for {
		names, err := dir.Readdirnames(256)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			if name == ".git" || strings.HasPrefix(name, ".panasms-") || f.home && base == "" && strings.HasPrefix(name, ".") {
				continue
			}
			path := filepath.Join(base, name)
			if !valid(path) {
				return Invalid
			}
			if len(seen) >= maxEntries {
				return Quota
			}
			file, err := openAt(dir, name, unix.O_PATH, 0)
			if err != nil {
				return Unavailable
			}
			e, err := entry(file, path)
			file.Close()
			if err != nil {
				return err
			}
			seen[path] = true
			if old, ok := idx.Entries[path]; !ok || old.Deleted || old.Revision != e.Revision {
				idx.record(e)
			}
			if e.Directory {
				child, err := openAt(dir, name, unix.O_DIRECTORY, 0)
				if err != nil {
					return Unavailable
				}
				err = f.scan(child, path, idx, seen)
				child.Close()
				if err != nil {
					return err
				}
			}
		}
	}
	after, err := inspect(dir)
	if err != nil || before.Ctime != after.Ctime {
		return Unavailable
	}
	return nil
}

func (f *folder) changes(cursor string) (Result, error) {
	idx, err := f.loadIndex()
	if err != nil {
		return Result{}, err
	}
	// A change of visibility must never be published as a user deletion.
	for path := range idx.Entries {
		if !f.allowed(path) {
			idx = index{RandomID(), 0, map[string]Entry{}}
			if cursor != "" {
				return Result{}, Reset
			}
			break
		}
	}
	var since uint64
	if cursor != "" {
		gen, n, ok := strings.Cut(cursor, ":")
		since, err = strconv.ParseUint(n, 10, 64)
		if !ok || err != nil || gen != idx.Generation || since > idx.Last {
			return Result{}, Reset
		}
	}
	previous := idx.Last
	seen := map[string]bool{}
	if err = f.scan(f.File, "", &idx, seen); err != nil {
		return Result{}, err
	}
	for path, e := range idx.Entries {
		if !seen[path] && !e.Deleted {
			e.Deleted = true
			idx.record(e)
		}
	}
	if len(idx.Entries) > maxEntries*3/2 {
		idx.Generation = RandomID()
		for path, e := range idx.Entries {
			if e.Deleted {
				delete(idx.Entries, path)
			}
		}
		if err = f.saveIndex(idx); err != nil {
			return Result{}, err
		}
		return Result{}, Reset
	}
	if previous != idx.Last || idx.Last == 0 {
		if err = f.saveIndex(idx); err != nil {
			return Result{}, err
		}
	}
	entries := make([]Entry, 0)
	for _, e := range idx.Entries {
		if e.Seq > since {
			entries = append(entries, e)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Seq < entries[j].Seq })
	const page = 512
	more := len(entries) > page
	if more {
		entries = entries[:page]
	}
	last := idx.Last
	if more {
		last = entries[page-1].Seq
	}
	return Result{Changes: entries, More: more, Cursor: fmt.Sprintf("%s:%d", idx.Generation, last)}, nil
}
