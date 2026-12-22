package api

import (
	"context"
	"net/http"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

func (s *Server) getPush(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.Push(r.Context()))
}

func (s *Server) putPush(w http.ResponseWriter, r *http.Request) {
	var req settings.Push
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// Only the Updates page changes images; a page left open must not undo that.
	req.Image = ""
	s.startJob(w, "Save push settings", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplyPush(ctx, req, log)
	})
}

// pushKey takes the Firebase service account key as JSON text. It's
// written next to Sygnal's config and never sent back.
func (s *Server) pushKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key string `json:"key"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	key := []byte(req.Key)
	if _, err := stack.ParseServiceAccount(key); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.startJob(w, "Save the Firebase key", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.SetPushKey(ctx, key, log)
	})
}

func (s *Server) enablePush(on bool) http.HandlerFunc {
	title := "Turn push off"
	if on {
		title = "Turn push on"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.startJob(w, title, func(ctx context.Context, log func(string, ...any)) error {
			return s.Stack.EnablePush(ctx, on, log)
		})
	}
}

func (s *Server) testPush(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.TestPush(r.Context()))
}
