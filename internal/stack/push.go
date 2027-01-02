package stack

import (
	"bytes"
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

// SygnalService is the service name of the push gateway.
const SygnalService = "sygnal"

func (m *Manager) sygnalDir() string { return m.paths.local("sygnal") }

func (m *Manager) hasPushKey() bool {
	_, err := os.Stat(filepath.Join(m.sygnalDir(), render.SygnalKeyFile))
	return err == nil
}

func (m *Manager) writeSygnalFiles(s settings.Settings, config []byte) error {
	dir := m.sygnalDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return settings.WriteFileAtomic(filepath.Join(dir, "sygnal.yaml"), config, 0o600)
}

func (m *Manager) sygnalSpec(s settings.Settings, configHash string) docker.ContainerSpec {
	ports := map[int]int{}
	if p := s.Proxy.Publish(s.Push.HostPort); p > 0 {
		ports[p] = render.SygnalPort
	}
	// The key file's hash restarts Sygnal when a new key is uploaded.
	key, _ := os.ReadFile(filepath.Join(m.sygnalDir(), render.SygnalKeyFile))
	return docker.ContainerSpec{
		Name:    containerName(SygnalService),
		Image:   s.Push.Image,
		Network: Network,
		Aliases: []string{render.SygnalContainer},
		Labels:  map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: SygnalService},
		Env:     []string{"SYGNAL_CONF=" + render.SygnalConfigPath, "HONEYCOMB_CONFIG_HASH=" + configHash + "-" + hashBytes(key)},
		Binds:   []string{m.paths.host("sygnal") + ":/data"},
		Ports:   ports,
		// The image's own health check calls curl, which the image doesn't
		// have (0.17.0), so it never turns healthy. Python is there.
		Healthcheck: &docker.Healthcheck{
			Test:        []string{"CMD", "python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:5000/health', timeout=4)"},
			Interval:    int64(15 * time.Second),
			Timeout:     int64(5 * time.Second),
			Retries:     3,
			StartPeriod: int64(10 * time.Second),
		},
	}
}

// guardSygnal keeps Nectar's app and the uploaded key wired up.
func guardSygnal(s settings.Settings, base, tree map[string]any, res *CheckResult) {
	app := yamlxEscape(s.Push.AppID)
	for _, p := range []string{"apps." + app + ".service_account_file", "apps." + app + ".project_id", "apps." + app + ".type"} {
		a, _ := yamlx.Get(base, p)
		b, _ := yamlx.Get(tree, p)
		if !yamlx.Equal(a, b) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s must stay as Honeycomb sets it; change the app ID or key on the Push page.", p))
		}
	}
	if v, _ := yamlx.Get(tree, "log.setup.version"); v == nil {
		res.Errors = append(res.Errors, "log.setup.version is missing; Sygnal crashes at start without it.")
	}
	if p, _ := yamlx.Get(tree, "http.port"); !yamlx.Equal(p, render.SygnalPort) {
		res.Errors = append(res.Errors, fmt.Sprintf("http.port must stay %d; the proxy and health check use it.", render.SygnalPort))
	}
}

func yamlxEscape(key string) string { return strings.ReplaceAll(key, ".", `\.`) }

// PushStatus is what the Push page shows.
type PushStatus struct {
	settings.Push
	HasKey bool   `json:"hasKey"`
	State  string `json:"state"`
	Health string `json:"health"`
}

func (m *Manager) Push(ctx context.Context) PushStatus {
	s := m.settings.Get()
	st := PushStatus{Push: s.Push, HasKey: m.hasPushKey(), State: "off"}
	if s.Push.Enabled {
		st.State = "not running"
		if info, err := m.docker.Inspect(ctx, containerName(SygnalService)); err == nil {
			st.State, st.Health = info.State.Status, info.HealthStatus()
		}
	}
	return st
}

// serviceAccount is the part of a Google service account key Honeycomb checks.
type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
}

