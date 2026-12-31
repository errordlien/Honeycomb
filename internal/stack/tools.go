package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/sandbox"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Tools for the models people chat with in their own apps: a sandbox for code
// (internal/sandbox) and web search through SearXNG.

// SearchService is the service name of SearXNG.
const SearchService = "searxng"

const (
	searchPort   = 8080
	searchConfig = "/etc/searxng/settings.yml"
	// searchUser is the image's own.
	searchUser = "977:977"
)

func (m *Manager) searchDir() string { return m.paths.local("search") }

// searchSettings is what SearXNG runs with, on top of its own defaults.
func searchSettings(s settings.Settings) []byte {
	out, _ := yamlx.Marshal(map[string]any{
		"use_default_settings": true,
		"general":              map[string]any{"instance_name": "Honeycomb", "enable_metrics": false},
		"search":               map[string]any{"formats": []any{"json"}, "autocomplete": "", "safe_search": 0},
		// Only Honeycomb can reach it, and does its own limiting.
		"server": map[string]any{"secret_key": s.Tools.SearchSecret, "limiter": false, "image_proxy": false},
	})
	return append([]byte("# Managed by Honeycomb.\n"), out...)
}

func (m *Manager) searchSpec(s settings.Settings, configHash string) docker.ContainerSpec {
	return docker.ContainerSpec{
		Name:    containerName(SearchService),
		Image:   s.Tools.SearchImage,
		Network: Network,
		Aliases: []string{containerName(SearchService)},
		User:    searchUser,
		Labels:  map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: SearchService},
		Env: []string{
			"HONEYCOMB_CONFIG_HASH=" + configHash,
			// It listens on IPv6 otherwise, and doesn't start where that's off.
			"GRANIAN_HOST=0.0.0.0",
		},
		Binds: []string{filepath.Join(m.paths.host("search"), "settings.yml") + ":" + searchConfig + ":ro"},
		Healthcheck: &docker.Healthcheck{
			Test:        []string{"CMD", "/usr/local/searxng/.venv/bin/python", "-c", fmt.Sprintf("import urllib.request; urllib.request.urlopen('http://127.0.0.1:%d/healthz', timeout=4)", searchPort)},
			Interval:    int64(30 * time.Second),
			Timeout:     int64(10 * time.Second),
			Retries:     3,
			StartPeriod: int64(30 * time.Second),
		},
		// It reads pages from all over the web, so it gets no more than it needs.
		Limits: &docker.Limits{
			ReadOnly: true,
			Tmpfs:    map[string]string{"/var/cache/searxng": "rw,nosuid,nodev,noexec,size=128m,mode=1777", "/tmp": "rw,nosuid,nodev,noexec,size=64m,mode=1777"},
			Memory:   1 << 30, Pids: 256, LogMB: 10,
		},
	}
}

func (m *Manager) startSearch(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	cfg := searchSettings(s)
	if err := os.MkdirAll(m.searchDir(), 0o755); err != nil {
		return err
	}
	path := filepath.Join(m.searchDir(), "settings.yml")
	if old, err := os.ReadFile(path); err != nil || string(old) != string(cfg) {
		if err := settings.WriteFileAtomic(path, cfg, 0o640); err != nil {
			return err
		}
	}
	// The secret in it only signs SearXNG's own links, but nobody else needs it.
	if os.Geteuid() == 0 {
		if err := os.Chown(path, 977, 977); err != nil {
			return err
		}
	}
	_, err := m.ensureContainer(ctx, m.searchSpec(s, hashBytes(cfg)), log)
	return err
}

