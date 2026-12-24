package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/PaNasMs/module-drive/internal/drive"
	"github.com/PaNasMs/module-sdk/auth"
)

type folder struct {
	Path     string
	Identity string
}

type account struct {
	Folders  map[string]folder
	Settings drive.Policy
}

type event struct {
	At     int64  `json:"at"`
	Op     string `json:"op"`
	Folder string `json:"folder"`
	Path   string `json:"path"`
	Device string `json:"device"`
	Status int    `json:"status"`
}

type statistics struct {
	Completed uint64 `json:"completed"`
	Conflicts uint64 `json:"conflicts"`
	Failed    uint64 `json:"failed"`
	LastSync  int64  `json:"lastSync"`
}

type journal struct {
	Stats  statistics `json:"stats"`
	Events []event    `json:"events"`
}

type folderView struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

type deviceView struct {
	device
	FolderID string `json:"folderId"`
	Expired  bool   `json:"expired"`
}

type panel struct {
	DataPicker         bool         `json:"dataPicker"`
	Folders            []folderView `json:"folders"`
	Devices            []deviceView `json:"devices"`
	Settings           drive.Policy `json:"settings"`
	JournalUnavailable bool         `json:"journalUnavailable,omitempty"`
	journal
}

// Use the same identity as sameOwner. A session epoch change invalidates
// device tokens but must leave their owner able to inspect and revoke them.
func ownerKey(id auth.Identity) string {
	data, _ := json.Marshal([]any{id.Username, id.UID, id.Principal, id.Created})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *server) account(id auth.Identity) account {
	if a, ok := s.accounts[ownerKey(id)]; ok {
		return a
	}
	return account{Folders: map[string]folder{}, Settings: drive.DefaultPolicy()}
}

func (a account) folderID(f folder) string {
	for k, v := range a.Folders {
		if v == f {
			return k
		}
	}
	return ""
}

func (s *server) loadAccounts() error {
	s.accounts = map[string]account{}
	raw, err := os.ReadFile(filepath.Join(s.dir, "panel.json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && (json.Unmarshal(raw, &s.accounts) != nil || s.accounts == nil) {
		return drive.Unavailable
	}
	for key, a := range s.accounts {
		if !drive.ValidID(key) || !a.Settings.Valid() || a.Folders == nil {
			return drive.Unavailable
		}
		for k, f := range a.Folders {
			if !drive.ValidID(k) || !drive.ValidID(f.Identity) || !allowedFolder(f.Path) {
				return drive.Unavailable
			}
		}
	}
	// Keep the original grants intact. Never re-bind a migrated grant by path.
	changed := false
	for _, g := range s.devices {
		a := s.account(g.Owner)
		f := folder{g.Device.Folder, g.Identity}
		if !allowedFolder(f.Path) {
			return drive.Unavailable
		}
		if a.folderID(f) == "" {
			a.Folders[drive.RandomID()] = f
			s.accounts[ownerKey(g.Owner)] = a
			changed = true
		}
	}
	if changed {
		return s.persist("panel.json", s.accounts, nil)
	}
	return nil
}

func (s *server) saveAccount(id auth.Identity, a account) error {
	next := maps.Clone(s.accounts)
	next[ownerKey(id)] = a
	return s.persist("panel.json", next, func() { s.accounts = next })
}

func (s *server) readJournal(id auth.Identity) (journal, error) {
	j := journal{Events: []event{}}
	data, err := os.ReadFile(filepath.Join(s.dir, "activity-"+ownerKey(id)+".json"))
	if os.IsNotExist(err) {
		return j, nil
	}
	if err != nil {
		return j, err
	}
	var saved journal
	if json.Unmarshal(data, &saved) != nil || saved.Events == nil || len(saved.Events) > 100 {
		return journal{}, drive.Unavailable
	}
	return saved, nil
}

// A journal failure cannot turn an already committed file operation into a
// failed request. Serialize only the short journal update, not file workers.
func (s *server) record(id auth.Identity, e event) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	j, err := s.readJournal(id)
	if err != nil {
		log.Print("cannot read Drive activity")
		return
	}
	e.At = time.Now().Unix()
	switch {
	case e.Status == 409:
		j.Stats.Conflicts++
	case e.Status >= 400:
		j.Stats.Failed++
	case e.Op == "commit" || e.Op == "mkdir" || e.Op == "delete" || e.Op == "move" || e.Op == "restore":
		j.Stats.Completed++
		j.Stats.LastSync = e.At
	}
	j.Events = append([]event{e}, j.Events[:min(99, len(j.Events))]...)
	if err = s.persist("activity-"+ownerKey(id)+".json", j, nil); err != nil {
		log.Print("cannot save Drive activity")
	}
}

func (s *server) panelAPI(w http.ResponseWriter, id auth.Identity) {
	s.mu.RLock()
	a := s.account(id)
	s.logMu.Lock()
	j, err := s.readJournal(id)
	s.logMu.Unlock()
	if err != nil {
		j = journal{Events: []event{}}
	}
	p := panel{DataPicker: id.Role == "admin", Folders: []folderView{}, Devices: []deviceView{}, Settings: a.Settings, JournalUnavailable: err != nil, journal: j}
	for key, f := range a.Folders {
		p.Folders = append(p.Folders, folderView{key, f.Path})
	}
	for _, g := range s.devices {
		if sameOwner(g.Owner, id) {
			p.Devices = append(p.Devices, deviceView{g.Device, a.folderID(folder{g.Device.Folder, g.Identity}), g.Owner.Epoch != id.Epoch})
		}
	}
	s.mu.RUnlock()
	sort.Slice(p.Folders, func(i, j int) bool { return p.Folders[i].Path < p.Folders[j].Path })
	sort.Slice(p.Devices, func(i, j int) bool { return p.Devices[i].ID < p.Devices[j].ID })
	send(w, 200, p)
}