// ParseServiceAccount checks an uploaded Firebase key without keeping it.
func ParseServiceAccount(data []byte) (serviceAccount, error) {
	var sa serviceAccount
	if err := json.Unmarshal(data, &sa); err != nil {
		return sa, errors.New("that isn't a JSON key file. In Firebase, open Project settings, Service accounts, Generate new private key")
	}
	if sa.Type != "service_account" || sa.ProjectID == "" || sa.ClientEmail == "" || !strings.Contains(sa.PrivateKey, "PRIVATE KEY") {
		return sa, errors.New("that JSON isn't a service account key (it needs type, project_id, client_email and private_key). google-services.json is the app's file, not this one")
	}
	return sa, nil
}

// SetPushKey stores the Firebase service account key next to Sygnal's
// config. It never leaves the server. If Sygnal is running it restarts
// with the new key, and the old key comes back if it doesn't start.
func (m *Manager) SetPushKey(ctx context.Context, data []byte, log func(string, ...any)) error {
	sa, err := ParseServiceAccount(data)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	keyPath := filepath.Join(m.sygnalDir(), render.SygnalKeyFile)
	oldKey, _ := os.ReadFile(keyPath)
	if err := os.MkdirAll(m.sygnalDir(), 0o700); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(keyPath, data, 0o600); err != nil {
		return err
	}
	s := prev
	s.Push.ProjectID, s.Push.ClientEmail = sa.ProjectID, sa.ClientEmail
	log("Saved the key for %s (%s)", sa.ProjectID, sa.ClientEmail)
	if !prev.Push.Enabled {
		_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Push = s.Push; return nil })
		return err
	}
	cfg, _, err := m.Effective(SygnalService, s)
	if err == nil {
		err = m.apply(ctx, SygnalService, s, &prev, cfg, "New Firebase key", log)
	}
	if err != nil && len(oldKey) > 0 {
		log("Putting the previous key back")
		_ = settings.WriteFileAtomic(keyPath, oldKey, 0o600)
		if cur, rerr := os.ReadFile(m.configPath(SygnalService)); rerr == nil {
			_, _ = m.ensureContainer(ctx, m.sygnalSpec(m.settings.Get(), hashBytes(cur)), log)
		}
	}
	return err
}

// EnablePush starts Sygnal, or stops it.
func (m *Manager) EnablePush(ctx context.Context, enabled bool, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	if !prev.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	if !enabled {
		m.removeContainer(ctx, SygnalService, log)
		if _, err := m.settings.Update(func(cur *settings.Settings) error { cur.Push.Enabled = false; return nil }); err != nil {
			return err
		}
		log("Push is off. Nectar falls back to its own background sync.")
		m.refreshSwarm(ctx, m.settings.Get(), log)
		return nil
	}
	if !m.hasPushKey() {
		return errors.New("upload the Firebase service account key first")
	}
	s := prev
	s.Push.Enabled = true
	if s.Push.Image == "" {
		s.Push.Image = settings.DefaultSygnalImage
	}
	cfg, _, err := m.Effective(SygnalService, s)
	if err != nil {
		return err
	}
	if res := m.check(ctx, SygnalService, s, cfg); !res.OK {
		return fmt.Errorf("the Sygnal config isn't valid: %s", strings.Join(res.Errors, "; "))
	}
	if err := m.writeSygnalFiles(s, cfg); err != nil {
		return err
	}
	_, err = m.ensureContainer(ctx, m.sygnalSpec(s, hashBytes(cfg)), log)
	if err == nil {
		err = m.waitHealthy(ctx, containerName(SygnalService), log)
	}
	if err != nil {
		err = m.withLogs(ctx, SygnalService, err)
		m.removeContainer(ctx, SygnalService, log)
		return err
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error { cur.Push = s.Push; return nil }); err != nil {
		return err
	}
	log("Sygnal is running. Point your proxy's /_matrix/push/ at it (see the Proxy page).")
	m.refreshSwarm(ctx, m.settings.Get(), log)
	return nil
}

