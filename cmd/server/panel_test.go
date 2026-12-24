package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/PaNasMs/module-drive/internal/drive"
	"github.com/PaNasMs/module-sdk/auth"
)

func newPanel(t *testing.T) (*server, string) {
	t.Helper()
	dir, root := t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return testServer(t, dir, root), root
}

func decode[T any](t *testing.T, raw string) T {
	t.Helper()
	var result T
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func dashboard(t *testing.T, s *server) panel {
	t.Helper()
	return decode[panel](t, call(t, s, "GET", "/panel?user=alice", "", "", 200))
}

const addFolder = `{"folder":"/srv/data/docs"}`

func TestPanelRegistrationAndPolicy(t *testing.T) {
	s, root := newPanel(t)
	call(t, s, "GET", "/panel", "", "", 403)
	call(t, s, "POST", "/panel?user=alice", "{}", "", 405)
	p := dashboard(t, s)
	if p.Settings != drive.DefaultPolicy() || p.Folders == nil || p.Devices == nil || p.Events == nil {
		t.Fatal("missing initial state")
	}
	call(t, s, "POST", "/folders?user=alice", `{"folder":"/etc/passwd"}`, "", 400)
	raw := call(t, s, "POST", "/folders?user=alice", addFolder, "", 201)
	f := decode[folderView](t, raw)
	if !drive.ValidID(f.ID) || f.Path != "/srv/data/docs" || call(t, s, "POST", "/folders?user=alice", addFolder, "", 201) != raw {
		t.Fatal("unstable folder registration")
	}
	const settings = "/settings?user=alice"
	call(t, s, "POST", settings, `{"maxUploadGiB":5,"budgetGiB":4,"keepVersions":3}`, "", 400)
	call(t, s, "POST", settings, `{"maxUploadGiB":1,"budgetGiB":2,"keepVersions":-1}`, "", 400)
	call(t, s, "POST", settings, `{"maxUploadGiB":1,"budgetGiB":2,"keepVersions":2}`, "", 200)
	s = testServer(t, s.dir, root)
	p = dashboard(t, s)
	if len(p.Folders) != 1 || p.Folders[0] != f || p.Settings != (drive.Policy{MaxUploadGiB: 1, BudgetGiB: 2, KeepVersions: 2}) {
		t.Fatal("settings or registration lost on restart")
	}
	id := `{"id":"` + f.ID + `"}`
	enroll := `{"name":"phone","folder":"/srv/data/docs","folderId":"` + f.ID + `"}`
	call(t, s, "POST", "/devices?user=bob", enroll, "", 409)
	call(t, s, "POST", "/devices?user=alice", strings.Replace(enroll, "docs", "other", 1), "", 409)
	call(t, s, "POST", "/history?user=bob", id, "", 404)
	call(t, s, "DELETE", "/folders?user=bob", id, "", 404)
	reg := decode[struct {
		Token  string
		Device device
	}](t, call(t, s, "POST", "/devices?user=alice", enroll, "", 201))
	call(t, s, "DELETE", "/folders?user=alice", id, "", 409)
	call(t, s, "POST", "/sync", `{"op":"history"}`, reg.Token, 400)
	call(t, s, "POST", "/sync", `{"op":"check"}`, reg.Token, 400)
	call(t, s, "POST", "/sync", `{"op":"upload","path":"movie","size":1073741825,"data":"eA==","sha256":"`+drive.RandomID()+`"}`, reg.Token, 507)
	call(t, s, "POST", "/sync", `{"op":"mkdir","path":"music"}`, reg.Token, 200)
	call(t, s, "POST", "/sync", `{"op":"mkdir","path":"music"}`, reg.Token, 409)
	p = dashboard(t, s)
	if len(p.Devices) != 1 || p.Devices[0].FolderID != f.ID || p.Devices[0].Expired || p.Devices[0].Name != "phone" {
		t.Fatal("device not linked to folder")
	}
	if p.Stats.Completed != 1 || p.Stats.Failed != 1 || p.Stats.Conflicts != 1 || p.Stats.LastSync == 0 || p.Events[0].Status != 409 || p.Events[0].Device != "phone" {
		t.Fatal("wrong activity")
	}
	if strings.Contains(call(t, s, "GET", "/panel?user=alice", "", "", 200), reg.Token) {
		t.Fatal("leaked token")
	}
	bob := decode[panel](t, call(t, s, "GET", "/panel?user=bob", "", "", 200))
	if len(bob.Events)+len(bob.Folders)+len(bob.Devices) != 0 || bob.Settings != drive.DefaultPolicy() || bob.Stats != (statistics{}) {
		t.Fatal("leaked personal state")
	}
	lookup := s.lookup
	s.lookup = func(user string) (auth.Identity, error) { id, err := lookup(user); id.Epoch = "new"; return id, err }
	if !dashboard(t, s).Devices[0].Expired {
		t.Fatal("missing expired grant")
	}
	call(t, s, "DELETE", "/devices?user=alice", `{"id":"`+reg.Device.ID+`"}`, "", 200)
	call(t, s, "DELETE", "/folders?user=alice", id, "", 200)
	if _, err := os.Stat(filepath.Join(root, "music")); err != nil {
		t.Fatal("folder removal modified data")
	}
	s = testServer(t, s.dir, root)
	call(t, s, "POST", "/devices?user=alice", enroll, "", 409)
	call(t, s, "POST", "/history?user=alice", id, "", 404)
	if p = dashboard(t, s); len(p.Folders)+len(p.Devices) != 0 || p.Events[0].Op != "removeFolder" {
		t.Fatal("withdrawal not persisted")
	}
}

func TestMigrationAndVersionRestore(t *testing.T) {
	s, root := newPanel(t)
	token := decode[struct{ Token string }](t, call(t, s, "POST", "/devices?user=alice", `{"name":"phone","folder":"/srv/data/docs"}`, "", 201)).Token
	if err := os.Remove(filepath.Join(s.dir, "panel.json")); err != nil {
		t.Fatal(err)
	}
	s = testServer(t, s.dir, root)
	p := dashboard(t, s)
	if len(p.Folders) != 1 || p.Devices[0].FolderID != p.Folders[0].ID {
		t.Fatal("missing migrated grant")
	}
	file := filepath.Join(root, "note")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	scan := decode[drive.Result](t, call(t, s, "POST", "/sync", `{"op":"changes"}`, token, 200))
	call(t, s, "POST", "/sync", `{"op":"delete","path":"note","revision":"`+scan.Changes[0].Revision+`"}`, token, 200)
	id := p.Folders[0].ID
	h := decode[drive.Result](t, call(t, s, "POST", "/history?user=alice", `{"id":"`+id+`"}`, "", 200))
	if h.Used != 8 || len(h.History) != 1 || h.History[0].Path != "note" || h.History[0].Revision != "" {
		t.Fatal("missing deleted file")
	}
	restore := `{"id":"` + id + `","path":"note","version":"` + h.History[0].ID + `","revision":""}`
	call(t, s, "POST", "/restore?user=bob", restore, "", 404)
	call(t, s, "POST", "/restore?user=alice", restore, "", 200)
	call(t, s, "POST", "/restore?user=alice", restore, "", 409)
	if data, err := os.ReadFile(file); err != nil || string(data) != "original" {
		t.Fatal("failed to restore")
	}
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	call(t, s, "POST", "/devices?user=alice", `{"folder":"/srv/data/docs","folderId":"`+id+`","name":"stale"}`, "", 409)
	if entries, err := os.ReadDir(root); err != nil || len(entries) > 0 {
		t.Fatal("enrollment modified replacement directory")
	}
}

func TestConcurrentActivityBound(t *testing.T) {
	s, root := newPanel(t)
	id, _ := s.lookup("alice")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 26 {
				s.record(id, event{Op: "move", Status: 200})
			}
		})
	}
	wg.Wait()
	p := dashboard(t, testServer(t, s.dir, root))
	if len(p.Events) != 100 || p.Stats.Completed != 104 {
		t.Fatal("lost activity or exceeded journal limit")
	}
}

