// Package checks tests the instance the way the outside world sees it:
// DNS, TLS, .well-known delegation, the client API and federation.
package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

type Result struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Run performs every check. They run from Honeycomb's container, so on some
// home networks (no NAT loopback) a check can fail even though the outside
// world reaches the server fine; the UI says so.
func Run(ctx context.Context, s settings.Settings) []Result {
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
		} else {
			r.OK = true
			r.Detail = fmt.Sprintf("Other servers reach %s %s at %s.", ver.Server.Name, ver.Server.Version, target)
		}
		out = append(out, r)
	}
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
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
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