// EnableSearch starts SearXNG, or stops it.
func (m *Manager) EnableSearch(ctx context.Context, enabled bool, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if !s.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	if enabled {
		if m.Self == "" {
			return errors.New("search needs Honeycomb to run in Docker, on the same network as its services")
		}
		err := m.startSearch(ctx, s, log)
		if err == nil {
			err = m.waitHealthy(ctx, containerName(SearchService), log)
		}
		if err != nil {
			err = m.withLogs(ctx, SearchService, err)
			m.removeContainer(ctx, SearchService, log)
			return err
		}
	} else {
		m.removeContainer(ctx, SearchService, log)
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.Search = enabled; return nil })
	if err == nil {
		log("Web search is %s", onOff(enabled))
	}
	return err
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// updateSearch moves SearXNG to another image, and back if it doesn't start.
func (m *Manager) updateSearch(ctx context.Context, image string, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	next := prev
	next.Tools.SearchImage = image
	if prev.Tools.Search {
		err := m.startSearch(ctx, next, log)
		if err == nil {
			err = m.waitHealthy(ctx, containerName(SearchService), log)
		}
		if err != nil {
			err = m.withLogs(ctx, SearchService, err)
			log("Going back to the old version")
			if back := m.startSearch(ctx, prev, log); back != nil {
				return fmt.Errorf("%w; going back also failed: %v", err, back)
			}
			return fmt.Errorf("rolled back: %w", err)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.SearchImage = image; return nil })
	return err
}

// EnableSandbox lets people's apps run code here, or stops that.
func (m *Manager) EnableSandbox(ctx context.Context, enabled bool, log func(string, ...any)) error {
	if !m.settings.Get().SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	if enabled {
		if err := m.ensureSandbox(ctx, log); err != nil {
			return err
		}
		log("Trying it out")
		if t := m.TestSandbox(ctx); !t.OK {
			return errors.New(t.Detail)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.Sandbox = enabled; return nil })
	if err == nil {
		log("The code sandbox is %s", onOff(enabled))
	}
	return err
}

// ensureSandbox gets the image this Honeycomb uses, and drops the one before it.
func (m *Manager) ensureSandbox(ctx context.Context, log func(string, ...any)) error {
	image, old := sandbox.Image(), m.settings.Get().Tools.SandboxImage
	if err := m.ensureImage(ctx, image, log); err != nil {
		return err
	}
	if old == image {
		return nil
	}
	if old != "" {
		if err := m.docker.RemoveImage(ctx, old); err != nil {
			log("Couldn't remove the old sandbox image: %v", err)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.SandboxImage = image; return nil })
	return err
}

func (m *Manager) reconcileTools(ctx context.Context, s settings.Settings, log func(string, ...any)) {
	m.Sandbox.Clean(ctx)
	if s.Tools.Sandbox {
		// A new Honeycomb can have a new image. Nothing else needs to wait for it.
		go func() {
			if err := m.ensureSandbox(ctx, log); err != nil {
				log("Code sandbox: %v", err)
			}
		}()
	}
	if s.Tools.Search {
		if err := m.startSearch(ctx, s, log); err != nil {
			log("Web search: %v", err)
		}
	}
}

