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

func (f *folder) history(path string) ([]Version, int64, error) {
	dir, err := openAt(f.private, ".", unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, 0, err
	}
	defer dir.Close()
	var total int64
	count := 0
	key := digest(path)
	var versions []Version
	for {
		names, err := dir.Readdirnames(256)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		for _, name := range names {
			if !strings.HasPrefix(name, "v-") && !strings.HasPrefix(name, "u-") {
				continue
			}
			var s unix.Stat_t
			if err = unix.Fstatat(int(dir.Fd()), name, &s, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return nil, 0, err
			}
			count++
			if count > 32768 || s.Size < 0 || s.Size > (1<<62)-total {
				return nil, 0, Quota
			}
			total += s.Size
			parts := strings.Split(name, "-")
			if len(parts) != 4 || parts[0] != "v" || parts[1] != key || !ValidID(parts[3]) {
				continue
			}
			saved, err := strconv.ParseInt(parts[2], 10, 64)
			if err != nil {
				continue
			}
			versions = append(versions, Version{parts[3], saved, s.Size})
		}
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Saved > versions[j].Saved })
	return versions, total, nil
}

const historyBudget = 128 << 30

func (f *folder) reserve(bytes int64) error {
	_, used, err := f.history("")
	if err != nil {
		return err
	}
	if bytes > historyBudget-used {
		return Quota
	}
	return nil
}

func (f *folder) versions(r Request) (Result, error) {
	list, _, err := f.history(r.Path)
	return Result{Versions: list}, err
}

func versionName(path string, v Version) string {
	return fmt.Sprintf("v-%s-%d-%s", digest(path), v.Saved, v.ID)
}

func (f *folder) restore(parent *os.File, r Request) (Result, error) {
	list, _, err := f.history(r.Path)
	if err != nil {
		return Result{}, err
	}
	for _, v := range list {
		if v.ID != r.Version {
			continue
		}
		name := versionName(r.Path, v)
		source, err := openAt(f.private, name, unix.O_RDONLY, 0)
		if err != nil {
			return Result{}, err
		}
		defer source.Close()
		e, err := entry(source, r.Path)
		if err != nil || e.Directory {
			return Result{}, Invalid
		}
		if err = f.reserve(e.Size); err != nil {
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
		if err = f.reserve(old.Size - replacing); err != nil {
			return Result{}, err
		}
		if _, err = expected(parent, r); err != nil {
			return Result{}, err
		}
		archived := versionName(r.Path, Version{ID: RandomID(), Saved: time.Now().UnixNano()})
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