func TestFolderRemovedDuringEnrollment(t *testing.T) {
	s, _ := newPanel(t)
	f := decode[folderView](t, call(t, s, "POST", "/folders?user=alice", addFolder, "", 201))
	run := s.execute
	s.execute = func(ctx context.Context, id auth.Identity, job drive.Job) (reply, error) {
		result, err := run(ctx, id, job)
		call(t, s, "DELETE", "/folders?user=alice", `{"id":"`+f.ID+`"}`, "", 200)
		return result, err
	}
	call(t, s, "POST", "/devices?user=alice", `{"folder":"/srv/data/docs","folderId":"`+f.ID+`","name":"stale"}`, "", 409)
	p := dashboard(t, s)
	if len(p.Devices) != 0 || len(p.Folders) != 0 {
		t.Fatal("enrollment silently recreated a removed folder")
	}
}

func TestRecreatedAccountCannotInheritAccess(t *testing.T) {
	s, _ := newPanel(t)
	token := decode[struct{ Token string }](t, call(t, s, "POST", "/devices?user=alice", `{"name":"phone","folder":"/srv/data/docs"}`, "", 201)).Token
	f := dashboard(t, s).Folders[0]
	lookup := s.lookup
	s.lookup = func(user string) (auth.Identity, error) {
		id, err := lookup(user)
		id.Created = "later"
		return id, err
	}
	call(t, s, "POST", "/authorize", "", token, 403)
	call(t, s, "POST", "/history?user=alice", `{"id":"`+f.ID+`"}`, "", 404)
	p := dashboard(t, s)
	if len(p.Events)+len(p.Devices)+len(p.Folders) != 0 {
		t.Fatal("recreated account inherited state")
	}
}

func TestConcurrentSettingsEdit(t *testing.T) {
	s, _ := newPanel(t)
	const settings = "/settings?user=alice"
	previous := `"previous":{"maxUploadGiB":64,"budgetGiB":128,"keepVersions":0}`
	call(t, s, "POST", settings, `{"maxUploadGiB":1,"budgetGiB":3,"keepVersions":2,`+previous+`}`, "", 200)
	call(t, s, "POST", settings, `{"maxUploadGiB":2,"budgetGiB":3,"keepVersions":1,`+previous+`}`, "", 409)
	p := dashboard(t, s)
	if p.Settings.KeepVersions != 2 || len(p.Events) != 1 {
		t.Fatal("overwrote a concurrent settings change")
	}
}

func TestDamagedJournalAllowsRevocation(t *testing.T) {
	s, _ := newPanel(t)
	token := decode[struct{ Token string }](t, call(t, s, "POST", "/devices?user=alice", `{"name":"phone","folder":"/srv/data/docs"}`, "", 201)).Token
	id, _ := s.lookup("alice")
	if err := os.WriteFile(filepath.Join(s.dir, "activity-"+ownerKey(id)+".json"), []byte(`{"events":[`), 0600); err != nil {
		t.Fatal(err)
	}
	p := dashboard(t, s)
	if !p.JournalUnavailable || len(p.Devices) != 1 || p.Events == nil || len(p.Events) != 0 {
		t.Fatal("damaged journal hid devices or exposed incomplete records")
	}
	call(t, s, "DELETE", "/devices?user=alice", `{"id":"`+p.Devices[0].ID+`"}`, "", 200)
	call(t, s, "POST", "/authorize", "", token, 401)
}