// ToolTest is what trying a tool showed.
type ToolTest struct {
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// TestSandbox runs a little code, which also tries what it shouldn't be able to do.
func (m *Manager) TestSandbox(ctx context.Context) ToolTest {
	const code = `import os, socket
out = []
try:
    socket.create_connection(("1.1.1.1", 443), 3)
    out.append("network")
except OSError:
    pass
try:
    open("/opt/x", "w")
    out.append("disk")
except OSError:
    pass
if os.getuid() == 0:
    out.append("root")
import pandas
print("reached", out)`
	res, err := m.Sandbox.Run(ctx, "", sandbox.Job{Language: "python", Code: code}, nil)
	if err != nil {
		return ToolTest{Detail: "It didn't work: " + err.Error()}
	}
	if strings.TrimSpace(res.Output) != "reached []" {
		return ToolTest{Detail: "It ran, but isn't closed off the way it should be: " + res.Output}
	}
	detail := "Code runs, and couldn't reach the network or change anything outside its own folder. It's isolated by "
	if m.Sandbox.Strong() {
		return ToolTest{OK: true, Detail: detail + "gVisor."}
	}
	return ToolTest{OK: true, Detail: detail + "Docker."}
}

// TestSearch looks something up.
func (m *Manager) TestSearch(ctx context.Context) ToolTest {
	res, err := m.Search(ctx, SearchQuery{Text: "Brisbane"})
	if err != nil {
		return ToolTest{Detail: err.Error()}
	}
	if len(res.Results) == 0 {
		return ToolTest{Detail: "Search runs, but found nothing. Search engines sometimes refuse a server for a while. Not answering: " + strings.Join(res.Silent, ", ")}
	}
	return ToolTest{OK: true, Detail: fmt.Sprintf("Found %d results.", len(res.Results))}
}

// ErrNoSearch is for when search is off.
var ErrNoSearch = errors.New("web search isn't turned on here")

// SearchQuery is what to look for.
type SearchQuery struct {
	Text string
	Page int
	// Since is day, month or year for recent results only.
	Since string
	// News looks through news instead of everything.
	News bool
}

// SearchResults is what was found.
type SearchResults struct {
	Results []SearchResult `json:"results"`
	// Answers are ones a search engine worked out itself.
	Answers []string `json:"answers"`
	// Silent are the engines that didn't answer this time.
	Silent []string `json:"silent"`
}

// SearchResult is one page.
type SearchResult struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
	Date  string `json:"date,omitempty"`
}

var searchClient = &http.Client{
	Timeout: 30 * time.Second,
	// SearXNG has no reason to send Honeycomb anywhere else.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Search asks SearXNG.
func (m *Manager) Search(ctx context.Context, q SearchQuery) (*SearchResults, error) {
	if !m.settings.Get().Tools.Search {
		return nil, ErrNoSearch
	}
	v := url.Values{"q": {q.Text}, "format": {"json"}, "pageno": {strconv.Itoa(min(max(q.Page, 1), 10))}}
	switch q.Since {
	case "day", "month", "year":
		v.Set("time_range", q.Since)
	}
	if q.News {
		v.Set("categories", "news")
	}
	return askSearch(ctx, fmt.Sprintf("http://%s:%d/search?%s", containerName(SearchService), searchPort, v.Encode()))
}

func askSearch(ctx context.Context, address string) (*SearchResults, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := searchClient.Do(req)
	if err != nil {
		return nil, errors.New("the search service didn't answer. See its log on the Dashboard")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the search service answered %s", resp.Status)
	}
	var raw struct {
		Results []struct {
			Title, URL, Content string
			PublishedDate       string `json:"publishedDate"`
		}
		Answers      []json.RawMessage
		Unresponsive [][]string `json:"unresponsive_engines"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("couldn't read the search service's answer: %w", err)
	}
	out := &SearchResults{Results: []SearchResult{}, Answers: []string{}, Silent: []string{}}
	for _, r := range raw.Results {
		if u, err := url.Parse(r.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			continue
		}
		if len(out.Results) == maxResults {
			break
		}
		date, _, _ := strings.Cut(r.PublishedDate, "T")
		out.Results = append(out.Results, SearchResult{Title: cut(r.Title, 300), URL: cut(r.URL, 2000), Text: cut(r.Content, 1000), Date: cut(date, 20)})
	}
	for _, a := range raw.Answers {
		// Text in older versions.
		var text string
		if json.Unmarshal(a, &text) != nil {
			var o struct{ Answer string }
			json.Unmarshal(a, &o)
			text = o.Answer
		}
		if text != "" && len(out.Answers) < 3 {
			out.Answers = append(out.Answers, cut(text, 1000))
		}
	}
	for _, e := range raw.Unresponsive {
		if len(e) > 0 {
			out.Silent = append(out.Silent, cut(strings.Join(e, ": "), 100))
		}
	}
	return out, nil
}

const maxResults = 20

// cut shortens s to about n bytes, at a whole character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
