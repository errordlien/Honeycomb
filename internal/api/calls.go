package api

import (
	"context"
	"net/http"

	"github.com/errordlien/honeycomb/internal/settings"
)

func (s *Server) getCalls(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.Calls(r.Context()))
}

func (s *Server) putCalls(w http.ResponseWriter, r *http.Request) {
	var req settings.Calls
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.startJob(w, "Save call settings", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplyCalls(ctx, req, log)
	})
}

func (s *Server) enableCalls(on bool) http.HandlerFunc {
	title := "Turn calls off"
	if on {
		title = "Turn calls on"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.startJob(w, title, func(ctx context.Context, log func(string, ...any)) error {
			return s.Stack.EnableCalls(ctx, on, log)
		})
	}
}

func (s *Server) testCalls(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.TestCalls(r.Context()))
}
