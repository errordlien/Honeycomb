// Package api is the HTTP JSON API behind the web UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/ai"
	"github.com/errordlien/honeycomb/internal/alerts"
	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/auth"
	"github.com/errordlien/honeycomb/internal/checks"
	"github.com/errordlien/honeycomb/internal/jobs"
	"github.com/errordlien/honeycomb/internal/proxy"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
	"github.com/errordlien/honeycomb/internal/vault"
	"github.com/errordlien/honeycomb/internal/watch"
)

// Version is set at build time.
var Version = "dev"

type Server struct {
	Auth     *auth.Auth
	Settings *settings.Store
	Stack    *stack.Manager
	Jobs     *jobs.Runner
	AI       *ai.Service
	Alerts   *alerts.Monitor
	Watch    *watch.Watch
	Audit    *audit.Log
	Vault    *vault.Store
	UI       fs.FS

	paced    pace
	browsers browserLines
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("POST /api/setup/admin", s.setupAdmin)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/logout-everywhere", s.logoutEverywhere)
	mux.HandleFunc("POST /api/auth/link", s.linkAdmin)
	mux.HandleFunc("GET /api/auth/login", s.masLogin)
	mux.HandleFunc("GET /api/auth/callback", s.masCallback)

	// The user portal: people signed in with their own Matrix account.
	s.clientRoutes(mux)
	mux.HandleFunc("POST /api/me/login", s.portalLogin)
	mux.Handle("GET /api/me", s.userAuthed(s.myAccount))
	mux.Handle("POST /api/me/devices/{device}/remove", s.userAuthed(s.removeMyDevice))
	mux.Handle("GET /api/me/settings", s.userAuthed(s.mySettings))
	mux.Handle("POST /api/me/settings/theme", s.userAuthed(s.setMyTheme))
	mux.Handle("GET /api/me/swarm", s.userAuthed(s.mySwarm))
	mux.Handle("POST /api/me/swarm/open", s.userAuthed(s.openMySwarm))
	mux.Handle("GET /api/me/ai", s.userAuthed(s.myAI))
	mux.Handle("POST /api/me/ai/keys", s.userAuthed(s.createMyKey))
	mux.Handle("POST /api/me/ai/keys/{key}/delete", s.userAuthed(s.deleteMyKey))
	mux.Handle("POST /api/me/ai/reconnect", s.userAuthed(s.reconnectMyAI))
	mux.Handle("POST /api/me/ai/encryption", s.userAuthed(s.encryptMyAI))
	mux.Handle("POST /api/me/ai/approval", s.userAuthed(s.approveMyAI))
	mux.Handle("POST /api/me/ai/approval/confirm", s.userAuthed(s.confirmMyAI))
	mux.Handle("POST /api/me/ai/approval/cancel", s.userAuthed(s.cancelMyAI))
	mux.Handle("GET /api/me/bridges/{id}/provision/{path...}", s.userAuthed(s.myProvision))
	mux.Handle("POST /api/me/bridges/{id}/provision/{path...}", s.userAuthed(s.myProvision))

	mux.Handle("GET /api/settings", s.authed(s.getSettings))
	mux.Handle("PUT /api/settings", s.authed(s.putSettings))
	mux.Handle("POST /api/install", s.authed(s.install))
	mux.Handle("GET /api/updates", s.authed(s.getUpdates))
	mux.Handle("POST /api/updates", s.authed(s.runUpdates))
	mux.Handle("POST /api/updates/check", s.authed(s.checkUpdates))
	mux.Handle("GET /api/backups", s.authed(s.getBackups))
	mux.Handle("PUT /api/backups/settings", s.authed(s.putBackupSettings))
	mux.Handle("POST /api/backups/run", s.authed(s.runBackup))
	mux.Handle("POST /api/restore/list", s.authed(s.restoreList))
	mux.Handle("POST /api/restore", s.authed(s.restore))
	mux.Handle("GET /api/import/containers", s.authed(s.importCandidates))
	mux.Handle("POST /api/import/inspect", s.authed(s.importInspect))
	mux.Handle("GET /api/import/plan", s.authed(s.importPlan))
	mux.Handle("POST /api/import/run", s.authed(s.importRun))
	mux.Handle("GET /api/jobs/{id}", s.authed(s.job))

	mux.Handle("GET /api/services", s.authed(s.services))
	mux.Handle("GET /api/services/{svc}/logs", s.authed(s.logs))
	mux.Handle("POST /api/services/{svc}/restart", s.authed(s.restart))

	mux.Handle("GET /api/config/{svc}", s.authed(s.getConfig))
	mux.Handle("POST /api/config/{svc}/validate", s.authed(s.validate))
	mux.Handle("POST /api/config/{svc}/apply", s.authed(s.apply))
	mux.Handle("GET /api/config/{svc}/history", s.authed(s.history))
	mux.Handle("GET /api/config/{svc}/history/{id}", s.authed(s.snapshot))
	mux.Handle("POST /api/config/{svc}/history/{id}/revert", s.authed(s.revert))

	mux.Handle("GET /api/bridges", s.authed(s.listBridges))
	mux.Handle("POST /api/bridges", s.authed(s.addBridge))
	mux.Handle("POST /api/bridges/{id}/enable", s.authed(s.enableBridge(true)))
	mux.Handle("POST /api/bridges/{id}/disable", s.authed(s.enableBridge(false)))
	mux.Handle("POST /api/bridges/{id}/remove", s.authed(s.removeBridge))
	mux.Handle("POST /api/bridges/{id}/version", s.authed(s.setBridgeVersion))
	mux.Handle("GET /api/bridges/{id}/settings", s.authed(s.bridgeOptions))
	mux.Handle("POST /api/bridges/{id}/settings", s.authed(s.applyBridgeOptions))
	mux.Handle("GET /api/bridges/{id}/provision/{path...}", s.authed(s.provision))
	mux.Handle("POST /api/bridges/{id}/provision/{path...}", s.authed(s.provision))

	mux.Handle("GET /api/monitor", s.authed(s.monitor))
	mux.Handle("PUT /api/monitor/recovery", s.authed(s.putRecovery))
	mux.Handle("POST /api/bridges/{id}/rebuild", s.authed(s.rebuildBridge))

	mux.Handle("PUT /api/alerts", s.authed(s.putAlerts))
	mux.Handle("POST /api/alerts/test", s.authed(s.testAlert))

	mux.Handle("GET /api/auth", s.authed(s.getAuth))
	mux.Handle("PUT /api/auth", s.authed(s.putAuth))
	mux.Handle("POST /api/auth/enable", s.authed(s.enableAuth))
	mux.Handle("POST /api/auth/test-provider", s.authed(s.testProvider))

	mux.Handle("GET /api/push", s.authed(s.getPush))
	mux.Handle("PUT /api/push", s.authed(s.putPush))
	mux.Handle("POST /api/push/key", s.authed(s.pushKey))
	mux.Handle("POST /api/push/enable", s.authed(s.enablePush(true)))
	mux.Handle("POST /api/push/disable", s.authed(s.enablePush(false)))
	mux.Handle("POST /api/push/test", s.authed(s.testPush))

	mux.Handle("GET /api/calls", s.authed(s.getCalls))
	mux.Handle("PUT /api/calls", s.authed(s.putCalls))
	mux.Handle("POST /api/calls/enable", s.authed(s.enableCalls(true)))
	mux.Handle("POST /api/calls/disable", s.authed(s.enableCalls(false)))
	mux.Handle("POST /api/calls/test", s.authed(s.testCalls))

	mux.Handle("GET /api/ai", s.authed(s.getAI))
	mux.Handle("PUT /api/ai", s.authed(s.putAI))
	mux.Handle("POST /api/ai/forget", s.authed(s.forgetAI))

	mux.Handle("GET /api/swarm", s.authed(s.getSwarm))
	mux.Handle("PUT /api/swarm", s.authed(s.putSwarm))
	mux.HandleFunc("GET /api/swarm/keys", s.swarmKeys)
	mux.HandleFunc("PUT /api/swarm/keys", s.swarmKeys)
	mux.Handle("GET /api/tools", s.authed(s.getTools))
	mux.Handle("POST /api/tools/{tool}/enable", s.authed(s.enableTool(true)))
	mux.Handle("POST /api/tools/{tool}/disable", s.authed(s.enableTool(false)))
	mux.Handle("POST /api/tools/{tool}/test", s.authed(s.testTool))

	mux.Handle("GET /api/users", s.authed(s.listUsers))
	mux.Handle("POST /api/users", s.authed(s.createUser))
	mux.Handle("POST /api/users/{id}/change", s.authed(s.changeUser))
	mux.Handle("GET /api/invites", s.authed(s.listInvites))
	mux.Handle("POST /api/invites", s.authed(s.createInvite))
	mux.Handle("POST /api/invites/{token}/delete", s.authed(s.deleteInvite))
	mux.Handle("GET /api/usage", s.authed(s.usage))

	mux.Handle("GET /api/proxy/{kind}", s.authed(s.proxy))
	mux.Handle("POST /api/checks", s.authed(s.checks))

	// Public: the delegation files, for proxies that can't serve a fixed body.
	mux.HandleFunc("GET /.well-known/matrix/server", s.wellKnown(proxy.WellKnownServer))
	mux.HandleFunc("GET /.well-known/matrix/client", s.wellKnown(proxy.WellKnownClient))

	mux.Handle("/", s.ui())
	return s.splitAI(s.splitSwarm(securityHeaders(mux)))
}