func (s *server) settingsAPI(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	var req struct {
		drive.Policy
		Previous *drive.Policy `json:"previous"`
	}
	if drive.Decode(http.MaxBytesReader(w, r.Body, 1024), &req) != nil || !req.Valid() {
		fail(w, 400, "invalid Drive limits")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.account(id)
	if req.Previous != nil && a.Settings != *req.Previous {
		fail(w, 409, "Drive settings changed")
		return
	}
	a.Settings = req.Policy
	if s.saveAccount(id, a) != nil {
		fail(w, 503, "check Drive settings")
		return
	}
	s.record(id, event{Op: "settings", Status: 200})
	send(w, 200, a.Settings)
}

func (s *server) registerFolder(w http.ResponseWriter, id auth.Identity, f folder, expected string) string {
	a := s.account(id)
	if k := a.folderID(f); k != "" {
		if expected != "" && k != expected {
			fail(w, 409, "folder changed")
			return ""
		}
		return k
	}
	if expected != "" {
		fail(w, 409, "folder changed")
		return ""
	}
	for _, existing := range a.Folders {
		if existing.Path == f.Path {
			fail(w, 409, "folder changed")
			return ""
		}
	}
	k := drive.RandomID()
	a.Folders = maps.Clone(a.Folders)
	a.Folders[k] = f
	if s.saveAccount(id, a) != nil {
		fail(w, 503, "check folder registration")
		return ""
	}
	s.record(id, event{Op: "addFolder", Folder: f.Path, Status: 201})
	return k
}

func (s *server) foldersAPI(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	if r.Method == "POST" {
		var req struct {
			Folder string `json:"folder"`
		}
		if drive.Decode(http.MaxBytesReader(w, r.Body, 8192), &req) != nil || !allowedFolder(req.Folder) {
			fail(w, 400, "select a data folder")
			return
		}
		v, err := s.execute(r.Context(), id, drive.Job{Root: req.Folder})
		if err != nil || v.Status != 200 || !drive.ValidID(v.Identity) {
			fail(w, 403, "cannot enroll this folder")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if k := s.registerFolder(w, id, folder{req.Folder, v.Identity}, ""); k != "" {
			send(w, 201, folderView{k, req.Folder})
		}
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if drive.Decode(http.MaxBytesReader(w, r.Body, 1024), &req) != nil || !drive.ValidID(req.ID) {
		fail(w, 400, "invalid folder")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.account(id)
	f, ok := a.Folders[req.ID]
	if !ok {
		fail(w, 404, "folder unavailable")
		return
	}
	for _, g := range s.devices {
		if sameOwner(g.Owner, id) && g.Device.Folder == f.Path && g.Identity == f.Identity {
			fail(w, 409, "revoke devices before removing a folder")
			return
		}
	}
	a.Folders = maps.Clone(a.Folders)
	delete(a.Folders, req.ID)
	if s.saveAccount(id, a) != nil {
		fail(w, 503, "check folder registration")
		return
	}
	s.record(id, event{Op: "removeFolder", Folder: f.Path, Status: 200})
	send(w, 200, map[string]bool{"removed": true})
}

func (s *server) versionsAPI(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	var req struct {
		ID       string `json:"id"`
		Path     string `json:"path"`
		Offset   int64  `json:"offset"`
		Revision string `json:"revision"`
		Version  string `json:"version"`
	}
	if drive.Decode(http.MaxBytesReader(w, r.Body, 32768), &req) != nil || !drive.ValidID(req.ID) || len(req.Path) > 4095 || req.Offset < 0 {
		fail(w, 400, "invalid version request")
		return
	}
	op := "history"
	if r.URL.Path == "/restore" {
		op = "restore"
		if req.Offset != 0 || req.Path == "" || !drive.ValidID(req.Version) {
			fail(w, 400, "invalid version")
			return
		}
	} else if req.Version != "" || req.Revision != "" {
		fail(w, 400, "invalid history request")
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	a := s.account(id)
	f, ok := a.Folders[req.ID]
	if !ok {
		fail(w, 404, "folder unavailable")
		return
	}
	request := drive.Request{Op: op, Path: req.Path, Offset: req.Offset, Revision: req.Revision, Version: req.Version}
	s.operation(w, r, id, drive.Job{Root: f.Path, Identity: f.Identity, Policy: a.Settings, Panel: true, Request: request}, "")
}

func (s *server) operation(w http.ResponseWriter, r *http.Request, id auth.Identity, job drive.Job, name string) {
	v, err := s.execute(r.Context(), id, job)
	if err != nil {
		v = reply{Status: 503, Error: "file worker unavailable"}
	}
	req := job.Request
	switch req.Op {
	case "commit", "delete", "mkdir", "move", "restore":
		s.record(id, event{Op: req.Op, Folder: job.Root, Path: req.Path, Device: name, Status: v.Status})
	case "read", "upload", "changes", "versions", "cancel", "status":
		if v.Status >= 400 {
			s.record(id, event{Op: req.Op, Folder: job.Root, Path: req.Path, Device: name, Status: v.Status})
		}
	}
	if v.Error != "" {
		fail(w, v.Status, v.Error)
		return
	}
	send(w, v.Status, v.Result)
}