// ApplyPush saves the app ID, the host port and, when next has one, the image,
// restarting Sygnal if it runs.
func (m *Manager) ApplyPush(ctx context.Context, next settings.Push, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	s := prev
	s.Push.AppID, s.Push.HostPort = next.AppID, next.HostPort
	if next.Image != "" {
		s.Push.Image = next.Image
	}
	if err := s.Validate(); err != nil {
		return err
	}
	if !prev.Push.Enabled {
		_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Push = s.Push; return nil })
		log("Saved")
		return err
	}
	cfg, _, err := m.Effective(SygnalService, s)
	if err != nil {
		return err
	}
	return m.apply(ctx, SygnalService, s, &prev, cfg, "Push settings changed", log)
}

// PushTest is the result of a test push.
type PushTest struct {
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
	Log    string `json:"log,omitempty"`
}

var pushClient = &http.Client{Timeout: 30 * time.Second}

// TestPush sends Sygnal a notification for a made-up device. Sygnal has to
// get a token from Google and send it to Firebase, which rejects the fake
// device. That rejection proves the key, the project and the Firebase API
// all work, without bothering a real phone.
func (m *Manager) TestPush(ctx context.Context) PushTest {
	s := m.settings.Get()
	if !s.Push.Enabled {
		return PushTest{Detail: "Push is off."}
	}
	pushkey := "honeycomb-test-" + settings.RandomString(8)
	body, _ := json.Marshal(map[string]any{"notification": map[string]any{
		"event_id": "$honeycomb-test", "room_id": "!honeycomb-test:" + s.ServerName, "type": "m.room.message",
		"sender": "@honeycomb:" + s.ServerName, "prio": "high", "counts": map[string]int{"unread": 1},
		"devices": []any{map[string]any{"app_id": s.Push.AppID, "pushkey": pushkey, "pushkey_ts": 0, "data": map[string]any{}}},
	}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, render.SygnalURL()+"/_matrix/push/v1/notify", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := pushClient.Do(req)
	if err != nil {
		return PushTest{Detail: "Honeycomb couldn't reach Sygnal: " + err.Error(), Fix: "Check Sygnal is running on the Dashboard."}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	logs, _ := m.docker.Logs(ctx, containerName(SygnalService), 40)
	logs = pushErrors(logs)
	switch {
	case resp.StatusCode == http.StatusOK:
		var out struct {
			Rejected []string `json:"rejected"`
		}
		json.Unmarshal(raw, &out)
		if len(out.Rejected) == 1 && out.Rejected[0] == pushkey {
			return PushTest{OK: true, Detail: fmt.Sprintf("Google accepted the key for %s and Firebase answered for the test device (which doesn't exist, so it was rejected, as expected). Real devices will get pushes.", s.Push.ProjectID)}
		}
		return PushTest{OK: true, Detail: "Sygnal sent the test push."}
	case resp.StatusCode == http.StatusBadGateway:
		return PushTest{Detail: "Firebase refused the push (Sygnal answered 502).", Fix: "Check the key belongs to the Firebase project Nectar was built with, and that the Firebase Cloud Messaging API (V1) is enabled for it in Google Cloud.", Log: logs}
	default:
		return PushTest{Detail: fmt.Sprintf("Sygnal answered HTTP %d.", resp.StatusCode), Fix: "Sygnal couldn't get a token from Google. Check the server can reach oauth2.googleapis.com and fcm.googleapis.com, and that the key hasn't been deleted in Google Cloud.", Log: logs}
	}
}

// pushErrors keeps the interesting lines of Sygnal's log.
func pushErrors(logs string) string {
	var keep []string
	for _, l := range strings.Split(stripTimestamps(logs), "\n") {
		if strings.Contains(l, "Error") || strings.Contains(l, "error") || strings.Contains(l, "WARN") || strings.Contains(l, "Exception") {
			keep = append(keep, strings.TrimSpace(l))
		}
	}
	if len(keep) > 8 {
		keep = keep[len(keep)-8:]
	}
	return strings.Join(keep, "\n")
}