// splitAI sends the public AI address to the MCP endpoint and nothing else,
// so putting that address on the internet never exposes this UI.
func (s *Server) splitAI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.AI != nil && s.AI.Handles(r) {
			s.AI.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:")
		// Writes must be JSON, which browsers can't send cross-site without
		// a CORS preflight that this server never approves.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/") {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				writeErr(w, http.StatusUnsupportedMediaType, errors.New("send JSON"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authed(fn http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Auth.Authenticated(r) {
			writeErr(w, http.StatusUnauthorized, errors.New("sign in first"))
			return
		}
		// Service names end up in file paths; only known ones get through.
		if svc := r.PathValue("svc"); svc != "" && !s.Stack.Known(svc) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("unknown service %q", svc))
			return
		}
		s.audited(s.Auth.Admin(r), true, w, r, func(w http.ResponseWriter) { fn(w, r) })
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	return dec.Decode(v)
}

// remoteAddr is the address a request comes from, for counting failed
// sign-ins. A trusted proxy's word is taken for who it forwards for; anyone
// else could write what they like in that header.
func (s *Server) remoteAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	trusted, err := s.Settings.Get().Proxy.TrustedPrefixes()
	if err != nil || !within(host, trusted) {
		return host
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	// The nearest hop is last; earlier ones may be made up by the visitor.
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		host = hop.Unmap().String()
		if !within(host, trusted) {
			break
		}
	}
	return host
}

