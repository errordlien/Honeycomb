package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

// authRequest is the Sign-in page's form. Client secrets are write-only:
// an empty one keeps the stored secret.
type authRequest struct {
	PublicURL    string            `json:"publicUrl"`
	HoneycombURL string            `json:"honeycombUrl"`
	HostPort     *int              `json:"hostPort"`
	Passwords    bool              `json:"passwords"`
	Providers    []providerRequest `json:"providers"`
}

type providerRequest struct {
	settings.Provider
	ClientSecret string `json:"clientSecret"`
}

func (req authRequest) merge(cur settings.Auth) settings.Auth {
	next := cur
	next.PublicURL = strings.TrimSpace(req.PublicURL)
	if next.PublicURL != "" && !strings.HasSuffix(next.PublicURL, "/") {
		next.PublicURL += "/"
	}
	next.HoneycombURL = strings.TrimSpace(req.HoneycombURL)
	if req.HostPort != nil {
		next.HostPort = *req.HostPort
	}
	next.Passwords = req.Passwords
	next.Providers = []settings.Provider{}
	for _, p := range req.Providers {
		np := p.Provider
		if np.ID == "" {
			np.ID = settings.NewULID()
		}
		np.Issuer = strings.TrimSpace(np.Issuer)
		np.ClientID = strings.TrimSpace(np.ClientID)
		np.ClientSecret = strings.TrimSpace(p.ClientSecret)
		if np.ClientSecret == "" {
			if old, ok := cur.Provider(np.ID); ok {
				np.ClientSecret = old.ClientSecret
			}
		}
		if np.AuthMethod == "" {
			np.AuthMethod = "client_secret_basic"
		}
		if np.Scope == "" {
			np.Scope = "openid profile email"
		}
		if np.UsernameClaim == "" {
			np.UsernameClaim = "preferred_username"
		}
		next.Providers = append(next.Providers, np)
	}
	return next
}

func (s *Server) getAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.Auth(r.Context()))
}

func (s *Server) enableAuth(w http.ResponseWriter, r *http.Request) {
	var req authRequest
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	form, _ := s.Stack.SignInForm()
	next := req.merge(form)
	s.startJob(w, "Move sign-in to MAS", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.EnableAuth(ctx, next, log)
	})
}

func (s *Server) putAuth(w http.ResponseWriter, r *http.Request) {
	var req authRequest
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cur := s.Settings.Get().Auth
	if !cur.Enabled {
		// Before MAS is on, the form is only saved.
		form, _ := s.Stack.SignInForm()
		next := req.merge(form)
		next.Enabled = false
		probe := s.Settings.Get()
		probe.Auth = next
		if err := probe.Validate(); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if _, err := s.Settings.Update(func(st *settings.Settings) error { st.Auth = next; return nil }); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"saved": true})
		return
	}
	next := req.merge(cur)
	s.startJob(w, "Save sign-in settings", func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplyAuth(ctx, next, "Sign-in settings changed", log)
	})
}

var discoveryClient = &http.Client{Timeout: 10 * time.Second}

// ProviderCheck is what testing a provider's issuer found.
type ProviderCheck struct {
	OK       bool     `json:"ok"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
	Issuer   string   `json:"issuer,omitempty"`
}

// testProvider fetches a provider's OpenID discovery document from the
// server, the way MAS will, and checks what usually goes wrong.
func (s *Server) testProvider(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Issuer     string `json:"issuer"`
		AuthMethod string `json:"authMethod"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, checkProvider(r.Context(), strings.TrimSpace(req.Issuer), req.AuthMethod))
}

func checkProvider(ctx context.Context, issuer, authMethod string) ProviderCheck {
	res := ProviderCheck{Errors: []string{}, Warnings: []string{}}
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		res.Errors = append(res.Errors, "The issuer should be an https address.")
		return res
	}
	disco := strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, disco, nil)
	resp, err := discoveryClient.Do(req)
	if err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("Couldn't reach %s from this server: %v", disco, err))
		return res
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		res.Errors = append(res.Errors, fmt.Sprintf("%s answered HTTP %d. Check the issuer address; in Authentik it's the provider's \"OpenID Configuration Issuer\".", disco, resp.StatusCode))
		return res
	}
	var doc struct {
		Issuer             string   `json:"issuer"`
		AuthEndpoint       string   `json:"authorization_endpoint"`
		TokenEndpoint      string   `json:"token_endpoint"`
		JWKS               string   `json:"jwks_uri"`
		Scopes             []string `json:"scopes_supported"`
		AuthMethods        []string `json:"token_endpoint_auth_methods_supported"`
		IDTokenAlgs        []string `json:"id_token_signing_alg_values_supported"`
		ResponseTypes      []string `json:"response_types_supported"`
		CodeChallenge      []string `json:"code_challenge_methods_supported"`
		SubjectTypes       []string `json:"subject_types_supported"`
		ClaimsSupported    []string `json:"claims_supported"`
		UserinfoEndpoint   string   `json:"userinfo_endpoint"`
		EndSessionEndpoint string   `json:"end_session_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		res.Errors = append(res.Errors, "The discovery document isn't valid JSON: "+err.Error())
		return res
	}
	res.Issuer = doc.Issuer
	// MAS checks discovery strictly: the issuer must match exactly.
	if doc.Issuer != issuer {
		res.Errors = append(res.Errors, fmt.Sprintf("The provider calls itself %q, which doesn't exactly match %q. Use its value (including any trailing slash).", doc.Issuer, issuer))
	}
	if doc.AuthEndpoint == "" || doc.TokenEndpoint == "" || doc.JWKS == "" {
		res.Errors = append(res.Errors, "The discovery document is missing the authorization, token or JWKS address.")
	}
	if len(doc.IDTokenAlgs) > 0 && !slices.ContainsFunc(doc.IDTokenAlgs, func(a string) bool {
		return strings.HasPrefix(a, "RS") || strings.HasPrefix(a, "ES") || strings.HasPrefix(a, "PS")
	}) {
		res.Errors = append(res.Errors, "The provider only signs ID tokens with a shared secret (HS256). Give it an RSA or EC signing key; in Authentik that's the provider's Signing Key.")
	}
	if authMethod != "" && len(doc.AuthMethods) > 0 && !slices.Contains(doc.AuthMethods, authMethod) {
		res.Warnings = append(res.Warnings, fmt.Sprintf("The provider doesn't list %s; it supports %s.", authMethod, strings.Join(doc.AuthMethods, ", ")))
	}
	if len(doc.Scopes) > 0 {
		for _, sc := range []string{"openid", "profile", "email"} {
			if !slices.Contains(doc.Scopes, sc) {
				res.Warnings = append(res.Warnings, fmt.Sprintf("The provider doesn't list the %q scope.", sc))
			}
		}
	}
	res.OK = len(res.Errors) == 0
	return res
}
