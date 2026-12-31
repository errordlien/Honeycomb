package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Calls services. LiveKit has an editable config; lk-jwt-service is
// configured from the Calls page only (it reads environment variables).
const (
	LiveKitService   = "livekit"
	CallsAuthService = "lk-jwt"
)

func (m *Manager) callsDir() string { return m.paths.local("calls") }

func (m *Manager) writeLiveKitFiles(s settings.Settings, config []byte) error {
	dir := m.callsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(dir, "livekit.yaml"), config, 0o600); err != nil {
		return err
	}
	// LiveKit's image runs as root, but keep the directory owned like the
	// rest of the data so backups can read it.
	return chownTree(dir, s.Host.UID, s.Host.GID)
}

func (m *Manager) liveKitSpec(s settings.Settings, configHash string) docker.ContainerSpec {
	c := s.Calls
	ports, udp := map[int]int{}, map[int]int{}
	if host, _, _ := s.Proxy.HostAddress(); !c.MediaProxy || host != "" {
		ports[c.TCPPort], udp[c.UDPPort] = c.TCPPort, c.UDPPort
	}
	if p := s.Proxy.Publish(c.HostPort); p > 0 {
		ports[p] = render.LiveKitPort
	}
	return docker.ContainerSpec{
		Name:    containerName(LiveKitService),
		Image:   c.LiveKitImage,
		Network: Network,
		Aliases: []string{render.LiveKitContainer},
		Labels:  map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: LiveKitService},
		Cmd:     []string{"--config", render.LiveKitConfigPath},
		Env:     []string{"HONEYCOMB_CONFIG_HASH=" + configHash},
		Binds:   []string{m.paths.host("calls") + ":/data:ro"},
		// The media ports keep the same number outside and in, because LiveKit
		// tells clients which port to send to.
		Ports:    ports,
		UDPPorts: udp,
		Healthcheck: &docker.Healthcheck{
			Test:        []string{"CMD", "wget", "-q", "-O", "/dev/null", fmt.Sprintf("http://127.0.0.1:%d/", render.LiveKitPort)},
			Interval:    int64(15 * time.Second),
			Timeout:     int64(5 * time.Second),
			Retries:     3,
			StartPeriod: int64(10 * time.Second),
		},
	}
}

func (m *Manager) callsAuthSpec(s settings.Settings) docker.ContainerSpec {
	ports := map[int]int{}
	if p := s.Proxy.Publish(s.Calls.AuthHostPort); p > 0 {
		ports[p] = render.CallsAuthPort
	}
	var hosts []string
	if ip := s.Calls.LocalProxyIP; ip != "" && s.Calls.Host() != "" {
		hosts = []string{s.Calls.Host() + ":" + ip}
	}
	// The image has its own health check binary.
	return docker.ContainerSpec{
		ExtraHosts: hosts,
		Name:       containerName(CallsAuthService),
		Image:      s.Calls.AuthImage,
		Network:    Network,
		Aliases:    []string{render.CallsAuthContainer},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: CallsAuthService},
		Env:        render.CallsAuthEnv(s),
		Ports:      ports,
	}
}

// guardLiveKit keeps the parts of livekit.yaml that tie it to the token
// service, the proxy and the router as the Calls page sets them.
func guardLiveKit(base, tree map[string]any, res *CheckResult) {
	for _, p := range []string{"port", "keys", "webhook.api_key", "webhook.urls", "rtc.tcp_port", "rtc.udp_port"} {
		a, _ := yamlx.Get(base, p)
		b, _ := yamlx.Get(tree, p)
		if !yamlx.Equal(a, b) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s must stay as Honeycomb sets it; change the ports on the Calls page.", p))
		}
	}
	if v, _ := yamlx.Get(tree, "room.auto_create"); v == true {
		res.Warnings = append(res.Warnings, "room.auto_create lets anyone with a LiveKit token make rooms; Honeycomb keeps it off so only the token service does.")
	}
}

// CallsStatus is what the Calls page shows.
type CallsStatus struct {
	settings.Calls
	LiveKitURL     string `json:"livekitUrl"`
	AuthServiceURL string `json:"authServiceUrl"`
	LiveKit        string `json:"livekit"`
	LiveKitHealth  string `json:"livekitHealth"`
	Auth           string `json:"auth"`
	AuthHealth     string `json:"authHealth"`
}

func (m *Manager) Calls(ctx context.Context) CallsStatus {
	s := m.settings.Get()
	st := CallsStatus{Calls: s.Calls, LiveKitURL: s.Calls.LiveKitURL(), AuthServiceURL: s.Calls.AuthServiceURL(), LiveKit: "off", Auth: "off"}
	if s.Calls.Enabled {
		st.LiveKit, st.Auth = "not running", "not running"
		if info, err := m.docker.Inspect(ctx, containerName(LiveKitService)); err == nil {
			st.LiveKit, st.LiveKitHealth = info.State.Status, info.HealthStatus()
		}
		if info, err := m.docker.Inspect(ctx, containerName(CallsAuthService)); err == nil {
			st.Auth, st.AuthHealth = info.State.Status, info.HealthStatus()
		}
	}
	return st
}

