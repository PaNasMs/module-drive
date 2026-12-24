package drive

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const maxSize = 64 << 30

func verify(file *os.File, r Request) error {
	e, err := entry(file, r.Path)
	if err != nil || e.Directory || e.Size != r.Size {
		return Conflict
	}
	h := sha256.New()
	if _, err = io.CopyN(h, file, e.Size); err != nil {
		return err
	}
	after, err := entry(file, r.Path)
	if err != nil || after.Revision != e.Revision || fmt.Sprintf("%x", h.Sum(nil)) != r.SHA256 {
		return Conflict
	}
	return nil
}

func (f *folder) upload(parent *os.File, r Request) (Result, error) {
	if !ValidID(r.SHA256) || r.Size < 0 || r.Size > maxSize || r.Offset < 0 || r.Offset > r.Size || len(r.Data) > Chunk ||
		r.Op == "upload" && (len(r.Data) == 0 || int64(len(r.Data)) > r.Size-r.Offset) ||
		r.Op != "upload" && len(r.Data) != 0 {
		return Result{}, Invalid
	}
	key := digest(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%s", f.device, r.Path, r.Revision, r.Size, r.SHA256))
	staging := "u-" + key
	fd := int(f.private.Fd())
	if r.Op == "cancel" {
		err := unix.Unlinkat(fd, staging, 0)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Result{}, err
		}
		return Result{Done: true}, f.private.Sync()
	}
	if r.Op != "status" && r.Size > int64(f.policy.MaxUploadGiB)<<30 {
		return Result{}, Quota
	}
	file, err := openAt(f.private, staging, unix.O_RDWR, 0)
	newFile := errors.Is(err, fs.ErrNotExist)
	if newFile {
		if r.Op == "status" || r.Op == "commit" {
			dst, openErr := openAt(parent, filepath.Base(r.Path), unix.O_RDONLY, 0)
			if openErr == nil {
				defer dst.Close()
				before, err := entry(dst, r.Path)
				if err == nil && verify(dst, r) == nil {
					result, err := published(parent, r.Path)
					if err != nil || result.Entry.Revision != before.Revision {
						return Result{}, Conflict
					}
					return result, nil
				}
			}
		}
		if r.Op == "status" {
			return Result{}, nil
		}
		if r.Offset != 0 || r.Op == "commit" && r.Size != 0 {
			return Result{}, Conflict
		}
		if _, err = expected(parent, r); err != nil {
			return Result{}, err
		}
		if err = f.reserve(int64(len(r.Data)), true); err != nil {
			return Result{}, err
		}
		file, err = openAt(f.private, staging, unix.O_CREAT|unix.O_EXCL|unix.O_RDWR, 0600)
	}
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	e, err := entry(file, staging)
	if err != nil || e.Directory || e.Size > r.Size {
		return Result{}, Conflict
	}
	switch r.Op {
	case "status":
		return Result{Offset: e.Size}, nil
	case "upload":
		if r.Offset != e.Size {
			return Result{}, Conflict
		}
		if !newFile {
			if err = f.reserve(int64(len(r.Data)), false); err != nil {
				return Result{}, err
			}
		}
		if _, err = file.WriteAt(r.Data, r.Offset); err != nil {
			return Result{}, err
		}
		if err = file.Sync(); err != nil {
			return Result{}, err
		}
		if err = f.private.Sync(); err != nil {
			return Result{}, err
		}
		return Result{Offset: r.Offset + int64(len(r.Data))}, nil
	case "commit":
		if err = verify(file, r); err != nil {
			return Result{}, err
		}
		if err = file.Sync(); err != nil {
			return Result{}, err
		}
		saved, err := current(f.private, staging)
		if err != nil || saved.Revision != e.Revision {
			return Result{}, Conflict
		}
		return f.publish(parent, r, staging)
	}
	return Result{}, Invalid
}
