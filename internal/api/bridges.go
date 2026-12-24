package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/stack"
)

func (s *Server) listBridges(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	st := s.Settings.Get()
	taken := map[string]bool{}
	for _, b := range st.Bridges {
		taken[b.ID] = true
	}
	suggest := map[string]string{}
	versions := map[string][]string{}
	for _, t := range bridges.Catalog {
		suggest[t.ID] = bridges.SuggestInstanceID(t.ID, taken)
		versions[t.ID] = s.Stack.BridgeVersions(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"catalog":   bridges.Catalog,
		"bridges":   s.Stack.Bridges(ctx),
		"suggest":   suggest,
		"versions":  versions,
		"checks":    s.Stack.VersionStatus(),
		"adminUser": st.AdminUser,
		"alerts":    !st.Alerts.Off,
		"problems":  s.Alerts.Problems(),
	})
}

func (s *Server) addBridge(w http.ResponseWriter, r *http.Request) {
	var req stack.NewBridge
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.ID, req.Version = strings.TrimSpace(req.ID), strings.TrimSpace(req.Version)
	if req.ID == "" {
		req.ID = req.Type
	}
	if err := bridges.ValidateInstanceID(req.ID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if t, ok := bridges.Lookup(req.Type); ok {
		if err := bridges.CheckSetup(t, req.Values); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	s.startJob(w, "Add bridge "+req.ID, func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.AddBridge(ctx, req, log)
	})
}

// setBridgeVersion pins a bridge to a version. An empty one follows the newest.
func (s *Server) setBridgeVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	id := r.PathValue("id")
	s.startJob(w, "Change "+id+"'s version", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.SetBridgeVersion(ctx, id, strings.TrimSpace(req.Version), log)
	})
}

func (s *Server) enableBridge(on bool) http.HandlerFunc {
	verb := "Turn off"
	if on {
		verb = "Turn on"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s.startJob(w, verb+" bridge "+id, func(ctx context.Context, log func(string, ...any)) error {
			return s.Stack.SetBridgeEnabled(ctx, id, on, log)
		})
	}
}

func (s *Server) removeBridge(w http.ResponseWriter, r *http.Request) {
	var req struct{ DeleteData bool }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	id := r.PathValue("id")
	s.startJob(w, "Remove bridge "+id, func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.RemoveBridge(ctx, id, req.DeleteData, log)
	})
}

func (s *Server) bridgeOptions(w http.ResponseWriter, r *http.Request) {
	opts, values, err := s.Stack.BridgeOptions(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"options": opts, "values": values})
}

func (s *Server) applyBridgeOptions(w http.ResponseWriter, r *http.Request) {
	var req struct{ Values map[string]any }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	id := r.PathValue("id")
	s.startJob(w, "Save "+id+" settings", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplyBridgeOptions(ctx, id, req.Values, log)
	})
}

// provisionRoutes are the parts of a bridge's provisioning API the UI uses
// for logins. Anything else is refused.
var provisionRoutes = []struct {
	method string
	path   *regexp.Regexp
}{
	{http.MethodGet, regexp.MustCompile(`^v3/whoami$`)},
	{http.MethodGet, regexp.MustCompile(`^v3/login/flows$`)},
	{http.MethodGet, regexp.MustCompile(`^v3/logins$`)},
	{http.MethodPost, regexp.MustCompile(`^v3/login/start/[A-Za-z0-9._-]+$`)},
	{http.MethodPost, regexp.MustCompile(`^v3/login/step/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/(user_input|cookies|display_and_wait)$`)},
	{http.MethodPost, regexp.MustCompile(`^v3/login/cancel/[A-Za-z0-9._-]+$`)},
	{http.MethodPost, regexp.MustCompile(`^v3/logout/[A-Za-z0-9._:@=+-]+$`)},
}

func provisionAllowed(method, path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	for _, rt := range provisionRoutes {
		if rt.method == method && rt.path.MatchString(path) {
			return true
		}
	}
	return false
}

// noteLogin keeps the bridge alerts in step with a login request that worked.
func (s *Server) noteLogin(bridge, userID, method, path string) {
	if method != http.MethodPost {
		return
	}
	if strings.HasPrefix(path, "v3/login/step/") {
		s.Alerts.Watch(bridge, userID)
	} else if login, ok := strings.CutPrefix(path, "v3/logout/"); ok {
		s.Alerts.Forget(bridge, userID, login)
	}
}

// provisionClient waits long enough for a QR code scan: display_and_wait
// steps are long polls.
var provisionClient = &http.Client{Timeout: 6 * time.Minute}

// provision forwards a login request to a bridge's provisioning API as the
// admin user. The bridge's shared secret never reaches the browser.
func (s *Server) provision(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	if st.AdminUser == "" {
		writeErr(w, http.StatusConflict, errors.New("set your Matrix ID on the Bridges page first; bridge logins belong to that account"))
		return
	}
	s.provisionAs(w, r, st.AdminUser)
}

// provisionAs forwards a login request to a bridge as userID: the admin's
// Matrix account from the admin UI, or the signed-in person's own on the
// portal. The bridge's shared secret never reaches the browser.
func (s *Server) provisionAs(w http.ResponseWriter, r *http.Request, userID string) {
	id, path := r.PathValue("id"), r.PathValue("path")
	st := s.Settings.Get()
	b, ok := st.Bridge(id)
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("there's no bridge called %q", id))
		return
	}
	if !b.Enabled {
		writeErr(w, http.StatusConflict, fmt.Errorf("turn %s on first", id))
		return
	}
	if !provisionAllowed(r.Method, path) {
		writeErr(w, http.StatusNotFound, errors.New("not a login route"))
		return
	}
	if t, _ := bridges.Lookup(b.Type); t.Framework != bridges.BridgeV2 {
		s.oldProvision(w, r, *b, t, userID)
		return
	}
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	target := bridges.Address(id) + "/_matrix/provision/" + strings.Join(segs, "/") + "?user_id=" + url.QueryEscape(userID)
	var body io.Reader
	if r.Method == http.MethodPost {
		body = io.LimitReader(r.Body, 256<<10)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+b.Secrets.Provisioning)
	if r.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := provisionClient.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return // the browser gave up waiting
		}
		writeErr(w, http.StatusBadGateway, fmt.Errorf("can't reach %s: %v. Check it's running on the Dashboard.", stack.BridgeService(id), err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		s.noteLogin(id, userID, r.Method, path)
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 4<<20))
}
