package drive

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func testJob(t *testing.T) Job {
	t.Helper()
	root := t.TempDir()
	enrolled, err := Run(Job{Root: root})
	if err != nil || !ValidID(enrolled.Identity) {
		t.Fatalf("enrollment: %+v, %v", enrolled, err)
	}
	return Job{Root: root, Identity: enrolled.Identity, Device: RandomID()}
}

func runRequest(t *testing.T, job Job, request Request) Result {
	t.Helper()
	job.Request = request
	result, err := Run(job)
	if err != nil {
		t.Fatalf("%s %q: %v", request.Op, request.Path, err)
	}
	return result
}

func rejectRequest(t *testing.T, job Job, request Request, want error) {
	t.Helper()
	job.Request = request
	_, err := Run(job)
	if err == nil || want != nil && !errors.Is(err, want) {
		t.Fatalf("%s %q: got %v, want %v", request.Op, request.Path, err, want)
	}
}

func uploadRequest(path, revision, data string) Request {
	return Request{Op: "upload", Path: path, Revision: revision, Size: int64(len(data)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}
}

func putFile(t *testing.T, job Job, path, revision, data string) Entry {
	t.Helper()
	request := uploadRequest(path, revision, data)
	if len(data) > 0 {
		request.Data = []byte(data)
		runRequest(t, job, request)
		request.Data = nil
	}
	request.Op = "commit"
	result := runRequest(t, job, request)
	if !result.Done || result.Entry == nil {
		t.Fatalf("commit: %+v", result)
	}
	return *result.Entry
}

func TestChunkResumeAndRetry(t *testing.T) {
	job := testJob(t)
	data := "first second"
	request := uploadRequest("file", "", data)
	request.Data = []byte("first ")
	result := runRequest(t, job, request)
	if result.Offset != 6 {
		t.Fatalf("offset: %d", result.Offset)
	}
	request.Offset = 1
	rejectRequest(t, job, request, Conflict)
	request.Op, request.Data, request.Offset = "status", nil, 0
	if got := runRequest(t, job, request).Offset; got != 6 {
		t.Fatalf("resume offset: %d", got)
	}
	request.Op, request.Data, request.Offset = "upload", []byte("second"), 6
	runRequest(t, job, request)
	request.Op, request.Data, request.Offset = "commit", nil, 0
	result = runRequest(t, job, request)
	if !result.Done || result.Entry == nil {
		t.Fatalf("commit: %+v", result)
	}
	retry := runRequest(t, job, request)
	if !retry.Done || retry.Entry == nil || retry.Entry.Revision != result.Entry.Revision {
		t.Fatalf("commit retry: %+v", retry)
	}
	read := runRequest(t, job, Request{Op: "read", Path: "file", Revision: result.Entry.Revision})
	if !read.Done || string(read.Data) != data || read.SHA256 != request.SHA256 {
		t.Fatalf("read: %+v", read)
	}
	rejectRequest(t, job, Request{Op: "read", Path: "file", Revision: RandomID()}, Conflict)
}

func TestUploadCollisionAndCancel(t *testing.T) {
	job := testJob(t)
	first := putFile(t, job, "file", "", "old")
	request := uploadRequest("file", first.Revision, "new")
	request.Data = []byte("new")
	runRequest(t, job, request)
	if err := os.WriteFile(filepath.Join(job.Root, "file"), []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	request.Op, request.Data = "commit", nil
	rejectRequest(t, job, request, Conflict)
	request.Op = "cancel"
	runRequest(t, job, request)
	runRequest(t, job, request)
	request.Op = "status"
	if result := runRequest(t, job, request); result.Offset != 0 || result.Done {
		t.Fatalf("cancelled status: %+v", result)
	}
	if data, err := os.ReadFile(filepath.Join(job.Root, "file")); err != nil || string(data) != "external" {
		t.Fatalf("external content: %q, %v", data, err)
	}
}

func TestVersionsRestoreMoveAndDelete(t *testing.T) {
	job := testJob(t)
	dir := runRequest(t, job, Request{Op: "mkdir", Path: "folder"})
	if dir.Entry == nil || !dir.Entry.Directory {
		t.Fatalf("mkdir: %+v", dir)
	}
	first := putFile(t, job, "folder/file", "", "old")
	second := putFile(t, job, "folder/file", first.Revision, "new")
	versions := runRequest(t, job, Request{Op: "versions", Path: "folder/file"}).Versions
	if len(versions) != 1 || versions[0].Size != 3 {
		t.Fatalf("versions: %+v", versions)
	}
	restored := runRequest(t, job, Request{Op: "restore", Path: "folder/file", Revision: second.Revision, Version: versions[0].ID})
	if restored.Entry == nil {
		t.Fatalf("restore: %+v", restored)
	}
	read := runRequest(t, job, Request{Op: "read", Path: "folder/file", Revision: restored.Entry.Revision})
	if string(read.Data) != "old" {
		t.Fatalf("restored: %q", read.Data)
	}
	moved := runRequest(t, job, Request{Op: "move", Path: "folder/file", To: "moved", Revision: restored.Entry.Revision})
	if moved.Entry == nil || moved.Entry.ID != restored.Entry.ID {
		t.Fatalf("move: %+v", moved)
	}
	runRequest(t, job, Request{Op: "delete", Path: "moved", Revision: moved.Entry.Revision})
	changes := runRequest(t, job, Request{Op: "changes"})
	var folder Entry
	for _, e := range changes.Changes {
		if e.Path == "folder" {
			folder = e
		}
	}
	runRequest(t, job, Request{Op: "delete", Path: "folder", Revision: folder.Revision})
	if _, err := os.Stat(filepath.Join(job.Root, "folder")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("folder still exists: %v", err)
	}
}

func TestExternalChangesAndCursor(t *testing.T) {
	job := testJob(t)
	initial := runRequest(t, job, Request{Op: "changes"})
	if initial.Cursor == "" {
		t.Fatal("missing cursor")
	}
	path := filepath.Join(job.Root, "smb-file")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	added := runRequest(t, job, Request{Op: "changes", Cursor: initial.Cursor})
	if len(added.Changes) != 1 || added.Changes[0].Path != "smb-file" {
		t.Fatalf("added: %+v", added)
	}
	if err := os.WriteFile(path, []byte("different content"), 0600); err != nil {
		t.Fatal(err)
	}
	updated := runRequest(t, job, Request{Op: "changes", Cursor: added.Cursor})
	if len(updated.Changes) != 1 || updated.Changes[0].Revision == added.Changes[0].Revision {
		t.Fatalf("updated: %+v", updated)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	deleted := runRequest(t, job, Request{Op: "changes", Cursor: updated.Cursor})
	if len(deleted.Changes) != 1 || !deleted.Changes[0].Deleted {
		t.Fatalf("deleted: %+v", deleted)
	}
	rejectRequest(t, job, Request{Op: "changes", Cursor: "invalid"}, Reset)
}

func TestDeviceStageIsolation(t *testing.T) {
	job := testJob(t)
	request := uploadRequest("file", "", "abcdef")
	request.Data = []byte("abc")
	runRequest(t, job, request)
	other := job
	other.Device = RandomID()
	request.Op, request.Data = "status", nil
	if result := runRequest(t, other, request); result.Offset != 0 {
		t.Fatalf("other device sees staging: %+v", result)
	}
	if result := runRequest(t, job, request); result.Offset != 3 {
		t.Fatalf("owner lost staging: %+v", result)
	}
	request.Op, request.Data, request.Offset = "upload", []byte("def"), 3
	rejectRequest(t, other, request, Conflict)
}

func TestRootReplacement(t *testing.T) {
	job := testJob(t)
	if err := os.Rename(job.Root, job.Root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(job.Root, 0700); err != nil {
		t.Fatal(err)
	}
	rejectRequest(t, job, Request{Op: "changes"}, Unavailable)
}

func TestUnsafePathsAndLinks(t *testing.T) {
	job := testJob(t)
	for _, path := range []string{".", "..", "../outside", "a/../b", "/absolute", "a//b", ".panasms-private", "a\\b"} {
		t.Run(strings.ReplaceAll(path, "/", "_"), func(t *testing.T) {
			rejectRequest(t, job, Request{Op: "mkdir", Path: path}, Invalid)
		})
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(job.Root, "symlink")); err != nil {
		t.Fatal(err)
	}
	rejectRequest(t, job, Request{Op: "read", Path: "symlink", Revision: RandomID()}, nil)
	if err := os.Link(outside, filepath.Join(job.Root, "hardlink")); err != nil {
		t.Fatal(err)
	}
	rejectRequest(t, job, Request{Op: "read", Path: "hardlink", Revision: RandomID()}, Invalid)
	rejectRequest(t, job, Request{Op: "changes"}, nil)
	if data, err := os.ReadFile(outside); err != nil || string(data) != "secret" {
		t.Fatalf("outside content: %q, %v", data, err)
	}
}

func TestMoveCollisionAndUploadIntegrity(t *testing.T) {
	job := testJob(t)
	first := putFile(t, job, "first", "", "one")
	putFile(t, job, "second", "", "two")
	rejectRequest(t, job, Request{Op: "move", Path: "first", To: "second", Revision: first.Revision}, nil)
	rejectRequest(t, job, Request{Op: "delete", Path: "first", Revision: RandomID()}, Conflict)
	request := uploadRequest("bad", "", "abc")
	request.Data = []byte("xyz")
	runRequest(t, job, request)
	request.Op, request.Data = "commit", nil
	rejectRequest(t, job, request, Conflict)
	if _, err := os.Stat(filepath.Join(job.Root, "bad")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid upload published: %v", err)
	}
	request.Op = "cancel"
	runRequest(t, job, request)
	empty := putFile(t, job, "empty", "", "")
	if empty.Size != 0 {
		t.Fatalf("empty file: %+v", empty)
	}
}

func TestChangesPagination(t *testing.T) {
	job := testJob(t)
	for i := 0; i < 520; i++ {
		if err := os.WriteFile(filepath.Join(job.Root, fmt.Sprintf("file-%03d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		result := runRequest(t, job, Request{Op: "changes", Cursor: cursor})
		for _, e := range result.Changes {
			if seen[e.Path] {
				t.Fatalf("duplicate change: %s", e.Path)
			}
			seen[e.Path] = true
		}
		if result.Cursor == "" || result.Cursor == cursor {
			t.Fatal("cursor did not advance")
		}
		cursor = result.Cursor
		if !result.More {
			break
		}
	}
	if len(seen) != 520 {
		t.Fatalf("received %d entries", len(seen))
	}
	if result := runRequest(t, job, Request{Op: "changes", Cursor: cursor}); len(result.Changes) != 0 {
		t.Fatalf("unchanged snapshot: %+v", result)
	}
}

func TestReadChunkBoundaries(t *testing.T) {
	job := testJob(t)
	data := strings.Repeat("x", Chunk+17)
	request := uploadRequest("large", "", data)
	request.Data = []byte(data[:Chunk])
	runRequest(t, job, request)
	request.Offset, request.Data = Chunk, []byte(data[Chunk:])
	runRequest(t, job, request)
	request.Op, request.Data, request.Offset = "commit", nil, 0
	result := runRequest(t, job, request)
	if result.Entry == nil {
		t.Fatal("missing entry")
	}
	read := Request{Op: "read", Path: "large", Revision: result.Entry.Revision}
	first := runRequest(t, job, read)
	if first.Done || first.Offset != Chunk || len(first.Data) != Chunk {
		t.Fatalf("first chunk: offset %d, size %d, done %t", first.Offset, len(first.Data), first.Done)
	}
	read.Offset = first.Offset
	last := runRequest(t, job, read)
	if !last.Done || last.Offset != int64(len(data)) || string(last.Data) != data[Chunk:] {
		t.Fatalf("last chunk: offset %d, size %d, done %t", last.Offset, len(last.Data), last.Done)
	}
	read.Offset = int64(len(data))
	end := runRequest(t, job, read)
	if !end.Done || len(end.Data) != 0 {
		t.Fatalf("end of file: %+v", end)
	}
}

func TestCloudFolderContention(t *testing.T) {
	job := testJob(t)
	runRequest(t, job, Request{Op: "mkdir", Path: "cloud"})
	runRequest(t, job, Request{Op: "mkdir", Path: "cloud/nested"})
	file := putFile(t, job, "cloud/nested/doc", "", "old")
	cursor := runRequest(t, job, Request{Op: "changes"}).Cursor
	req := uploadRequest(file.Path, file.Revision, "local")
	req.Data = []byte("local")
	runRequest(t, job, req)
	req.Op, req.Data = "commit", nil
	dir := filepath.Join(job.Root, "cloud")
	cloud, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cloud.Close()
	fd := int(cloud.Fd())
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(job.Root, file.Path)); err != nil {
		t.Fatal(err)
	}
	rejectRequest(t, job, Request{Op: "changes", Cursor: cursor}, Unavailable)
	rejectRequest(t, job, req, Unavailable)
	rejectRequest(t, job, Request{Op: "read", Path: file.Path, Revision: file.Revision}, Unavailable)
	rejectRequest(t, job, Request{Op: "delete", Path: file.Path, Revision: file.Revision}, Unavailable)
	other := putFile(t, job, "other", "", "outside")
	rejectRequest(t, job, Request{Op: "move", Path: other.Path, Revision: other.Revision, To: "cloud/nested/moved"}, Unavailable)
	for _, path := range []string{dir, filepath.Join(dir, "nested")} {
		enrolled, err := Run(Job{Root: path})
		if err != nil {
			t.Fatal(err)
		}
		rejectRequest(t, Job{Root: path, Identity: enrolled.Identity}, Request{Op: "changes"}, Unavailable)
	}
	if err = os.WriteFile(filepath.Join(job.Root, file.Path), []byte("remote"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = syscall.Flock(fd, syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	rejectRequest(t, job, req, Conflict)
	rejectRequest(t, job, Request{Op: "delete", Path: file.Path, Revision: file.Revision}, Conflict)
	result := runRequest(t, job, Request{Op: "changes", Cursor: cursor})
	for _, e := range result.Changes {
		if e.Path == file.Path && !e.Deleted && e.Revision != file.Revision {
			got := runRequest(t, job, Request{Op: "read", Path: e.Path, Revision: e.Revision})
			if string(got.Data) != "remote" {
				t.Fatal("remote edit lost")
			}
			return
		}
	}
	t.Fatal("remote update missing")
}

func TestHomeAndCloudPolicy(t *testing.T) {
	job := testJob(t)
	job.Home = job.Root
	for _, path := range []string{".ssh/key", "cloud/.panasms-cloud-access-id", "repo/.git/config", "repo/.git/objects/id", "cloud/.document", "repo/README"} {
		absolute := filepath.Join(job.Root, path)
		if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	result := runRequest(t, job, Request{Op: "changes"})
	visible := map[string]bool{}
	for _, e := range result.Changes {
		visible[e.Path] = true
	}
	if len(visible) != 4 || !visible["cloud/.document"] || !visible["repo/README"] {
		t.Fatal(visible)
	}
	for _, path := range []string{".ssh/key", "repo/.git/config", "cloud/.panasms-cloud-access-id"} {
		rejectRequest(t, job, Request{Op: "read", Path: path}, Invalid)
		rejectRequest(t, job, Request{Op: "mkdir", Path: path}, Invalid)
		rejectRequest(t, job, Request{Op: "move", Path: "repo/README", To: path}, Invalid)
	}
	roots := map[string]string{"/h/cloud": "both", "/h/mirrors/git": "github", "/h/photos": "download", "/h/upload": "upload"}
	for path, want := range map[string]error{"/h/cloud/doc": nil, "/h/upload/doc": nil, "/h/cloud": Conflict, "/h/mirrors": Conflict, "/h/mirrors/git/sub/file": os.ErrPermission, "/h/photos/file": os.ErrPermission, "/h/photos2/file": nil} {
		if err := checkCloud(roots, path); !errors.Is(err, want) {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestCloudRootsSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "worker.sock")
	if roots, err := cloudRoots(socket); err != nil || len(roots) != 0 {
		t.Fatal(roots, err)
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, answer := range []string{`{"/home/test/cloud":"both"}`, `{"error":"unavailable"}`, `null`} {
		done := make(chan error, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				done <- err
				return
			}
			defer c.Close()
			var req map[string]string
			if err = json.NewDecoder(c).Decode(&req); err != nil || req["mode"] != "sync-roots" {
				done <- errors.New("bad request")
				return
			}
			_, err = fmt.Fprintln(c, answer)
			done <- err
		}()
		roots, err := cloudRoots(socket)
		if send := <-done; send != nil {
			t.Fatal(send)
		}
		if strings.Contains(answer, "both") {
			if err != nil || roots["/home/test/cloud"] != "both" {
				t.Fatal(roots, err)
			}
		} else if !errors.Is(err, Unavailable) {
			t.Fatal(answer, err)
		}
	}
}

func TestHomeVisibilityChangeResetsCursor(t *testing.T) {
	job := testJob(t)
	putFile(t, job, ".profile", "", "private")
	cursor := runRequest(t, job, Request{Op: "changes"}).Cursor
	job.Home = job.Root
	rejectRequest(t, job, Request{Op: "changes", Cursor: cursor}, Reset)
	snapshot := runRequest(t, job, Request{Op: "changes"})
	if len(snapshot.Changes) > 0 || snapshot.Cursor == cursor {
		t.Fatal(snapshot)
	}
}
