package api

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/errordlien/honeycomb/internal/stack"
)

// importState keeps the last dry run, so the wizard can show it after the
// job that made it finishes.
var importState struct {
	sync.Mutex
	plan *stack.ImportPlan
	err  string
}

func (s *Server) importCandidates(w http.ResponseWriter, r *http.Request) {
	list, err := s.Stack.ImportCandidates(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"containers": list})
}

func (s *Server) importInspect(w http.ResponseWriter, r *http.Request) {
	if s.Settings.Get().SetupComplete {
		writeErr(w, http.StatusConflict, errors.New("Honeycomb is already installed. Import into a fresh Honeycomb, with an empty data folder"))
		return
	}
	var src stack.ImportSource
	if err := readJSON(r, &src); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	importState.Lock()
	importState.plan, importState.err = nil, ""
	importState.Unlock()
	s.startJob(w, "Dry run of the import", func(ctx context.Context, log func(string, ...any)) error {
		plan, err := s.Stack.InspectImport(ctx, src, log)
		importState.Lock()
		defer importState.Unlock()
		if err != nil {
			importState.err = err.Error()
			return err
		}
		importState.plan = plan
		if plan.OK {
			log("Nothing was changed. Check the results below, then import.")
		} else {
			log("Nothing was changed. Some things need fixing before the import can run; see below.")
		}
		return nil
	})
}

func (s *Server) importPlan(w http.ResponseWriter, r *http.Request) {
	importState.Lock()
	defer importState.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"plan": importState.plan, "error": importState.err})
}

func (s *Server) importRun(w http.ResponseWriter, r *http.Request) {
	if s.Settings.Get().SetupComplete {
		writeErr(w, http.StatusConflict, errors.New("Honeycomb is already installed"))
		return
	}
	var req struct {
		Source  stack.ImportSource  `json:"source"`
		Options stack.ImportOptions `json:"options"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.startJob(w, "Import the old server", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.Import(ctx, req.Source, req.Options, log)
	})
}
