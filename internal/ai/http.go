package ai

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is Honeycomb's version, shown to assistants.
var Version = "dev"

// The descriptions apps look up before they sign in. With a path in the AI
// address, that path goes after these.
var wellKnown = []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"}

// PathPattern matches the only paths the reverse proxy sends here.
func PathPattern(a settings.AI) string {
	// [.] and not an escaped dot, which YAML strings don't take.
	return fmt.Sprintf(`^(%[1]s/(mcp|oauth|[.]well-known)(/|$)|/[.]well-known/oauth-(protected-resource|authorization-server)%[1]s(/|$))`, a.Path())
}

// route turns a request's path into one the handler knows, or "" when it
// isn't under the AI address. base is the path of that address.
func route(base, path string) string {
	if base == "" {
		return path
	}
	if p, ok := strings.CutPrefix(path, base); ok && strings.HasPrefix(p, "/") {
		return p
	}
	for _, w := range wellKnown {
		if p, ok := strings.CutPrefix(path, w+base); ok && (p == "" || p[0] == '/') {
			return w + p
		}
	}
	return ""
}

const keyInfo = "key"

func (s *Service) newPublicHandler() http.Handler {
	mux := http.NewServeMux()
	for _, suffix := range []string{"", "/mcp"} {
		mux.HandleFunc("GET "+wellKnown[0]+suffix, s.oauth.resourceMetadata)
		mux.HandleFunc("GET "+wellKnown[1]+suffix, s.oauth.serverMetadata)
	}
	mux.HandleFunc("POST /oauth/register", s.oauth.register)
	mux.HandleFunc("GET /oauth/authorize", s.oauth.authorize)
	mux.HandleFunc("POST /oauth/authorize", s.oauth.authorize)
	mux.HandleFunc("POST /oauth/token", s.oauth.token)

	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		info := auth.TokenInfoFromContext(r.Context())
		if info == nil {
			return nil
		}
		k, ok := info.Extra[keyInfo].(Key)
		if !ok {
			return nil
		}
		return s.server(k, Version)
	}, &mcp.StreamableHTTPOptions{
		// Each request stands alone, so restarts don't break connections.
		Stateless:    true,
		JSONResponse: true,
		// Handler only lets the AI host through, and every request needs a
		// key a web page can't have, so DNS rebinding gains nothing.
		DisableLocalhostProtection: true,
	})
	verify := func(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		k, err := s.store.lookup(token)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", auth.ErrInvalidToken, err)
		}
		s.store.touch(k.ID)
		return &auth.TokenInfo{UserID: k.User, Extra: map[string]any{keyInfo: k}}, nil
	}
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		// Some apps only offer an X-API-Key field.
		if key := r.Header.Get("X-API-Key"); key != "" && r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL:    s.settings.Get().AI.MetadataURL(),
			AllowMissingExpiration: true,
		})(handler).ServeHTTP(w, r)
	})
	return mux
}

// Handles reports whether a request came in on the AI address. Those must
// never reach Honeycomb's own UI or API, whether AI access is on or not. The
// exception is an old address that something else took over since.
func (s *Service) Handles(r *http.Request) bool {
	st := s.settings.Get()
	want := st.AI.Host()
	if !st.AI.Enabled && st.AIHostTaken() != "" {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if want == "" || !strings.EqualFold(strings.TrimSuffix(host, "."), want) {
		return false
	}
	// The rest of the Matrix address has other uses.
	return !st.AIShared() || route(st.AI.Path(), r.URL.Path) != ""
}

// ServeHTTP answers the AI address.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	st := s.settings.Get()
	path := route(st.AI.Path(), r.URL.Path)
	if !st.AI.Enabled || !st.SetupComplete || path == "" {
		http.NotFound(w, r)
		return
	}
	r = r.Clone(r.Context())
	r.URL.Path, r.URL.RawPath = path, ""
	s.public.ServeHTTP(w, r)
}
