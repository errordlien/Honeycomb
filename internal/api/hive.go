package api

import (
	"errors"
	"net/http"

	"github.com/errordlien/honeycomb/internal/hive"
	"github.com/errordlien/honeycomb/internal/stack"
)

// Settings that follow the person across Hive apps. The theme is the only
// one Honeycomb has a use for.

var themes = map[string]bool{"system": true, "light": true, "dark": true}

func (s *Server) mySettings(w http.ResponseWriter, r *http.Request, user string) {
	doc, err := s.Stack.HiveSettings(r.Context(), user, hive.Shared)
	if errors.Is(err, stack.ErrNoHiveSettings) {
		writeJSON(w, http.StatusOK, map[string]any{"synced": false, "theme": ""})
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var theme string
	if !doc.Get("theme", &theme) || !themes[theme] {
		theme = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"synced": true, "theme": theme})
}

func (s *Server) setMyTheme(w http.ResponseWriter, r *http.Request, user string) {
	var req struct {
		Theme string `json:"theme"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !themes[req.Theme] {
		writeErr(w, http.StatusBadRequest, errors.New("the theme is system, light or dark"))
		return
	}
	err := s.Stack.SetHiveSetting(r.Context(), user, hive.Shared, "theme", req.Theme)
	if err != nil && !errors.Is(err, stack.ErrNoHiveSettings) {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"synced": err == nil})
}
