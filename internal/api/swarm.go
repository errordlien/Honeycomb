package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"

	"github.com/errordlien/honeycomb/internal/proxy"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

// swarmPath is where Swarm's page is on the Matrix address. The reverse proxy
// sends all of proxy.ClientPath to Honeycomb already.
const swarmPath = proxy.ClientPath + "swarm"

// splitSwarm passes Swarm's page through. It only answers on the Matrix
// address: anywhere else it would share an origin, and so cookies and
// scripts, with Honeycomb's own pages.
func (s *Server) splitSwarm(next http.Handler) http.Handler {
	return s.swarmTo(render.SwarmURL(), next)
}

func (s *Server) swarmTo(address string, next http.Handler) http.Handler {
	to, err := url.Parse(address)
	if err != nil {
		panic(err)
	}
	pass := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			// Its own cookie and nobody else's.
			own := ""
			if c, err := r.In.Cookie("swarm"); err == nil {
				own = c.Name + "=" + c.Value
			}
			r.Out.Header.Del("Cookie")
			if own != "" {
				r.Out.Header.Set("Cookie", own)
			}
			r.Out.Header.Del("Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			if r.Context().Err() == nil {
				writeJSON(w, http.StatusBadGateway, map[string]string{"problem": "Swarm isn't answering. It may be starting; try again in a minute."})
			}
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != swarmPath && !strings.HasPrefix(r.URL.Path, swarmPath+"/") {
			next.ServeHTTP(w, r)
			return
		}
		// Nothing that points outside the page once it's tidied up.
		tidy := strings.TrimSuffix(r.URL.Path, "/") == path.Clean(r.URL.Path)
		st := s.Settings.Get()
		if !tidy || !st.SetupComplete || !st.Swarm.Enabled || !onHost(r, st.PublicHost()) {
			http.NotFound(w, r)
			return
		}
		pass.ServeHTTP(w, r)
	})
}

// onHost reports whether a request was made to host, on any port.
func onHost(r *http.Request, host string) bool {
	got := r.Host
	if h, _, err := net.SplitHostPort(got); err == nil {
		got = h
	}
	return host != "" && strings.EqualFold(strings.TrimSuffix(got, "."), host)
}

func (s *Server) getSwarm(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.Swarm(r.Context()))
}

func (s *Server) putSwarm(w http.ResponseWriter, r *http.Request) {
	var req settings.Swarm
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	st := s.Settings.Get()
	if req.Enabled && !st.Swarm.Enabled && onHost(r, st.PublicHost()) {
		// Swarm's page would then be on the same origin as this one.
		writeErr(w, http.StatusBadRequest, errors.New("you're using Honeycomb at the Matrix address now, which only /_honeycomb/ should reach. Open Honeycomb by its IP address or a name of its own first"))
		return
	}
	// Only the Updates page changes images; a page left open must not undo that.
	req.Image = ""
	s.startJob(w, "Save Swarm settings", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplySwarm(ctx, req, log)
	})
}

// mySwarm tells a person whether there's an assistant to write to.
func (s *Server) mySwarm(w http.ResponseWriter, r *http.Request, _ string) {
	st := s.Settings.Get()
	writeJSON(w, http.StatusOK, map[string]any{"enabled": st.Swarm.Enabled, "botId": st.SwarmBotID()})
}

// openMySwarm answers with a link that opens the person's own page once.
func (s *Server) openMySwarm(w http.ResponseWriter, r *http.Request, user string) {
	link, err := s.Stack.SwarmTicket(r.Context(), user)
	switch {
	case errors.Is(err, stack.ErrSwarmOff):
		writeErr(w, http.StatusConflict, err)
	case err != nil:
		writeErr(w, http.StatusBadGateway, err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"url": link})
	}
}