// gateway reports whether a peer is the gateway of one of Honeycomb's own
// networks. Docker sometimes passes every visitor on from there, so it must
// not be taken for the reverse proxy.
func gateway(peer string) bool {
	addrs, _ := net.InterfaceAddrs()
	var own []netip.Prefix
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && !p.Addr().IsLoopback() {
			own = append(own, p)
		}
	}
	host, _, _ := net.SplitHostPort(peer)
	return isGateway(host, own)
}

// isGateway goes by Docker giving gateways the first address of a network.
func isGateway(host string, own []netip.Prefix) bool {
	a, err := netip.ParseAddr(host)
	return err == nil && slices.ContainsFunc(own, func(p netip.Prefix) bool {
		return p.Masked().Addr().Next() == a.Unmap().WithZone("")
	})
}

func within(host string, prefixes []netip.Prefix) bool {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap().WithZone("")
	return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}

// --- auth & setup ------------------------------------------------------------

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	out := map[string]any{
		"version":       Version,
		"hasAdmin":      s.Auth.HasAdmin(),
		"authenticated": s.Auth.Authenticated(r),
		"setupComplete": st.SetupComplete,
		"masLogin":      masLoginReady(st),
		"user":          s.Auth.User(r),
		"portalMas":     portalMASReady(st),
		// Matrix passwords don't work here once MAS has the accounts.
		"portalClosed": st.Auth.Enabled && !portalMASReady(st),
		"linkAdmin":    s.canLinkAdmin(r, st),
	}
	if s.Auth.Authenticated(r) {
		// Helps the admin fill in the proxy's address in Settings.
		out["peer"], _, _ = net.SplitHostPort(r.RemoteAddr)
		out["client"] = s.remoteAddr(r)
		// Everyone who comes through the proxy counts as one visitor until
		// the admin says which address is the proxy's.
		out["proxyUnknown"] = st.Proxy.Trusted == "" && r.Header.Get("X-Forwarded-For") != "" && !gateway(r.RemoteAddr)
		if j, ok := s.Jobs.Active(); ok {
			out["activeJob"] = j
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) setupAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct{ Token, Password string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if s.Auth.HasAdmin() {
		writeErr(w, http.StatusConflict, errors.New("an admin password is already set; sign in instead"))
		return
	}
	key := "setup " + s.remoteAddr(r)
	if !s.Auth.Attempt(key) {
		writeErr(w, http.StatusTooManyRequests, auth.ErrTooMany)
		return
	}
	if !s.Auth.CheckSetupToken(req.Token) {
		s.signIn(r, "", "setup token", audit.Refused)
		writeErr(w, http.StatusForbidden, errors.New("that setup token is wrong. Find it in the Honeycomb container's log"))
		return
	}
	s.Auth.Succeed(key)
	if err := s.Auth.SetPassword(req.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Auth.IssueSession(w, r, "")
	s.signIn(r, "admin", "setup token, and set the admin password", audit.OK)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// checkAdminPassword answers the request itself when pw is wrong.
func (s *Server) checkAdminPassword(w http.ResponseWriter, r *http.Request, pw string) bool {
	err := s.Auth.CheckPassword(s.Auth.From(r, "", s.remoteAddr(r)), pw)
	if errors.Is(err, auth.ErrTooMany) {
		// Not in the audit log, which this would let strangers fill.
		writeErr(w, http.StatusTooManyRequests, err)
	} else if err != nil {
		s.signIn(r, "", "admin password", audit.Refused)
		writeErr(w, http.StatusUnauthorized, err)
	}
	return err == nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct{ Password string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !s.checkAdminPassword(w, r, req.Password) {
		return
	}
	s.Auth.IssueSession(w, r, "")
	s.signIn(r, "admin", "admin password", audit.OK)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.Auth.SignOut(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// logoutEverywhere ends every session of whoever asks, on every browser.
func (s *Server) logoutEverywhere(w http.ResponseWriter, r *http.Request) {
	if u := s.Auth.User(r); u != "" {
		s.Audit.Add(audit.Entry{Who: u, From: s.remoteAddr(r), Action: "sign out everywhere", Result: audit.OK})
		s.Auth.EndUser(u)
		if err := s.Stack.SwarmSignOut(r.Context(), u); err != nil {
			log.Printf("Signing %s out of Swarm's page: %v", u, err)
		}
	}
	if s.Auth.Authenticated(r) {
		s.Audit.Add(audit.Entry{Who: s.Auth.Admin(r), From: s.remoteAddr(r), Action: "sign out everywhere", Detail: "admin side", Result: audit.OK})
		s.Auth.EndAdmins()
	}
	s.logout(w, r)
}

// --- settings & install --------------------------------------------------------

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Settings.Get())
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	cur := s.Settings.Get()
	next := cur
	if err := readJSON(r, &next); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// Fields the UI never sees stay as they are.
	next.Version, next.SetupComplete, next.Admin, next.Secrets = cur.Version, cur.SetupComplete, cur.Admin, cur.Secrets
	next.Postgres.Password = cur.Postgres.Password
	next.Bridges, next.DoublePuppet, next.Auth, next.Push, next.Calls, next.AI, next.Swarm, next.Tools = cur.Bridges, cur.DoublePuppet, cur.Auth, cur.Push, cur.Calls, cur.AI, cur.Swarm, cur.Tools
	// Ports kept open from before can be closed here, not opened: an address
	// for the proxy does that.
	next.Proxy.KeepPorts = cur.Proxy.KeepPorts && next.Proxy.KeepPorts && next.Proxy.Upstream == cur.Proxy.Upstream
	if err := next.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if cur.SetupComplete && next.AdminUser != "" && next.AdminUser != cur.AdminUser {
		// The bridges give this name admin rights, so it must be somebody's already.
		if err := s.Stack.CheckAccount(r.Context(), next.AdminUser); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	if !cur.SetupComplete {
		saved, err := s.Settings.Update(func(st *settings.Settings) error { *st = next; return nil })
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"settings": saved})
		return
	}
	s.startJob(w, "Apply settings", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplySettings(ctx, next, log)
	})
}

func (s *Server) install(w http.ResponseWriter, r *http.Request) {
	if s.Settings.Get().SetupComplete {
		writeErr(w, http.StatusConflict, errors.New("Honeycomb is already installed"))
		return
	}
	s.startJob(w, "Install Honeycomb", s.Stack.Install)
}

func (s *Server) startJob(w http.ResponseWriter, title string, fn func(context.Context, func(string, ...any)) error) {
	j, err := s.Jobs.Start(title, fn)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if a, ok := w.(*auditWriter); ok {
		a.job = j.ID
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": j})
}

func (s *Server) job(w http.ResponseWriter, r *http.Request) {
	j, ok := s.Jobs.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such job"))
		return
	}
	writeJSON(w, http.StatusOK, j)
}

// --- services ----------------------------------------------------------------

func (s *Server) services(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{"services": s.Stack.Status(ctx)})
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 || tail > 5000 {
		tail = 300
	}
	out, err := s.Stack.Logs(r.Context(), r.PathValue("svc"), tail)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": out})
}

func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	svc := r.PathValue("svc")
	s.startJob(w, "Restart "+svc, func(ctx context.Context, log func(string, ...any)) error {
		err := s.Stack.Restart(ctx, svc, log)
		if id, ok := strings.CutPrefix(svc, stack.BridgeService("")); ok && err == nil {
			s.Watch.Restarted(id)
		}
		return err
	})
}

