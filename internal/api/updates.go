package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/stack"
)

// ReleasesURL is where Honeycomb looks for its own newer releases.
var ReleasesURL = "https://api.github.com/repos/errordlien/Honeycomb/releases/latest"

type release struct {
	Tag   string `json:"tag_name"`
	URL   string `json:"html_url"`
	Notes string `json:"body"`
}

var releaseCache struct {
	sync.Mutex
	at  time.Time
	rel *release
	err string
}

// latestRelease asks GitHub at most every six hours.
// HONEYCOMB_UPDATE_CHECK=off turns it off.
func latestRelease(ctx context.Context) (*release, string) {
	if !stack.UpdateChecks() {
		return nil, "Checking for new Honeycomb releases is turned off (HONEYCOMB_UPDATE_CHECK=off)."
	}
	c := &releaseCache
	c.Lock()
	defer c.Unlock()
	if time.Since(c.at) < 6*time.Hour && (c.rel != nil || c.err != "") {
		return c.rel, c.err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ReleasesURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "honeycomb/"+Version)
	c.at, c.rel, c.err = time.Now(), nil, ""
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.err = "Couldn't check for a new Honeycomb release: " + err.Error()
		return nil, c.err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, "" // no releases yet
	}
	if resp.StatusCode != http.StatusOK {
		c.err = "Couldn't check for a new Honeycomb release: GitHub answered " + resp.Status
		return nil, c.err
	}
	var r release
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		c.err = "Couldn't read GitHub's answer about releases"
		return nil, c.err
	}
	c.rel = &r
	return c.rel, ""
}

func (s *Server) getUpdates(w http.ResponseWriter, r *http.Request) {
	hc := map[string]any{"current": Version}
	rel, msg := latestRelease(r.Context())
	if rel != nil {
		hc["latest"], hc["url"], hc["notes"] = rel.Tag, rel.URL, rel.Notes
		hc["newer"] = stack.CompareVersions(Version, rel.Tag) < 0
	}
	if msg != "" {
		hc["note"] = msg
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"services":  s.Stack.Updates(),
		"bridges":   s.Stack.VersionStatus(),
		"honeycomb": hc,
	})
}

// checkUpdates asks for new bridge versions now, then answers like getUpdates.
func (s *Server) checkUpdates(w http.ResponseWriter, r *http.Request) {
	// A failure is part of the answer: VersionStatus holds it.
	_ = s.Stack.CheckVersions(r.Context())
	s.getUpdates(w, r)
}

func (s *Server) runUpdates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Services []string `json:"services"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(req.Services) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("pick what to update"))
		return
	}
	auditDetail(w, strings.Join(req.Services, ", "))
	s.startJob(w, "Update services", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.Update(ctx, req.Services, log)
	})
}
