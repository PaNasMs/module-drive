package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PaNasMs/module-drive/internal/drive"
	"github.com/PaNasMs/module-sdk/auth"
)

func testServer(t *testing.T, dir, root string) *server {
	t.Helper()
	s, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.lookup = func(user string) (auth.Identity, error) {
		switch user {
		case "alice", "bob":
			return auth.Identity{Username: user, UID: 1001, Epoch: "e", Principal: user}, nil
		}
		return auth.Identity{}, errors.New("access denied")
	}
	s.execute = func(_ context.Context, id auth.Identity, job drive.Job) (reply, error) {
		if id.Username != "alice" || job.Root != "/srv/data/docs" {
			t.Fatal("unexpected scope")
		}
		job.Root = root
		v, err := drive.Run(job)
		status, message := drive.ErrorStatus(err)
		return reply{status, message, v}, nil
	}
	return s
}

func call(t *testing.T, s *server, method, path, body, token string, want int) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || (want != 204 && !json.Valid(w.Body.Bytes())) || (want == 204 && w.Body.Len() != 0) {
		t.Fatalf("%s %s got %d expected %d", method, path, w.Code, want)
	}
	return w.Body.String()
}

func TestGrantsSurviveRestartAndRevoke(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s := testServer(t, dir, root)
	const panel = "/devices?user=alice"
	const changes = `{"op":"changes"}`
	call(t, s, "POST", "/devices", `{}`, "", 403)
	call(t, s, "POST", panel, `{"name":"foo","folder":"/etc/passwd"}`, "", 400)
	call(t, s, "POST", panel, `{"name":"foo","folder":"/home/user/../etc"}`, "", 400)
	call(t, s, "POST", panel, `{"name":"foo","folder":"/home/user/.ssh"}`, "", 400)
	raw := call(t, s, "POST", panel, `{"name":"laptop","folder":"/srv/data/docs"}`, "", 201)
	var reg struct {
		Device device
		Token  string
	}
	if json.Unmarshal([]byte(raw), &reg) != nil || !drive.ValidID(reg.Token) || !drive.ValidID(reg.Device.ID) {
		t.Fatal("invalid grant")
	}
	saved, err := os.ReadFile(filepath.Join(dir, "devices.json"))
	if err != nil || strings.Contains(string(saved), reg.Token) {
		t.Fatal("grant storage")
	}
	s = testServer(t, dir, root)
	call(t, s, "POST", "/authorize", "", reg.Token, 204)
	call(t, s, "POST", "/authorize", "", drive.RandomID(), 401)
	call(t, s, "POST", "/authorize?user=alice", "", reg.Token, 401)
	call(t, s, "POST", "/authorize", changes, reg.Token, 400)
	call(t, s, "POST", "/sync", changes, "", 401)
	call(t, s, "POST", "/sync", changes, drive.RandomID(), 401)
	call(t, s, "POST", "/sync?user=bob", changes, reg.Token, 401)
	call(t, s, "POST", "/sync", `{"op":"changes","root":"/etc"}`, reg.Token, 400)
	call(t, s, "POST", "/sync", changes, reg.Token, 200)
	list := call(t, s, "GET", panel, "", "", 200)
	if strings.Contains(list, reg.Token) || !strings.Contains(list, reg.Device.ID) {
		t.Fatal("incorrect grant listing")
	}
	if strings.Contains(call(t, s, "GET", "/devices?user=bob", "", "", 200), reg.Device.ID) {
		t.Fatal("other user sees device")
	}
	revoke := `{"id":"` + reg.Device.ID + `"}`
	call(t, s, "DELETE", "/devices?user=bob", revoke, "", 404)
	lookup := s.lookup
	s.lookup = func(user string) (auth.Identity, error) { id, err := lookup(user); id.Epoch = "new"; return id, err }
	call(t, s, "POST", "/authorize", "", reg.Token, 403)
	call(t, s, "POST", "/sync", changes, reg.Token, 403)
	s.lookup = lookup
	call(t, s, "DELETE", panel, revoke, "", 200)
	call(t, testServer(t, dir, root), "POST", "/authorize", "", reg.Token, 401)
	call(t, testServer(t, dir, root), "POST", "/sync", changes, reg.Token, 401)
}

func TestCorruptStateFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "devices.json"), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(dir); err == nil {
		t.Fatal("accepted corrupt device registry")
	}
}

func TestHomeRootShape(t *testing.T) {
	for path, want := range map[string]bool{"/home": false, "/home/alice": true, "/home/.hidden": false, "/srv/volume": false, "/srv/volume/home/alice": true} {
		if allowedFolder(path) != want {
			t.Fatal(path)
		}
	}
}