// --- Advanced config ---------------------------------------------------------

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	svc := r.PathValue("svc")
	st := s.Settings.Get()
	eff, o, err := s.Stack.Effective(svc, st)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	paths := o.Paths()
	if paths == nil {
		paths = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"yaml": string(eff), "overridden": paths})
}

func (s *Server) validate(w http.ResponseWriter, r *http.Request) {
	var req struct{ YAML string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	writeJSON(w, http.StatusOK, s.Stack.Validate(ctx, r.PathValue("svc"), []byte(req.YAML)))
}

func (s *Server) apply(w http.ResponseWriter, r *http.Request) {
	var req struct{ YAML, Reason string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	svc := r.PathValue("svc")
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "Edited in Advanced"
	}
	s.startJob(w, "Apply "+svc+" config", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.Apply(ctx, svc, []byte(req.YAML), reason, log)
	})
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	h, err := s.Stack.History(r.PathValue("svc"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": h})
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.Stack.SnapshotConfig(r.PathValue("svc"), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"yaml": string(cfg)})
}

func (s *Server) revert(w http.ResponseWriter, r *http.Request) {
	svc, id := r.PathValue("svc"), r.PathValue("id")
	s.startJob(w, "Revert "+svc+" config", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.Revert(ctx, svc, id, log)
	})
}

