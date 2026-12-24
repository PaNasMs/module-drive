package drive

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func privateFile(job Job, name string) string {
	return filepath.Join(job.Root, fmt.Sprintf("%s%d", prefix, os.Geteuid()), name)
}

func TestPanelCheckRequiresExistingIdentity(t *testing.T) {
	job := testJob(t)
	req := Request{Op: "check"}
	rejectRequest(t, job, req, Invalid)
	job.Panel = true
	if r := runRequest(t, job, req); r.Identity != job.Identity {
		t.Fatal("identity changed")
	}
	job.Identity = RandomID()
	rejectRequest(t, job, req, Unavailable)
	private := privateFile(job, "")
	if err := os.Remove(private); err != nil {
		t.Fatal(err)
	}
	rejectRequest(t, job, req, Unavailable)
	job.Identity = ""
	rejectRequest(t, job, req, Invalid)
	if _, err := os.Stat(private); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check created a private folder")
	}
}

func TestPanelHistory(t *testing.T) {
	job := testJob(t)
	panel := job
	panel.Panel = true
	req := Request{Op: "history"}
	rejectRequest(t, job, req, Invalid)
	rejectRequest(t, job, Request{Op: "history", Path: "file"}, Invalid)
	rejectRequest(t, panel, Request{Op: "history", Path: "../escape"}, Invalid)
	rejectRequest(t, panel, Request{Op: "history", Offset: -1}, Invalid)
	if r := runRequest(t, panel, req); len(r.History) != 0 || r.More || r.Used != 0 || r.Legacy {
		t.Fatalf("new folder: %+v", r)
	}
	const path = "Копії 1/Список даних"
	runRequest(t, job, Request{Op: "mkdir", Path: "Копії 1"})
	first := putFile(t, job, path, "", "first")
	second := putFile(t, job, path, first.Revision, "second")
	partial := uploadRequest("draft", "", "partial")
	partial.Data = []byte("par")
	runRequest(t, job, partial)
	r := runRequest(t, panel, req)
	if len(r.History) != 1 || r.Used != 8 || r.More || r.Legacy {
		t.Fatalf("history: %+v", r)
	}
	v := r.History[0]
	if v.Path != path || v.Revision != second.Revision || v.Size != 5 || v.Saved <= 0 || v.Unavailable {
		t.Fatalf("entry: %+v", v)
	}
	runRequest(t, job, Request{Op: "delete", Path: path, Revision: second.Revision})
	restore := Request{Op: "restore", Path: v.Path, Version: v.ID, Revision: v.Revision}
	rejectRequest(t, panel, restore, Conflict)
	r = runRequest(t, panel, req)
	if len(r.History) != 2 || r.History[0].Revision != "" || r.History[0].Unavailable || r.History[0].Size != 6 || r.Used != 14 {
		t.Fatalf("deleted: %+v", r)
	}
	restore.Revision = ""
	runRequest(t, panel, restore)
	data, err := os.ReadFile(filepath.Join(job.Root, path))
	if err != nil || string(data) != "first" {
		t.Fatalf("restored: %q, %v", data, err)
	}
	rejectRequest(t, panel, restore, Conflict)
	if err := os.Rename(filepath.Join(job.Root, "Копії 1"), filepath.Join(job.Root, "moved")); err != nil {
		t.Fatal(err)
	}
	if r := runRequest(t, panel, req); len(r.History) != 2 || !r.History[0].Unavailable {
		t.Fatalf("missing parent: %+v", r)
	}
}

