// Package checks tests the instance the way the outside world sees it:
// DNS, TLS, .well-known delegation, the client API and federation.
package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/proxy"
	"github.com/errordlien/honeycomb/internal/settings"
)

type Result struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Warn   bool   `json:"warn,omitempty"` // not OK, but nothing is broken
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Run performs every check. They run from Honeycomb's container, so on some
// home networks (no NAT loopback) a check can fail even though the outside
// world reaches the server fine; the UI says so. synapseURL is where
// Honeycomb itself reaches Synapse, to tell a broken Synapse from a broken
// proxy.
func Run(ctx context.Context, s settings.Settings, synapseURL string) []Result {
	client := &http.Client{Timeout: 10 * time.Second}
	host := strings.Split(s.ServerName, ":")[0]
	pub := s.PublicHost()
	base := strings.TrimSuffix(s.PublicBaseURL, "/")
	var out []Result

	out = append(out, dnsCheck(ctx, host))
	if pub != host {
		out = append(out, dnsCheck(ctx, pub))
	}

	r := Result{Name: "Client API at " + base}
	var versions struct {
		Versions []string `json:"versions"`
	}
	if err := getJSON(ctx, client, base+"/_matrix/client/versions", &versions); err != nil {
		r.Detail = err.Error()
		r.Fix = "Check that your reverse proxy sends /_matrix to " + pub + "'s Synapse and that its TLS certificate is valid."
		if badGateway(err) {
			r.Fix = gatewayFix(ctx, client, s, synapseURL)
		}
	} else {
		r.OK = true
		r.Detail = fmt.Sprintf("Synapse answered with %d spec versions (latest %s).", len(versions.Versions), last(versions.Versions))
	}
	out = append(out, r)

	r = Result{Name: "Client discovery (https://" + host + "/.well-known/matrix/client)"}
	var wkc struct {
		Homeserver struct {
			BaseURL string `json:"base_url"`
		} `json:"m.homeserver"`
	}
	if err := getJSON(ctx, client, "https://"+host+"/.well-known/matrix/client", &wkc); err != nil {
		r.Detail = err.Error()
		r.Fix = "Nectar and other apps use this to find your server from just " + host + ". Add the .well-known block from the Proxy page."
	} else if strings.TrimSuffix(wkc.Homeserver.BaseURL, "/") != base {
		r.Detail = fmt.Sprintf("It points to %q instead of %q.", wkc.Homeserver.BaseURL, base)
		r.Fix = "Update the .well-known block from the Proxy page."
	} else {
		r.OK = true
		r.Detail = "Points to " + base + "."
	}
	out = append(out, r)

	if s.Auth.Enabled {
		out = append(out, masChecks(ctx, client, s, base)...)
	}
	if s.Push.Enabled {
		out = append(out, pushCheck(ctx, client, base))
	}
	if s.Calls.Enabled && s.Calls.Host() != "" {
		out = append(out, callsChecks(ctx, client, s, host)...)
	}

	if s.AI.Enabled {
		out = append(out, aiCheck(ctx, client, s))
	}

	if s.Swarm.Enabled {
		out = append(out, swarmCheck(ctx, client, base))
	}

	if s.Synapse.Federation {
		r = Result{Name: "Federation"}
		var wks struct {
			Server string `json:"m.server"`
		}
		target := host + ":8448"
		if err := getJSON(ctx, client, "https://"+host+"/.well-known/matrix/server", &wks); err == nil && wks.Server != "" {
			target = wks.Server
		}
		var ver struct {
			Server struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"server"`
		}
		if err := getJSON(ctx, client, "https://"+target+"/_matrix/federation/v1/version", &ver); err != nil {
			r.Detail = fmt.Sprintf("Couldn't reach %s: %v", target, err)
			r.Fix = "Other servers find yours through /.well-known/matrix/server. Add the block from the Proxy page."
			if badGateway(err) {
				r.Fix = gatewayFix(ctx, client, s, synapseURL)
			}
		} else {
			r.OK = true
			r.Detail = fmt.Sprintf("Other servers reach %s %s at %s.", ver.Server.Name, ver.Server.Version, target)
		}
		out = append(out, r)
	}
	out = append(out, pqCheck(ctx, httpsAddrs(s), s.Proxy.Kind, nil))
	return out
}

func dnsCheck(ctx context.Context, host string) Result {
	r := Result{Name: "DNS for " + host}
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		r.Detail = err.Error()
		r.Fix = "Create an A or AAAA (or CNAME) record for " + host + " pointing at your public IP."
		return r
	}
	r.OK = true
	r.Detail = strings.Join(addrs, ", ")
	return r
}

type statusError struct {
	code int
	url  string
}

func (e *statusError) Error() string { return fmt.Sprintf("HTTP %d from %s", e.code, e.url) }

// badGateway reports whether the proxy answered but couldn't reach what's
// behind it.
func badGateway(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code >= 502 && se.code <= 504
}

// gatewayFix says which side of a bad gateway is broken, by asking Synapse
// directly.
func gatewayFix(ctx context.Context, c *http.Client, s settings.Settings, synapseURL string) string {
	var v struct{}
	if err := getJSON(ctx, c, synapseURL+"/_matrix/client/versions", &v); err != nil {
		return "Your proxy answers, but Synapse doesn't answer Honeycomb either. See whether Synapse is running on the Dashboard, and look at its log there."
	}
	fix := "Synapse is running, but your proxy can't reach it. Its /_matrix lines should send to " + proxy.Upstream(s) + "."
	if proxy.ByName(s) {
		fix += " That only works when the proxy's container is on Honeycomb's Docker network; the Proxy page shows how."
	}
	return fix
}

func getJSON(ctx context.Context, c *http.Client, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return &statusError{resp.StatusCode, url}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s didn't return JSON", url)
	}
	return nil
}

func last(v []string) string {
	if len(v) == 0 {
		return "none"
	}
	return v[len(v)-1]
}

func masChecks(ctx context.Context, client *http.Client, s settings.Settings, base string) []Result {
	issuer := s.Auth.PublicURL
	r := Result{Name: "Sign-in at " + issuer}
	var disco struct {
		Issuer string `json:"issuer"`
	}
	if err := getJSON(ctx, client, strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", &disco); err != nil {
		r.Detail = err.Error()
		r.Fix = "Point " + issuer + " at this server and add the sign-in block from the Proxy page."
	} else if disco.Issuer != issuer {
		r.Detail = fmt.Sprintf("MAS calls itself %q.", disco.Issuer)
		r.Fix = "The sign-in address on the Sign-in page must match the address people use."
	} else {
		r.OK = true
		r.Detail = "MAS answers."
	}
	out := []Result{r}

	r = Result{Name: "Password logins reach MAS"}
	var flows struct {
		Flows []map[string]any `json:"flows"`
	}
	if err := getJSON(ctx, client, base+"/_matrix/client/v3/login", &flows); err != nil {
		r.Detail = err.Error()
	} else {
		for _, f := range flows.Flows {
			if _, ok := f["org.matrix.msc3824.delegated_oidc_compatibility"]; ok {
				r.OK = true
			}
		}
		if r.OK {
			r.Detail = "/_matrix/client/v3/login is served by MAS."
		} else {
			r.Detail = "/_matrix/client/v3/login is still answered by Synapse."
		}
	}
	if !r.OK {
		r.Fix = "Add the login, logout and refresh routes from the Proxy page to your Matrix host, ahead of the general /_matrix route. Older apps sign in through them."
	}
	return append(out, r)
}

// pushCheck sends Sygnal an empty notification through the proxy. Sygnal
// answers that with a 400 "No devices in notification", without calling
// Google, so it proves the route without sending anything.
func pushCheck(ctx context.Context, client *http.Client, base string) Result {
	url := base + "/_matrix/push/v1/notify"
	r := Result{Name: "Push gateway at " + url}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"notification":{"devices":[]}}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		r.Detail = err.Error()
		r.Fix = "Add the /_matrix/push/ route from the Proxy page."
		return r
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusBadRequest && strings.Contains(string(body), "No devices") {
		r.OK = true
		r.Detail = "Sygnal answers through your proxy."
		return r
	}
	r.Detail = fmt.Sprintf("HTTP %d from %s (server %q), not Sygnal.", resp.StatusCode, url, resp.Header.Get("Server"))
	r.Fix = "Your proxy sends /_matrix/push/ somewhere else, usually Synapse. Add the push route from the Proxy page ahead of the general /_matrix route."
	return r
}

// swarmCheck opens Swarm's page through the proxy.
func swarmCheck(ctx context.Context, client *http.Client, base string) Result {
	url := base + "/_honeycomb/swarm/"
	r := Result{Name: "Swarm's page at " + url}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := client.Do(req)
	if err != nil {
		r.Detail = err.Error()
		return r
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusOK && strings.Contains(string(body), "<title>Swarm</title>"):
		r.OK = true
		r.Detail = "Answers through your proxy."
	case resp.StatusCode == http.StatusBadGateway:
		r.Detail = "HTTP 502. Something on the way there isn't answering."
		r.Fix = "Check Swarm on the Dashboard and its log."
	default:
		r.Detail = fmt.Sprintf("HTTP %d, and not Swarm's page.", resp.StatusCode)
		r.Fix = "Your proxy has to send /_honeycomb/ to Honeycomb and keep the Host header. Copy that line from the Proxy page."
	}
	return r
}

// callsChecks fetches LiveKit and the token service through the proxy, and
// checks .well-known lists the token service for older apps. The media
// ports can't be tested from inside the network.
func callsChecks(ctx context.Context, client *http.Client, s settings.Settings, host string) []Result {
	rtc := "https://" + s.Calls.Host()
	var out []Result
	get := func(url string) (int, string, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, strings.TrimSpace(string(b)), nil
	}
	r := Result{Name: "Calls: LiveKit at " + rtc + "/"}
	if code, body, err := get(rtc + "/"); err != nil {
		r.Detail = err.Error()
		r.Fix = "Add the calls block from the Proxy page, and a DNS record for " + s.Calls.Host() + ". If the outside world reaches it but this server can't (no NAT loopback), set your proxy's LAN address on the Calls page."
	} else if code != 200 || body != "OK" {
		r.Detail = fmt.Sprintf("HTTP %d %q, not LiveKit.", code, body)
		r.Fix = "Send " + s.Calls.Host() + " to LiveKit (see the Proxy page)."
	} else {
		r.OK = true
		r.Detail = "LiveKit answers through your proxy."
	}
	out = append(out, r)

	r = Result{Name: "Calls: token service at " + s.Calls.AuthServiceURL()}
	if code, _, err := get(s.Calls.AuthServiceURL() + "/healthz"); err != nil {
		r.Detail = err.Error()
		r.Fix = "Add the /livekit/jwt/ route from the Proxy page."
	} else if code != 200 {
		r.Detail = fmt.Sprintf("HTTP %d from /livekit/jwt/healthz.", code)
		r.Fix = "Your proxy must send /livekit/jwt/ to lk-jwt-service with the prefix removed (see the Proxy page)."
	} else {
		r.OK = true
		r.Detail = "lk-jwt-service answers through your proxy."
	}
	out = append(out, r)

	r = Result{Name: "Calls: discovery in .well-known/matrix/client"}
	var wkc map[string]any
	if err := getJSON(ctx, client, "https://"+host+"/.well-known/matrix/client", &wkc); err != nil {
		r.Detail = err.Error()
	} else if foci, _ := json.Marshal(wkc["org.matrix.msc4143.rtc_foci"]); !strings.Contains(string(foci), s.Calls.AuthServiceURL()) {
		r.Detail = "org.matrix.msc4143.rtc_foci is missing or points elsewhere."
		r.Fix = "Update the .well-known block from the Proxy page; older call clients find the token service there."
	} else {
		r.OK = true
		r.Detail = "Lists " + s.Calls.AuthServiceURL() + "."
	}
	out = append(out, r)
	return out
}

// aiCheck fetches the public description of the AI endpoint through the proxy.
func aiCheck(ctx context.Context, client *http.Client, s settings.Settings) Result {
	r := Result{Name: "AI access at " + s.AI.MCPURL()}
	var meta struct {
		Resource string `json:"resource"`
	}
	if err := getJSON(ctx, client, s.AI.MetadataURL(), &meta); err != nil {
		r.Detail = err.Error()
		r.Fix = "Add the AI block from the Proxy page, and a DNS record for " + s.AI.Host() + "."
		if s.AIShared() {
			r.Fix = "Update your proxy with the config from the Proxy page. The AI access lines go in the " + s.AI.Host() + " part."
		}
	} else if meta.Resource != s.AI.MCPURL() {
		r.Detail = fmt.Sprintf("It calls itself %q.", meta.Resource)
		r.Fix = "Check that " + s.AI.Host() + " goes to this Honeycomb."
	} else {
		r.OK = true
		r.Detail = "Honeycomb answers through your proxy."
	}
	return r
}
