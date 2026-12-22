package ai

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is Honeycomb's version, shown to assistants.
var Version = "dev"

// PublicPaths are the only paths the reverse proxy sends here.
var PublicPaths = []string{"/mcp", "/oauth/", "/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"}

const keyInfo = "key"

func (s *Service) newPublicHandler() http.Handler {
	mux := http.NewServeMux()
	for _, suffix := range []string{"", "/mcp"} {
		mux.HandleFunc("GET /.well-known/oauth-protected-resource"+suffix, s.oauth.resourceMetadata)
		mux.HandleFunc("GET /.well-known/oauth-authorization-server"+suffix, s.oauth.serverMetadata)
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
			ResourceMetadataURL:    s.oauth.base() + "/.well-known/oauth-protected-resource/mcp",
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
	return want != "" && strings.EqualFold(strings.TrimSuffix(host, "."), want)
}

// ServeHTTP answers the AI address.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	if st := s.settings.Get(); !st.AI.Enabled || !st.SetupComplete {
		http.NotFound(w, r)
		return
	}
	s.public.ServeHTTP(w, r)
}
