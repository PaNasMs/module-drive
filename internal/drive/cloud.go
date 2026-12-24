package drive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Cloud Sync holds an exclusive flock on its task directory while updating
// local files. A Drive root can be above, equal to or below that directory.
func share(dir *os.File) error {
	if unix.Flock(int(dir.Fd()), unix.LOCK_SH|unix.LOCK_NB) != nil {
		return Unavailable
	}
	return nil
}

type folderLocks []*os.File

func (locks *folderLocks) close() {
	for _, dir := range *locks {
		dir.Close()
	}
}

func (locks *folderLocks) parents(path string) error {
	for name := filepath.Dir(path); name != "/"; name = filepath.Dir(name) {
		fd, err := unix.Openat2(unix.AT_FDCWD, name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
		// A search-only ancestor cannot be a Cloud Sync root for this user.
		if errors.Is(err, unix.EACCES) {
			continue
		}
		if err != nil {
			return Unavailable
		}
		dir := os.NewFile(uintptr(fd), name)
		*locks = append(*locks, dir)
		if err = share(dir); err != nil {
			return err
		}
	}
	return nil
}

// Query only local paths and directions over the owner's private worker
// socket. The worker runs with the same uid as this process.
func cloudRoots(socket string) (map[string]string, error) {
	if _, err := os.Lstat(socket); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return nil, Unavailable
	}
	defer conn.Close()
	if conn.SetDeadline(time.Now().Add(2*time.Second)) != nil || json.NewEncoder(conn).Encode(map[string]string{"mode": "sync-roots"}) != nil {
		return nil, Unavailable
	}
	var roots map[string]string
	if Decode(io.LimitReader(conn, 1<<20), &roots) != nil || roots == nil {
		return nil, Unavailable
	}
	for root, mode := range roots {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root || (mode != "github" && mode != "download" && mode != "upload" && mode != "both") {
			return nil, Unavailable
		}
	}
	return roots, nil
}

func checkCloud(roots map[string]string, path string) error {
	for root, mode := range roots {
		// Moving a task root or one of its parents would detach it from its history.
		if path == root || strings.HasPrefix(root, path+"/") {
			return Conflict
		}
		if (mode == "github" || mode == "download") && strings.HasPrefix(path, root+"/") {
			return os.ErrPermission
		}
	}
	return nil
}

func (locks *folderLocks) access(job Job) error {
	r := job.Request
	path := filepath.Join(job.Root, r.Path)
	if err := locks.parents(path); err != nil {
		return err
	}
	switch r.Op {
	case "upload", "commit", "move", "mkdir", "restore", "delete":
		roots, err := cloudRoots(fmt.Sprintf("/var/lib/panasms-cloud-sync/%d/worker.sock", os.Geteuid()))
		if err != nil {
			return err
		}
		if err = checkCloud(roots, path); err != nil {
			return err
		}
		if r.Op == "move" {
			dst := filepath.Join(job.Root, r.To)
			if err = checkCloud(roots, dst); err != nil {
				return err
			}
			return locks.parents(dst)
		}
	}
	return nil
}
