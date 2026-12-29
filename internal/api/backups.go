package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/errordlien/honeycomb/internal/auth"
	"github.com/errordlien/honeycomb/internal/settings"
)

func (s *Server) getBackups(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	list, err := s.Stack.Backups(r.Context())
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": st.Backup,
		"password": st.Backup.Password != "",
		"folder":   s.Stack.BackupFolder(st),
		"backups":  list,
		"error":    msg,
	})
}

func (s *Server) putBackupSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		settings.Backup
		// NewPassword replaces the backup password; "" turns encryption
		// off, and leaving it out changes nothing.
		NewPassword *string `json:"newPassword"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	b := req.Backup
	if p := req.NewPassword; p != nil && *p != "" && utf8.RuneCountInString(*p) < auth.MinPassword {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("the backup password needs at least %d characters", auth.MinPassword))
		return
	}
	if err := b.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	saved, err := s.Settings.Update(func(cur *settings.Settings) error {
		b.LastRun, b.LastError = cur.Backup.LastRun, cur.Backup.LastError
		b.Password = cur.Backup.Password
		if req.NewPassword != nil {
			b.Password = *req.NewPassword
		}
		cur.Backup = b
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": saved.Backup, "password": saved.Backup.Password != "", "folder": s.Stack.BackupFolder(saved)})
}

func (s *Server) runBackup(w http.ResponseWriter, r *http.Request) {
	if !s.Settings.Get().SetupComplete {
		writeErr(w, http.StatusConflict, errors.New("install Honeycomb first"))
		return
	}
	s.startJob(w, "Back up now", func(ctx context.Context, log func(string, ...any)) error {
		_, err := s.Stack.Backup(ctx, "by hand", true, log)
		return err
	})
}

func (s *Server) restoreList(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Folder string `json:"folder"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	list, err := s.Stack.BackupsIn(r.Context(), req.Folder)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": list})
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	if s.Settings.Get().SetupComplete {
		writeErr(w, http.StatusConflict, errors.New("Honeycomb is already installed. Restore into a fresh Honeycomb, with an empty data folder"))
		return
	}
	var req struct {
		Folder   string `json:"folder"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	auditDetail(w, req.Name)
	s.startJob(w, "Restore a backup", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.Restore(ctx, req.Folder, req.Name, req.Password, log)
	})
}