// startCalls writes LiveKit's config and makes both containers match s.
func (m *Manager) startCalls(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	cfg, _, err := m.Effective(LiveKitService, s)
	if err != nil {
		return err
	}
	if res := m.check(ctx, LiveKitService, s, cfg); !res.OK {
		return fmt.Errorf("the LiveKit config isn't valid: %s", strings.Join(res.Errors, "; "))
	}
	if err := m.writeLiveKitFiles(s, cfg); err != nil {
		return err
	}
	if _, err := m.ensureContainer(ctx, m.liveKitSpec(s, hashBytes(cfg)), log); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName(LiveKitService), log); err != nil {
		return m.withLogs(ctx, LiveKitService, err)
	}
	return m.startCallsAuth(ctx, s, log)
}

func (m *Manager) startCallsAuth(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	if _, err := m.ensureContainer(ctx, m.callsAuthSpec(s), log); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName(CallsAuthService), log); err != nil {
		return m.withLogs(ctx, CallsAuthService, err)
	}
	return nil
}

func (m *Manager) stopCalls(ctx context.Context, log func(string, ...any)) {
	m.removeContainer(ctx, CallsAuthService, log)
	m.removeContainer(ctx, LiveKitService, log)
}

// EnableCalls starts LiveKit and the token service and tells Synapse about
// them, or takes them away again.
func (m *Manager) EnableCalls(ctx context.Context, enabled bool, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	if !prev.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	s := prev
	s.Calls.Enabled = enabled
	if !enabled {
		cfg, _, err := m.Effective("synapse", s)
		if err != nil {
			return err
		}
		if err := m.apply(ctx, "synapse", s, &prev, cfg, "Calls turned off", log); err != nil {
			return err
		}
		m.stopCalls(ctx, log)
		log("Calls are off. Synapse no longer offers them to apps.")
		return nil
	}
	if s.Calls.LiveKitImage == "" {
		s.Calls.LiveKitImage = settings.DefaultLiveKitImage
	}
	if s.Calls.AuthImage == "" {
		s.Calls.AuthImage = settings.DefaultCallsAuthImage
	}
	if !s.Calls.HasSecrets() {
		s.Calls.Secrets = settings.NewCallsSecrets()
	}
	if err := s.Validate(); err != nil {
		return err
	}
	log("Starting LiveKit and the call token service")
	if err := m.startCalls(ctx, s, log); err != nil {
		m.stopCalls(ctx, log)
		return err
	}
	cfg, _, err := m.Effective("synapse", s)
	if err == nil {
		err = m.apply(ctx, "synapse", s, &prev, cfg, "Calls turned on", log)
	}
	if err != nil {
		m.stopCalls(ctx, log)
		return err
	}
	log("Calls are on. Add the calls block from the Proxy page and forward the media ports on your router: %d/TCP and %d/UDP.", s.Calls.TCPPort, s.Calls.UDPPort)
	if s.Calls.MediaProxy {
		log("They go to Caddy, so its container has to publish them.")
	}
	return nil
}

// ApplyCalls saves the Calls page and any images next has, restarting what
// changed.
func (m *Manager) ApplyCalls(ctx context.Context, next settings.Calls, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	s := prev
	c := &s.Calls
	c.PublicURL, c.HostPort, c.AuthHostPort = next.PublicURL, next.HostPort, next.AuthHostPort
	c.TCPPort, c.UDPPort, c.NodeIP, c.RemotePublish = next.TCPPort, next.UDPPort, strings.TrimSpace(next.NodeIP), next.RemotePublish
	c.LocalProxyIP = strings.TrimSpace(next.LocalProxyIP)
	c.MediaProxy = next.MediaProxy
	if next.LiveKitImage != "" {
		c.LiveKitImage = next.LiveKitImage
	}
	if next.AuthImage != "" {
		c.AuthImage = next.AuthImage
	}
	if err := s.Validate(); err != nil {
		return err
	}
	if !prev.Calls.Enabled {
		_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Calls = s.Calls; return nil })
		log("Saved")
		return err
	}
	cfg, _, err := m.Effective(LiveKitService, s)
	if err != nil {
		return err
	}
	if err := m.apply(ctx, LiveKitService, s, &prev, cfg, "Calls settings changed", log); err != nil {
		return err
	}
	if err := m.startCallsAuth(ctx, s, log); err != nil {
		log("lk-jwt-service didn't start; going back to the previous settings")
		back, _, berr := m.Effective(LiveKitService, prev)
		if berr == nil {
			berr = m.apply(ctx, LiveKitService, prev, &s, back, "Calls settings rolled back", log)
		}
		if berr == nil {
			berr = m.startCallsAuth(ctx, prev, log)
		}
		if berr != nil {
			return fmt.Errorf("%w; going back also failed: %v", err, berr)
		}
		return fmt.Errorf("rolled back: %w", err)
	}
	syn, _, err := m.Effective("synapse", s)
	if err != nil {
		return err
	}
	if cur, _ := os.ReadFile(m.configPath("synapse")); string(cur) != string(syn) {
		return m.apply(ctx, "synapse", s, nil, syn, "Calls settings changed", log)
	}
	return nil
}