// --- proxy & checks ----------------------------------------------------------

func (s *Server) proxy(w http.ResponseWriter, r *http.Request) {
	cfg, err := proxy.Generate(r.PathValue("kind"), s.Settings.Get())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	out := struct {
		proxy.Config
		// Neighbours are the other containers on Honeycomb's network; null
		// when Docker couldn't say.
		Neighbours []string `json:"neighbours"`
	}{Config: cfg}
	if cfg.ByName {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		out.Neighbours, _ = s.Stack.Neighbours(ctx)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) checks(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{"results": checks.Run(ctx, s.Settings.Get(), s.Stack.SynapseURL())})
}

func (s *Server) wellKnown(body func(settings.Settings) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st := s.Settings.Get()
		if !st.SetupComplete {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		io.WriteString(w, body(st))
	}
}

// --- UI ------------------------------------------------------------------------

// ui serves the built web app, falling back to index.html for client routes.
func (s *Server) ui() http.Handler {
	files := http.FileServerFS(s.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, http.StatusNotFound, errors.New("no such endpoint"))
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if _, err := fs.Stat(s.UI, p); err == nil {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		index, err := fs.ReadFile(s.UI, "index.html")
		if err != nil {
			http.Error(w, "The web UI wasn't built into this binary. Run `npm run build` in web/ first.", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(index)
	})
}
