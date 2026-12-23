// Package registry asks a container registry which versions of an image it
// has. It only reads, and signs in as nobody.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Client talks to registries over HTTPS.
type Client struct {
	HTTP *http.Client
	// Agent is sent as the User-Agent.
	Agent string
	// Scheme is https, except in tests.
	Scheme string
}

func New(agent string) *Client {
	return &Client{HTTP: &http.Client{Timeout: 20 * time.Second}, Agent: agent, Scheme: "https"}
}

// unsorted is GitHub's registry, a variable for tests.
var unsorted = "ghcr.io"

// maxPages stops a registry that never runs out of tags.
const maxPages = 30

// Tags lists a repository's tags that sort after the given one. repo includes
// the registry's host, like dock.mau.dev/mautrix/signal. Bridges have a tag for
// every commit, so starting near the versions saves most of the list.
func (c *Client) Tags(ctx context.Context, repo, after string) ([]string, error) {
	host, name, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, fmt.Errorf("%q has no registry", repo)
	}
	q := url.Values{"n": {"1000"}}
	// GitHub's registry lists tags in the order they were pushed, and lists
	// none after one it doesn't have.
	if after != "" && host != unsorted {
		q.Set("last", after)
	}
	next := &url.URL{Scheme: c.Scheme, Host: host, Path: "/v2/" + name + "/tags/list", RawQuery: q.Encode()}
	var tags []string
	token := ""
	for range maxPages {
		resp, tok, err := c.do(ctx, http.MethodGet, next, name, token)
		if err != nil {
			return nil, err
		}
		token = tok
		var page struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("couldn't read %s's list of versions: %w", host, err)
		}
		tags = append(tags, page.Tags...)
		link := nextRe.FindStringSubmatch(resp.Header.Get("Link"))
		if link == nil {
			return slices.DeleteFunc(tags, func(t string) bool { return t <= after }), nil
		}
		ref, err := next.Parse(link[1])
		if err != nil || ref.Host != next.Host || ref.Scheme != next.Scheme {
			return nil, fmt.Errorf("%s sent a next page somewhere else", host)
		}
		next = ref
	}
	return nil, fmt.Errorf("%s has too many versions of %s to list", host, name)
}

var nextRe = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)

// Digest returns the digest a tag points to now, for every platform at once.
func (c *Client) Digest(ctx context.Context, repo, tag string) (string, error) {
	host, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("%q has no registry", repo)
	}
	u := &url.URL{Scheme: c.Scheme, Host: host, Path: "/v2/" + name + "/manifests/" + tag}
	resp, _, err := c.do(ctx, http.MethodHead, u, name, "")
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	d := resp.Header.Get("Docker-Content-Digest")
	if !digestRe.MatchString(d) {
		return "", fmt.Errorf("%s didn't say which build %s:%s is", host, name, tag)
	}
	return d, nil
}

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// do sends a request, getting a pass first if the registry asks for one. It
// returns the pass for the next request.
func (c *Client) do(ctx context.Context, method string, u *url.URL, name, token string) (*http.Response, string, error) {
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("User-Agent", c.Agent)
		if strings.Contains(u.Path, "/manifests/") {
			// Prefer the list of platforms over one platform's image.
			req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json;q=0.5, application/vnd.docker.distribution.manifest.v2+json;q=0.5")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode == http.StatusOK {
			return resp, token, nil
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || try > 0 {
			return nil, "", fmt.Errorf("%s answered %s for %s", u.Host, resp.Status, name)
		}
		if token, err = c.pass(ctx, resp.Header.Get("WWW-Authenticate"), name); err != nil {
			return nil, "", fmt.Errorf("%s: %w", u.Host, err)
		}
	}
}

var paramRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// pass gets an anonymous read-only token from where the registry points.
func (c *Client) pass(ctx context.Context, challenge, name string) (string, error) {
	p := map[string]string{}
	for _, m := range paramRe.FindAllStringSubmatch(challenge, -1) {
		p[m[1]] = m[2]
	}
	u, err := url.Parse(p["realm"])
	if !strings.HasPrefix(challenge, "Bearer ") || err != nil || u.Scheme != c.Scheme || u.Host == "" {
		return "", errors.New("the registry wants a sign-in Honeycomb doesn't know")
	}
	q := u.Query()
	q.Set("service", p["service"])
	q.Set("scope", "repository:"+name+":pull")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.Agent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", u.Host, resp.Status)
	}
	var out struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("couldn't read %s's answer: %w", u.Host, err)
	}
	if out.Token == "" {
		out.Token = out.AccessToken
	}
	if out.Token == "" {
		return "", fmt.Errorf("%s gave no pass", u.Host)
	}
	return out.Token, nil
}