// CallsTest is one line of the Calls page's self-test.
type CallsTest struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

var callsClient = &http.Client{Timeout: 10 * time.Second}

// TestCalls checks the pieces on the Docker network: LiveKit, the token
// service, what Synapse advertises, and that Synapse forwards token
// requests. The Proxy page's checks cover the outside.
func (m *Manager) TestCalls(ctx context.Context) []CallsTest {
	s := m.settings.Get()
	if !s.Calls.Enabled {
		return []CallsTest{{Name: "Calls", Detail: "Calls are off."}}
	}
	var out []CallsTest
	get := func(url, token string) (int, []byte, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := callsClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, body, nil
	}

	t := CallsTest{Name: "LiveKit media server"}
	if code, body, err := get(render.LiveKitInternalURL()+"/", ""); err != nil {
		t.Detail, t.Fix = err.Error(), "Check LiveKit on the Dashboard and its log."
	} else if code != 200 {
		t.Detail = fmt.Sprintf("HTTP %d: %s", code, strings.TrimSpace(string(body)))
	} else {
		t.OK, t.Detail = true, "Running."
	}
	out = append(out, t)

	t = CallsTest{Name: "Call token service (lk-jwt-service)"}
	if code, _, err := get(render.CallsAuthURL()+"/healthz", ""); err != nil {
		t.Detail, t.Fix = err.Error(), "Check lk-jwt on the Dashboard and its log."
	} else if code != 200 {
		t.Detail = fmt.Sprintf("HTTP %d from /healthz.", code)
	} else {
		t.OK, t.Detail = true, "Running."
	}
	out = append(out, t)

	// The appservice token is a valid access token for its own user.
	syn := fmt.Sprintf("http://%s:%d", render.SynapseContainer, render.SynapsePort)
	t = CallsTest{Name: "Synapse offers calls to apps (/rtc/transports)"}
	if code, body, err := get(syn+"/_matrix/client/v1/rtc/transports", s.Calls.Secrets.ASToken); err != nil {
		t.Detail = err.Error()
	} else if code != 200 {
		t.Detail = fmt.Sprintf("HTTP %d: %s", code, strings.TrimSpace(string(body)))
		t.Fix = "Re-apply calls (turn them off and on) so Synapse gets the matrix_rtc settings."
	} else {
		// v1 answers "transports"; the unstable MSC4143 path "rtc_transports".
		var tr struct {
			Transports []map[string]any `json:"transports"`
		}
		json.Unmarshal(body, &tr)
		want := s.Calls.LiveKitURL()
		found := false
		for _, x := range tr.Transports {
			if x["url"] == want {
				found = true
			}
		}
		if found {
			t.OK, t.Detail = true, fmt.Sprintf("Synapse advertises %s (%d transports).", want, len(tr.Transports))
		} else {
			t.Detail = fmt.Sprintf("Synapse answered %s, which doesn't include %s.", strings.TrimSpace(string(body)), want)
		}
	}
	out = append(out, t)

	// A token request for a room the service user isn't in. lk-jwt-service
	// refuses it, which proves Synapse forwarded it there.
	t = CallsTest{Name: "Synapse forwards token requests to lk-jwt-service"}
	body := `{"url":"` + s.Calls.LiveKitURL() + `","room_id":"!honeycomb-test:` + s.ServerName + `","slot_id":"m.call#room","member_id":"honeycomb-test"}`
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, syn+"/_matrix/client/v1/rtc/livekit/get_token", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.Calls.Secrets.ASToken)
	req.Header.Set("Content-Type", "application/json")
	if resp, err := callsClient.Do(req); err != nil {
		t.Detail = err.Error()
	} else {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		resp.Body.Close()
		var e struct {
			Errcode string `json:"errcode"`
			Error   string `json:"error"`
		}
		json.Unmarshal(raw, &e)
		switch {
		case resp.StatusCode == http.StatusNotFound && e.Errcode == "M_UNRECOGNIZED":
			t.Detail = "Synapse doesn't know the endpoint."
			t.Fix = "Synapse needs msc4512_enabled and the lk-jwt-service registration; re-apply calls."
		case resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable:
			t.Detail = fmt.Sprintf("HTTP %d: Synapse couldn't reach lk-jwt-service.", resp.StatusCode)
		default:
			t.OK = true
			t.Detail = fmt.Sprintf("Answered HTTP %d %s (expected: the test user isn't in the room).", resp.StatusCode, e.Errcode)
		}
	}
	out = append(out, t)
	return out
}
