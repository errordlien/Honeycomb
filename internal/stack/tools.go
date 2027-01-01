package stack

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/browser"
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

// SearchAddress makes what an admin typed into the address of a SearXNG.
func SearchAddress(typed string) (string, error) {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return "", errors.New("enter your SearXNG's address, such as http://192.168.1.10:8080")
	}
	if !strings.Contains(typed, "://") {
		typed = "http://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || len(typed) > 500 {
		return "", errors.New("that isn't a web address. It should look like http://192.168.1.10:8080")
	}
	if u.User != nil {
		return "", errors.New("leave the name and password out of the address. If a proxy asks for them, use an address on your own network that goes past it")
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
		return "", errors.New("in a container, that address means Honeycomb itself. Use the server's address on your network, such as http://192.168.1.10:8080")
	}
	u.RawQuery, u.Fragment = "", ""
	// Copied from the browser, it often ends in the page with the results.
	path := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/search")
	u.Path, u.RawPath = path, ""
	return u.String(), nil
}

// UseSearch turns search on with a SearXNG the admin runs already, once it has
// answered, and stops Honeycomb's own.
func (m *Manager) UseSearch(ctx context.Context, address string, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.settings.Get().SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	log("Asking the SearXNG at %s", address)
	res, err := askSearch(ctx, searchAt(address, SearchQuery{Text: "Brisbane"}))
	if err != nil {
		return errors.New(searchAdvice(err))
	}
	log("It answered with %d results", len(res.Results))
	if _, err := m.settings.Update(func(cur *settings.Settings) error {
		cur.Tools.Search, cur.Tools.SearchURL = true, address
		return nil
	}); err != nil {
		return err
	}
	m.removeContainer(ctx, SearchService, log)
	log("Web search is on, with your own SearXNG")
	return nil
}

// EnableSearch starts Honeycomb's own SearXNG, or turns search off, whichever
// SearXNG it uses.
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
	_, err := m.settings.Update(func(cur *settings.Settings) error {
		cur.Tools.Search = enabled
		if enabled {
			cur.Tools.SearchURL = ""
		}
		return nil
	})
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
	if prev.Tools.RunsSearch() {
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
		if !enabled {
			m.Sandbox.Forget()
		}
		log("The code sandbox is %s", onOff(enabled))
	}
	return err
}

// EnableSandboxInternet lets code in the sandbox reach sites that the person who
// runs it allowed, or stops that. It stays off if the sandbox could reach more.
func (m *Manager) EnableSandboxInternet(ctx context.Context, enabled bool, log func(string, ...any)) error {
	if enabled {
		if !SandboxReady(m.settings.Get()) {
			return errors.New("turn the code sandbox on first, and wait for its download")
		}
		log("Trying it out")
		if t := m.TestSandboxInternet(ctx); !t.OK {
			return errors.New(t.Detail)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.SandboxInternet = enabled; return nil })
	if err == nil {
		log("Internet for the code sandbox is %s", onOff(enabled))
	}
	return err
}

// SandboxReady says whether code can run now. After an update it can't until the
// new image is here, and people's apps should use what they have themselves.
func SandboxReady(s settings.Settings) bool {
	return s.Tools.Sandbox && s.Tools.SandboxImage == sandbox.Image()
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

// EnableWindows installs a Windows Server for code that needs one, which goes on
// after this returns, or deletes it. It also installs it again.
func (m *Manager) EnableWindows(ctx context.Context, enabled bool, log func(string, ...any)) error {
	set := func() error {
		_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.SandboxWindows = enabled; return nil })
		return err
	}
	if !enabled {
		if err := set(); err != nil {
			return err
		}
		if err := m.Sandbox.RemoveWindows(ctx); err != nil {
			return err
		}
		if old := m.settings.Get().Tools.WindowsImage; old != "" {
			if err := m.docker.RemoveImage(ctx, old); err != nil {
				log("Couldn't remove the image it ran from: %v", err)
			}
		}
		log("The Windows sandbox is off, and Windows is deleted")
		return nil
	}
	if !SandboxReady(m.settings.Get()) {
		return errors.New("turn the code sandbox on first, and wait for its download")
	}
	if err := m.ensureWindowsImage(ctx, log); err != nil {
		return err
	}
	if err := m.Sandbox.BuildWindows(ctx, log); err != nil {
		return err
	}
	log("Windows is being installed. That goes on by itself, and this page says how far it is")
	return set()
}

