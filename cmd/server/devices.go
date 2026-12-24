package main

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/PaNasMs/module-drive/internal/drive"
	"github.com/PaNasMs/module-sdk/auth"
)

func allowedFolder(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) < 4 && !(len(parts) == 3 && parts[1] == "home" && parts[2] != "") {
		return false
	}
	switch parts[1] {
	case "home", "srv", "mnt", "media":
		for _, part := range parts[2:] {
			if strings.HasPrefix(part, ".") {
				return false
			}
		}
		return true
	}
	return false
}

func (s *server) devicesAPI(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	if r.Method == "GET" {
		list := []device{}
		s.mu.RLock()
		for _, g := range s.devices {
			if sameOwner(g.Owner, id) {
				list = append(list, g.Device)
			}
		}
		s.mu.RUnlock()
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		send(w, 200, map[string]any{"devices": list})
		return
	}
	var req struct {
		Name     string `json:"name"`
		Folder   string `json:"folder"`
		FolderID string `json:"folderId"`
		ID       string `json:"id"`
	}
	if drive.Decode(http.MaxBytesReader(w, r.Body, 8192), &req) != nil {
		fail(w, 400, "invalid device request")
		return
	}
	switch r.Method {
	case "POST":
		req.Name = strings.TrimSpace(req.Name)
		if req.ID != "" || req.Name == "" || len(req.Name) > 128 || !allowedFolder(req.Folder) {
			fail(w, 400, "select a data folder and name the device")
			return
		}
		job := drive.Job{Root: req.Folder}
		if req.FolderID != "" {
			s.mu.RLock()
			f, ok := s.account(id).Folders[req.FolderID]
			s.mu.RUnlock()
			if !ok || f.Path != req.Folder {
				fail(w, 409, "folder changed")
				return
			}
			job.Panel = true
			job.Request.Op = "check"
			job.Identity = f.Identity
		}
		v, err := s.execute(r.Context(), id, job)
		if req.FolderID != "" && (err != nil || v.Identity != job.Identity) {
			fail(w, 409, "folder changed")
			return
		}
		if err != nil || v.Status != 200 || !drive.ValidID(v.Identity) {
			fail(w, 403, "cannot enroll this folder")
			return
		}
		d := device{drive.RandomID(), req.Name, req.Folder, time.Now().Unix()}
		token := drive.RandomID()
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.registerFolder(w, id, folder{req.Folder, v.Identity}, req.FolderID) == "" {
			return
		}
		next := maps.Clone(s.devices)
		next[key] = grant{d, id, v.Identity}
		if err = s.save(next); err != nil {
			fail(w, 503, "check device registration")
			return
		}
		s.record(id, event{Op: "enroll", Folder: d.Folder, Device: d.Name, Status: 201})
		send(w, 201, map[string]any{"device": d, "token": token})
	case "DELETE":
		s.mu.Lock()
		defer s.mu.Unlock()
		next := maps.Clone(s.devices)
		for key, g := range next {
			if sameOwner(g.Owner, id) && g.Device.ID == req.ID {
				delete(next, key)
				if err := s.save(next); err != nil {
					fail(w, 503, "check device registration")
					return
				}
				s.record(id, event{Op: "revoke", Folder: g.Device.Folder, Device: g.Device.Name, Status: 200})
				send(w, 200, map[string]bool{"revoked": true})
				return
			}
		}
		fail(w, 404, "device unavailable")
	default:
		fail(w, 405, "unsupported method")
	}
}