func TestPanelLegacyAndCorruptPaths(t *testing.T) {
	job := testJob(t)
	original := putFile(t, job, "file", "", "old")
	runRequest(t, job, Request{Op: "delete", Path: "file", Revision: original.Revision})
	job.Panel = true
	name := privateFile(job, "p-"+digest("file"))
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"", "wrong", "../escape"} {
		if data != "" {
			if err := os.WriteFile(name, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if r := runRequest(t, job, Request{Op: "history"}); len(r.History) != 0 || !r.Legacy || r.Used != 3 {
			t.Fatalf("legacy: %+v", r)
		}
		if r := runRequest(t, job, Request{Op: "history", Path: "file"}); len(r.History) != 1 || r.History[0].Path != "file" || r.Legacy {
			t.Fatalf("lookup: %+v", r)
		}
	}
}

func TestPanelHistoryPagination(t *testing.T) {
	job := testJob(t)
	job.Panel = true
	for i := 0; i < 70; i++ {
		path := fmt.Sprintf("file%d", i)
		v := Version{ID: RandomID(), Saved: int64(i + 1)}
		if err := os.WriteFile(privateFile(job, versionName(path, v)), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(privateFile(job, "p-"+digest(path)), []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first := runRequest(t, job, Request{Op: "history"})
	second := runRequest(t, job, Request{Op: "history", Offset: first.Offset})
	if !first.More || second.More || second.Offset != 70 || len(first.History)+len(second.History) != 70 {
		t.Fatalf("pages: %d / %d", first.Offset, second.Offset)
	}
	for i, v := range append(first.History, second.History...) {
		if v.Saved != int64(70-i) {
			t.Fatalf("wrong order: %+v", v)
		}
	}
}

func TestPolicyBounds(t *testing.T) {
	if DefaultPolicy() != (Policy{64, 128, 0}) || !DefaultPolicy().Valid() || !(Policy{1, 1, 1000}).Valid() {
		t.Fatal("policy bounds")
	}
	job := testJob(t)
	for _, p := range []Policy{{65, 128, 0}, {0, 1, 0}, {1, 129, 0}, {2, 1, 0}, {1, 1, 1001}, {1, 1, -1}} {
		if p.Valid() {
			t.Fatalf("accepted: %+v", p)
		}
		job.Policy = p
		rejectRequest(t, job, Request{Op: "changes"}, Invalid)
	}
}

func TestReducedLimitsAllowCancellingStagedFiles(t *testing.T) {
	job := testJob(t)
	req := uploadRequest("file", "", "data")
	req.Size = (1 << 30) + 1
	req.Data = []byte("d")
	runRequest(t, job, req)
	job.Policy = Policy{1, 1, 0}
	req.Offset = 1
	rejectRequest(t, job, req, Quota)
	req.Op, req.Data = "status", nil
	if r := runRequest(t, job, req); r.Offset != 1 {
		t.Fatal(r.Offset)
	}
	req.Op = "commit"
	rejectRequest(t, job, req, Quota)
	req.Op = "cancel"
	runRequest(t, job, req)
	req.Op = "status"
	if r := runRequest(t, job, req); r.Offset != 0 {
		t.Fatal(r.Offset)
	}
}

func TestFolderBudget(t *testing.T) {
	job := testJob(t)
	a := putFile(t, job, "a", "", "a")
	runRequest(t, job, Request{Op: "delete", Path: "a", Revision: a.Revision})
	b := putFile(t, job, "b", "", "b")
	v := runRequest(t, job, Request{Op: "versions", Path: "a"}).Versions[0]
	staged := privateFile(job, "u-"+RandomID())
	if err := os.WriteFile(staged, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(staged, (1<<30)-1); err != nil {
		t.Fatal(err)
	}
	job.Policy = Policy{1, 1, 0}
	req := uploadRequest("c", "", "c")
	req.Data = []byte("c")
	rejectRequest(t, job, req, Quota)
	rejectRequest(t, job, Request{Op: "delete", Path: "b", Revision: b.Revision}, Quota)
	job.Panel = true
	rejectRequest(t, job, Request{Op: "restore", Path: "a", Version: v.ID}, Quota)
	if _, err := os.Stat(filepath.Join(job.Root, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(job.Root, "b")); err != nil || string(data) != "b" {
		t.Fatalf("b: %q, %v", data, err)
	}
	if r := runRequest(t, job, Request{Op: "history"}); r.Used != 1<<30 {
		t.Fatal(r.Used)
	}
}

func TestRetentionAfterSuccessfulChangesOnly(t *testing.T) {
	job := testJob(t)
	other := putFile(t, job, "other", "", "outside")
	runRequest(t, job, Request{Op: "delete", Path: "other", Revision: other.Revision})
	a := putFile(t, job, "file", "", "a")
	b := putFile(t, job, "file", a.Revision, "bb")
	c := putFile(t, job, "file", b.Revision, "ccc")
	job.Policy = Policy{1, 1, 1}
	rejectRequest(t, job, Request{Op: "delete", Path: "file", Revision: b.Revision}, Conflict)
	req := Request{Op: "versions", Path: "file"}
	if vs := runRequest(t, job, req).Versions; len(vs) != 2 {
		t.Fatalf("conflict pruned history: %+v", vs)
	}
	d := putFile(t, job, "file", c.Revision, "dddd")
	if vs := runRequest(t, job, req).Versions; len(vs) != 1 || vs[0].Size != 3 {
		t.Fatalf("replacement: %+v", vs)
	}
	runRequest(t, job, Request{Op: "delete", Path: "file", Revision: d.Revision})
	if vs := runRequest(t, job, req).Versions; len(vs) != 1 || vs[0].Size != 4 {
		t.Fatalf("deletion: %+v", vs)
	}
	if vs := runRequest(t, job, Request{Op: "versions", Path: "other"}).Versions; len(vs) != 1 {
		t.Fatalf("unrelated file: %+v", vs)
	}
}