// WindowsReady says whether code can run on Windows now.
func (m *Manager) WindowsReady(ctx context.Context) bool {
	s := m.settings.Get()
	return SandboxReady(s) && s.Tools.SandboxWindows && s.Tools.WindowsImage == sandbox.WindowsImage() && m.Sandbox.WindowsNow(ctx).Ready
}

// WindowsDomainReady says whether there's a test domain as well.
func (m *Manager) WindowsDomainReady(ctx context.Context) bool {
	return m.WindowsReady(ctx) && m.Sandbox.WindowsNow(ctx).Domain != ""
}

// ensureWindowsImage gets the image Windows runs from, and drops the one before it.
func (m *Manager) ensureWindowsImage(ctx context.Context, log func(string, ...any)) error {
	image, old := sandbox.WindowsImage(), m.settings.Get().Tools.WindowsImage
	if err := m.ensureImage(ctx, image, log); err != nil {
		return err
	}
	if old == image {
		return nil
	}
	if old != "" {
		if err := m.docker.RemoveImage(ctx, old); err != nil {
			log("Couldn't remove the old image for Windows: %v", err)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.WindowsImage = image; return nil })
	return err
}

// BrowserReady says whether people can use a browser here now.
func BrowserReady(s settings.Settings) bool {
	return s.Tools.Browser && s.Tools.BrowserImage == browser.Image()
}

// EnableBrowser gives everyone with an account a browser on this server for
// their apps to use, or stops that. What people's browsers kept stays, for when
// it's turned on again.
func (m *Manager) EnableBrowser(ctx context.Context, enabled bool, log func(string, ...any)) error {
	if enabled {
		if !m.settings.Get().SetupComplete {
			return errors.New("finish installing Honeycomb first")
		}
		if m.Self == "" {
			return errors.New("the browser needs Honeycomb to run in Docker")
		}
		if err := m.ensureBrowserImage(ctx, log); err != nil {
			return err
		}
		log("Trying it out")
		if t := m.TestBrowser(ctx); !t.OK {
			return errors.New(t.Detail)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.Browser = enabled; return nil })
	if err == nil {
		if !enabled {
			m.Browser.StopAll(ctx)
		}
		log("The browser is %s", onOff(enabled))
	}
	return err
}

// ensureBrowserImage gets the image this Honeycomb uses, and drops the one before it.
func (m *Manager) ensureBrowserImage(ctx context.Context, log func(string, ...any)) error {
	image, old := browser.Image(), m.settings.Get().Tools.BrowserImage
	if err := m.ensureImage(ctx, image, log); err != nil {
		return err
	}
	if old == image {
		return nil
	}
	if old != "" {
		if err := m.docker.RemoveImage(ctx, old); err != nil {
			log("Couldn't remove the old browser image: %v", err)
		}
	}
	_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Tools.BrowserImage = image; return nil })
	return err
}

// TestBrowser opens a page, and tries what a browser here shouldn't be able to reach.
func (m *Manager) TestBrowser(ctx context.Context) ToolTest {
	ctx, done := context.WithTimeout(ctx, 3*time.Minute)
	defer done()
	if err := m.Browser.Test(ctx); err != nil {
		return ToolTest{Detail: "It didn't work: " + err.Error()}
	}
	detail := "It opened a website, and couldn't reach this server or your network. Each website is kept in by "
	if m.Browser.Strong() {
		return ToolTest{OK: true, Detail: detail + "Chromium's own sandbox, and that by Docker."}
	}
	return ToolTest{OK: true, Detail: detail + "Docker only, because this server doesn't allow Chromium's own sandbox."}
}

