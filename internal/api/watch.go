package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/errordlien/honeycomb/internal/alerts"
	"github.com/errordlien/honeycomb/internal/watch"
)

// monitor is the live page. since leaves out the graphs' points the page
// already has.
func (s *Server) monitor(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseFloat(r.URL.Query().Get("since"), 64)
	st := s.Settings.Get()
	writeJSON(w, http.StatusOK, struct {
		watch.View
		Alerts    bool             `json:"alerts"`
		AdminUser string           `json:"adminUser"`
		Problems  []alerts.Current `json:"problems"`
	}{s.Watch.View(since), !st.Alerts.Off, st.AdminUser, s.Alerts.Problems()})
}

func (s *Server) putRecovery(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On bool `json:"on"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.Watch.SetAuto(req.On); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// rebuildBridge only ever runs when a person asks for it.
func (s *Server) rebuildBridge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.startJob(w, "Rebuild bridge "+id, func(ctx context.Context, log func(string, ...any)) error {
		err := s.Stack.RebuildBridge(ctx, id, log)
		s.Watch.Rebuilt(id, err)
		return err
	})
}
