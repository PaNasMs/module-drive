package drive

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type Version struct {
	ID    string `json:"id"`
	Saved int64  `json:"saved"`
	Size  int64  `json:"size"`
}

type HistoryItem struct {
	Version
	Path        string `json:"path"`
	Revision    string `json:"revision"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type archive struct {
	Version
	key string
}

const maxStoredFiles = 32768

type inventory struct {
	versions []archive
	used     int64
	count    int
}

func (f *folder) inventory(path string, list bool) (inventory, error) {
	dir, err := openAt(f.private, ".", unix.O_DIRECTORY, 0)
	if err != nil {
		return inventory{}, err
	}
	defer dir.Close()
	var total int64
	count := 0
	key := digest(path)
	var versions []archive
	for {
		names, err := dir.Readdirnames(256)
		if err == io.EOF {
			break
		}
		if err != nil {
			return inventory{}, err
		}
		for _, name := range names {
			if !strings.HasPrefix(name, "v-") && !strings.HasPrefix(name, "u-") {
				continue
			}
			var s unix.Stat_t
			if err = unix.Fstatat(int(dir.Fd()), name, &s, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return inventory{}, err
			}
			count++
			if count > maxStoredFiles || s.Size < 0 || s.Size > (1<<62)-total {
				return inventory{}, Quota
			}
			total += s.Size
			if !list || s.Mode&unix.S_IFMT != unix.S_IFREG || s.Nlink != 1 {
				continue
			}
			parts := strings.Split(name, "-")
			if len(parts) != 4 || parts[0] != "v" || !ValidID(parts[1]) || path != "" && parts[1] != key || !ValidID(parts[3]) {
				continue
			}
			saved, err := strconv.ParseInt(parts[2], 10, 64)
			if err != nil || saved <= 0 || strconv.FormatInt(saved, 10) != parts[2] {
				continue
			}
			versions = append(versions, archive{Version{parts[3], saved, s.Size}, parts[1]})
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		if versions[i].Saved == versions[j].Saved {
			return versions[i].ID > versions[j].ID
		}
		return versions[i].Saved > versions[j].Saved
	})
	return inventory{versions, total, count}, nil
}

func (f *folder) reserve(bytes int64, addingFile bool) error {
	stored, err := f.inventory("", false)
	if err != nil {
		return err
	}
	if (addingFile && stored.count >= maxStoredFiles) || bytes > (int64(f.policy.BudgetGiB)<<30)-stored.used {
		return Quota
	}
	return nil
}

func (f *folder) versions(r Request) (Result, error) {
	stored, err := f.inventory(r.Path, true)
	result := Result{}
	for _, v := range stored.versions {
		result.Versions = append(result.Versions, v.Version)
	}
	return result, err
}

func versionName(path string, v Version) string {
	return fmt.Sprintf("v-%s-%d-%s", digest(path), v.Saved, v.ID)
}

// Archive filenames contain only a digest. Commit the path before moving any
// bytes so a crash cannot leave a newly deleted file without its original name.
func (f *folder) rememberPath(path string) error {
	fd := int(f.private.Fd())
	temp := "name-" + RandomID()
	file, err := openAt(f.private, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	defer unix.Unlinkat(fd, temp, 0)
	if _, err = file.WriteString(path); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = unix.Renameat(fd, temp, fd, "p-"+digest(path)); err != nil {
		return err
	}
	return f.private.Sync()
}

func (f *folder) savedPath(key string) string {
	file, err := openAt(f.private, "p-"+key, unix.O_RDONLY, 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	e, err := entry(file, "")
	if err != nil || e.Directory || e.Size > 4095 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(file, 4096))
	path := string(data)
	if err != nil || !valid(path) || digest(path) != key {
		return ""
	}
	return path
}

func (f *folder) browseHistory(r Request) (Result, error) {
	if r.Offset < 0 || r.Path != "" && !valid(r.Path) {
		return Result{}, Invalid
	}
	stored, err := f.inventory(r.Path, true)
	if err != nil {
		return Result{}, err
	}
	list := stored.versions
	start := min(r.Offset, int64(len(list)))
	end := min(start+64, int64(len(list)))
	result := Result{Used: stored.used, Offset: end, More: end < int64(len(list))}
	for _, v := range list[start:end] {
		path := r.Path
		if path == "" {
			path = f.savedPath(v.key)
			if path == "" {
				result.Legacy = true
				continue
			}
		}
		item := HistoryItem{Version: v.Version, Path: path}
		parent, err := openAt(f.File, filepath.Dir(path), unix.O_DIRECTORY, 0)
		if err != nil {
			item.Unavailable = true
		} else {
			e, err := current(parent, path)
			parent.Close()
			item.Unavailable = e.Directory || err != nil && !errors.Is(err, fs.ErrNotExist)
			item.Revision = e.Revision
		}
		result.History = append(result.History, item)
	}
	return result, nil
}

// Keep the newest archive even when the clock moves backwards. Cleanup is
// best effort because the requested change is already durable.
func (f *folder) prune(path string, saved Version) {
	keep := f.policy.KeepVersions
	if keep == 0 {
		return
	}
	stored, err := f.inventory(path, true)
	list := stored.versions
	if err != nil || len(list) <= keep || list[0].ID != saved.ID {
		return
	}
	for _, v := range list[keep:] {
		if v.Saved < saved.Saved {
			_ = unix.Unlinkat(int(f.private.Fd()), versionName(path, v.Version), 0)
		}
	}
	_ = f.private.Sync()
}

func (f *folder) restore(parent *os.File, r Request) (Result, error) {
	if _, err := expected(parent, r); err != nil {
		return Result{}, err
	}
	stored, err := f.inventory(r.Path, true)
	if err != nil {
		return Result{}, err
	}
	for _, v := range stored.versions {
		if v.ID != r.Version {
			continue
		}
		name := versionName(r.Path, v.Version)
		source, err := openAt(f.private, name, unix.O_RDONLY, 0)
		if err != nil {
			return Result{}, err
		}
		defer source.Close()
		e, err := entry(source, r.Path)
		if err != nil || e.Directory {
			return Result{}, Invalid
		}
		if err = f.reserve(e.Size, true); err != nil {
			return Result{}, err
		}
		staging := "u-" + RandomID()
		out, err := openAt(f.private, staging, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
		if err != nil {
			return Result{}, err
		}
		defer out.Close()
		defer unix.Unlinkat(int(f.private.Fd()), staging, 0)
		if _, err = io.CopyN(out, source, e.Size); err != nil {
			return Result{}, err
		}
		after, err := entry(source, r.Path)
		if err != nil || after.Revision != e.Revision {
			return Result{}, Conflict
		}
		if err = out.Sync(); err != nil {
			return Result{}, err
		}
		return f.publish(parent, r, staging)
	}
	return Result{}, fs.ErrNotExist
}

func current(parent *os.File, path string) (Entry, error) {
	file, err := openAt(parent, filepath.Base(path), unix.O_PATH, 0)
	if err != nil {
		return Entry{}, err
	}
	defer file.Close()
	return entry(file, path)
}

func expected(parent *os.File, r Request) (Entry, error) {
	old, err := current(parent, r.Path)
	if errors.Is(err, fs.ErrNotExist) {
		if r.Revision != "" {
			return Entry{}, Conflict
		}
		return Entry{}, nil
	}
	if err != nil {
		return Entry{}, err
	}
	if old.Revision != r.Revision {
		return Entry{}, Conflict
	}
	return old, nil
}

func (f *folder) publish(parent *os.File, r Request, staging string) (Result, error) {
	old, err := expected(parent, r)
	if err != nil {
		return Result{}, err
	}
	if old.Directory {
		return Result{}, Conflict
	}
	p, d := int(parent.Fd()), int(f.private.Fd())
	name := filepath.Base(r.Path)
	var saved Version
	if old.ID == "" {
		if staging == "" {
			return Result{}, Conflict
		}
		if err = unix.Renameat2(d, staging, p, name, unix.RENAME_NOREPLACE); err != nil {
			return Result{}, err
		}
	} else {
		var replacing int64
		if staging != "" {
			staged, err := current(f.private, staging)
			if err != nil {
				return Result{}, err
			}
			replacing = staged.Size
		}
		if err = f.reserve(old.Size-replacing, staging == ""); err != nil {
			return Result{}, err
		}
		if err = f.rememberPath(r.Path); err != nil {
			return Result{}, err
		}
		if _, err = expected(parent, r); err != nil {
			return Result{}, err
		}
		saved = Version{ID: RandomID(), Saved: time.Now().UnixNano()}
		archived := versionName(r.Path, saved)
		if staging == "" {
			err = unix.Renameat2(p, name, d, archived, unix.RENAME_NOREPLACE)
		} else {
			// Use a recovery name first. After exchange even a crash leaves the displaced bytes in history.
			if err = unix.Renameat2(d, staging, d, archived, unix.RENAME_NOREPLACE); err != nil {
				return Result{}, err
			}
			if err = f.private.Sync(); err != nil {
				return Result{}, err
			}
			err = unix.Renameat2(d, archived, p, name, unix.RENAME_EXCHANGE)
		}
		if err != nil {
			return Result{}, err
		}
		moved, err := current(f.private, archived)
		if err != nil || moved.ID != old.ID || moved.Size != old.Size || moved.Modified != old.Modified {
			return Result{}, Conflict
		}
	}
	if err = parent.Sync(); err != nil {
		return Result{}, err
	}
	if err = f.private.Sync(); err != nil {
		return Result{}, err
	}
	if saved.ID != "" {
		f.prune(r.Path, saved)
	}
	if staging == "" {
		return Result{Done: true}, nil
	}
	return published(parent, r.Path)
}

func published(parent *os.File, path string) (Result, error) {
	e, err := current(parent, path)
	if err != nil {
		return Result{}, err
	}
	return Result{Entry: &e, Offset: e.Size, Done: true}, nil
}

func (f *folder) mutate(parent *os.File, r Request) (Result, error) {
	e, err := expected(parent, r)
	if err != nil {
		return Result{}, err
	}
	name := filepath.Base(r.Path)
	fd := int(parent.Fd())
	switch r.Op {
	case "mkdir":
		if r.Revision != "" {
			return Result{}, Invalid
		}
		if err = unix.Mkdirat(fd, name, 0777); err != nil {
			return Result{}, err
		}
		if err = parent.Sync(); err != nil {
			return Result{}, err
		}
		return published(parent, r.Path)
	case "move":
		if !valid(r.To) || r.Revision == "" {
			return Result{}, Invalid
		}
		dst, err := openAt(f.File, filepath.Dir(r.To), unix.O_DIRECTORY, 0)
		if err != nil {
			return Result{}, err
		}
		defer dst.Close()
		if err = unix.Renameat2(fd, name, int(dst.Fd()), filepath.Base(r.To), unix.RENAME_NOREPLACE); err != nil {
			return Result{}, err
		}
		if err = parent.Sync(); err != nil {
			return Result{}, err
		}
		if err = dst.Sync(); err != nil {
			return Result{}, err
		}
		result, err := published(dst, r.To)
		if err == nil && result.Entry.ID != e.ID {
			return Result{}, Conflict
		}
		return result, err
	case "delete":
		if r.Revision == "" {
			return Result{}, Invalid
		}
		if !e.Directory {
			return f.publish(parent, r, "")
		}
		if err = unix.Unlinkat(fd, name, unix.AT_REMOVEDIR); err != nil {
			return Result{}, err
		}
		return Result{Done: true}, parent.Sync()
	}
	return Result{}, Invalid
}