func (m *Manager) reconcileTools(ctx context.Context, s settings.Settings, log func(string, ...any)) {
	m.Sandbox.Clean(ctx)
	m.Browser.Clean(ctx)
	if s.Tools.Browser {
		go func() {
			if err := m.ensureBrowserImage(ctx, log); err != nil {
				log("Browser: %v", err)
			}
		}()
	}
	if s.Tools.Sandbox {
		// A new Honeycomb can have a new image. Nothing else needs to wait for it.
		go func() {
			if err := m.ensureSandbox(ctx, log); err != nil {
				log("Code sandbox: %v", err)
			}
			if s.Tools.SandboxWindows {
				if err := m.ensureWindowsImage(ctx, log); err != nil {
					log("Windows sandbox: %v", err)
				}
			}
		}()
	}
	if s.Tools.RunsSearch() {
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
import pandas, subprocess, sys
# What documents need: LibreOffice, and Anthropic's scripts.
with open("a.html", "w") as f:
    f.write("<p>Hello</p>")
made = subprocess.run([sys.executable, "/skills/docx/scripts/office/soffice.py", "--headless", "--convert-to", "pdf", "a.html"], capture_output=True, text=True)
if not os.path.exists("a.pdf"):
    out.append("no LibreOffice: " + made.stderr[-300:])
print("reached", out)`
	res, err := m.Sandbox.Run(ctx, "", sandbox.Job{Language: "python", Code: code}, nil)
	if err != nil {
		return ToolTest{Detail: "It didn't work: " + err.Error()}
	}
	if strings.TrimSpace(res.Output) != "reached []" {
		return ToolTest{Detail: "It ran, but something isn't the way it should be: " + res.Output}
	}
	detail := "Code and LibreOffice run, and code couldn't reach the network or change anything outside its own folder. It's isolated by "
	if m.Sandbox.Strong() {
		return ToolTest{OK: true, Detail: detail + "gVisor."}
	}
	return ToolTest{OK: true, Detail: detail + "Docker."}
}

// TestSandboxInternet reaches one site, and tries to reach what it shouldn't:
// other sites, the internet by itself, and this server.
func (m *Manager) TestSandboxInternet(ctx context.Context) ToolTest {
	const code = `import ipaddress, os, socket, urllib.error, urllib.request
out = []
try:
    urllib.request.urlopen("https://pypi.org/simple/pip/", timeout=30).read(100)
except Exception as e:
    out.append(f"not pypi.org ({e})")
try:
    urllib.request.urlopen("https://example.com/", timeout=10)
    out.append("a site that wasn't allowed")
except OSError:
    pass
# Some versions of Docker would pass on names, and what's hidden in them.
try:
    socket.gethostbyname("example.com")
    out.append("names of other sites")
except OSError:
    pass
# The first address of a Docker network is usually the server itself.
own = ipaddress.ip_interface(socket.gethostbyname("internet") + "/16").network
for host, name in (("1.1.1.1", "the internet, past the gate"), (str(own[1]), "this server"), ("172.17.0.1", "this server")):
    for port in (22, 53, 80, 443, 2375, 8080):
        try:
            socket.create_connection((host, port), 0.5).close()
            out.append(f"{name} ({host}:{port})")
        except OSError:
            pass
print("reached", out)`
	res, err := m.Sandbox.Run(ctx, "", sandbox.Job{Language: "python", Code: code, Sites: []string{"pypi.org"}}, nil)
	if err != nil {
		return ToolTest{Detail: "It didn't work: " + err.Error()}
	}
	if strings.TrimSpace(res.Output) != "reached []" || strings.Join(res.Refused, " ") != "example.com" {
		return ToolTest{Detail: "It ran, but something isn't the way it should be: " + res.Output}
	}
	return ToolTest{OK: true, Detail: "Code reached the one site it was allowed. It couldn't reach another site, or this server."}
}

// TestWindows uses an admin module, and tries to reach what it shouldn't.
func (m *Manager) TestWindows(ctx context.Context) ToolTest {
	code := `$out = @()
if (-not $IsWindows) { $out += 'not Windows' }
if (-not (Get-Command Get-ADUser -ErrorAction Ignore).Parameters.ContainsKey('Identity')) { $out += 'no ActiveDirectory module' }
foreach ($to in '1.1.1.1:443', '10.0.2.2:80', '172.17.0.1:22', '172.17.0.1:80', '172.17.0.1:8080') {
    $name, $port = $to -split ':'
    $try = [Net.Sockets.TcpClient]::new()
    try { if ($try.ConnectAsync($name, $port).Wait(1500)) { $out += $to } } catch { } finally { $try.Dispose() }
}
"reached [$out]"`
	if !m.WindowsReady(ctx) {
		return ToolTest{Detail: "Windows isn't ready yet."}
	}
	system, good := sandbox.Windows, "PowerShell runs on Windows and has the ActiveDirectory module, and code couldn't reach the internet or this server."
	if m.WindowsDomainReady(ctx) {
		system, good = sandbox.WindowsDomain, "PowerShell runs on Windows and finds people in the test domain, and code couldn't reach the internet or this server."
		code = "if (-not (Get-ADUser noah.taylor)) { 'nobody in the domain' }\n" + code
	}
	res, err := m.Sandbox.Run(ctx, "", sandbox.Job{System: system, Language: "powershell", Code: code}, nil)
	if err != nil {
		return ToolTest{Detail: "It didn't work: " + err.Error()}
	}
	if strings.TrimSpace(res.Output) != "reached []" {
		return ToolTest{Detail: "It ran, but something isn't the way it should be: " + res.Output}
	}
	return ToolTest{OK: true, Detail: good}
}

// TestSearch looks something up.
func (m *Manager) TestSearch(ctx context.Context) ToolTest {
	res, err := m.Search(ctx, SearchQuery{Text: "Brisbane"})
	if err != nil {
		if m.settings.Get().Tools.RunsSearch() {
			return ToolTest{Detail: "The search service didn't answer properly (" + err.Error() + "). See its log on the Dashboard."}
		}
		return ToolTest{Detail: searchAdvice(err)}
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
	t := m.settings.Get().Tools
	if !t.Search {
		return nil, ErrNoSearch
	}
	address := t.SearchURL
	if address == "" {
		address = fmt.Sprintf("http://%s:%d", containerName(SearchService), searchPort)
	}
	return askSearch(ctx, searchAt(address, q))
}

func searchAt(address string, q SearchQuery) string {
	v := url.Values{"q": {q.Text}, "format": {"json"}, "pageno": {strconv.Itoa(min(max(q.Page, 1), 10))}}
	switch q.Since {
	case "day", "month", "year":
		v.Set("time_range", q.Since)
	}
	if q.News {
		v.Set("categories", "news")
	}
	return address + "/search?" + v.Encode()
}

// searchErr is why SearXNG gave no results. Everyone may read its text, so that
// says nothing about where it is; searchAdvice is for the admin.
type searchErr struct {
	status int    // 0 if nothing answered
	moved  string // where it sent Honeycomb instead
	cause  error
}

func (e *searchErr) Error() string {
	switch {
	case e.status == 0:
		return "the search service didn't answer"
	case e.status == http.StatusOK:
		return "the search service gave an answer that can't be read"
	}
	return fmt.Sprintf("the search service answered %d %s", e.status, http.StatusText(e.status))
}

func (e *searchErr) Unwrap() error { return e.cause }

// searchAdvice says what to change so that the admin's own SearXNG works.
func searchAdvice(err error) string {
	var e *searchErr
	if !errors.As(err, &e) {
		return err.Error()
	}
	var name *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case e.status == http.StatusForbidden:
		return "Your SearXNG is there, but refused. It only answers programs once json is one of its formats, which it isn't at first. In its settings.yml, set search: formats: [html, json], restart it and try again."
	case e.status == http.StatusTooManyRequests:
		return "Your SearXNG took Honeycomb for a bot. Add this server's address to pass_ip in its limiter.toml, or set server: limiter: false in its settings.yml if only you can reach it. Then restart it."
	case e.status == http.StatusUnauthorized:
		return "Something in front of your SearXNG asks for a sign-in. Use an address on your own network that goes past it."
	case e.status >= 300 && e.status < 400:
		if e.moved == "" {
			return "That address sends visitors somewhere else, so it may ask for a sign-in. Use an address that goes straight to SearXNG."
		}
		return "That address sends visitors on to " + e.moved + ". If that's your SearXNG, use that address. If it's a sign-in page, use an address that goes straight to SearXNG."
	case e.status == http.StatusOK:
		return "Something answered there, but not like SearXNG. Check the address and the port."
	case e.status == http.StatusNotFound:
		return "Something answered there, but has no search page. Check the port, and the path if SearXNG isn't at the top of the address."
	case e.status != 0:
		return fmt.Sprintf("Your SearXNG answered with error %d. Its log says why.", e.status)
	case errors.As(err, &name):
		return "Honeycomb can't find that name. A container's name only works if it's on Honeycomb's Docker network. The server's address on your network and SearXNG's port always work, such as http://192.168.1.10:8080."
	case errors.As(err, &cert):
		return "The certificate at that address isn't one Honeycomb trusts. On your own network, use SearXNG's http address and port instead."
	}
	return "Nothing answered at that address. Check that SearXNG is running, and the port. From Honeycomb's container, use the server's address on your network and the port that Docker opens for SearXNG."
}

func askSearch(ctx context.Context, address string) (*SearchResults, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := searchClient.Do(req)
	if err != nil {
		return nil, &searchErr{cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		e := &searchErr{status: resp.StatusCode}
		if to, err := resp.Location(); err == nil {
			to.RawQuery, to.Fragment, to.User = "", "", nil
			e.moved = cut(to.String(), 200)
		}
		return nil, e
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
		return nil, &searchErr{status: http.StatusOK, cause: err}
	}
	if raw.Results == nil {
		return nil, &searchErr{status: http.StatusOK}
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
