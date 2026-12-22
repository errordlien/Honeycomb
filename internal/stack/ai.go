package stack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
)

// AI access: the settings, and the Matrix sessions package ai uses to act as
// the people who turned it on.

// AIDeviceName is how the session shows in a person's list of devices.
const AIDeviceName = "Honeycomb AI access"

// ApplyAI saves the AI access settings. Synapse only restarts the first time,
// for the appservice that signs AI sessions in (no bridges and no MAS yet).
func (m *Manager) ApplyAI(ctx context.Context, next settings.AI, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	if !prev.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	s := prev
	s.AI = next
	if err := s.Validate(); err != nil {
		return err
	}
	if prev.AI.Enabled && !next.Enabled {
		// Off takes effect at once, whatever happens to the rest.
		prev.AI.Enabled = false
		if _, err := m.settings.Update(func(cur *settings.Settings) error { cur.AI.Enabled = false; return nil }); err != nil {
			return err
		}
	}
	if s.NeedsDoublePuppet() != prev.NeedsDoublePuppet() {
		cfg, _, err := m.Effective("synapse", s)
		if err != nil {
			return err
		}
		if cur, _ := os.ReadFile(m.configPath("synapse")); string(cur) != string(cfg) {
			return m.apply(ctx, "synapse", s, &prev, cfg, "AI access changed", log)
		}
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error { cur.AI = next; return nil }); err != nil {
		return err
	}
	log("Saved")
	return nil
}

// AISession signs in as userID on a device of its own and returns its access
// token. The token belongs to that one person, so nothing done with it can
// reach anyone else's chats.
func (m *Manager) AISession(ctx context.Context, userID, deviceID string) (string, error) {
	s := m.settings.Get()
	name, ok := strings.CutPrefix(userID, "@")
	name, ok2 := strings.CutSuffix(name, ":"+s.ServerName)
	if !ok || !ok2 {
		return "", fmt.Errorf("%s isn't a user on this server", userID)
	}
	if _, err := m.checkLocalpart(s, name); err != nil {
		return "", err
	}
	if s.Auth.Enabled {
		code, out, err := m.masRun(ctx, s, 2*time.Minute, "manage", "issue-compatibility-token", "-c", render.MASConfigPath, "--", name, deviceID)
		if err != nil {
			return "", err
		}
		match := compatTokenRe.FindStringSubmatch(out)
		if code != 0 || match == nil {
			return "", fmt.Errorf("mas-cli couldn't sign in for AI access: %s", lastErrorLine(out))
		}
		// mas-cli can't name the device and people can't under MAS, so the
		// admin API does. Only a label, so failing is fine.
		if tok, err := m.adminToken(ctx); err == nil {
			_ = synapseCall(ctx, http.MethodPut, "/_synapse/admin/v2/users/"+url.PathEscape(userID)+"/devices/"+url.PathEscape(deviceID), tok,
				map[string]any{"display_name": AIDeviceName}, nil)
		}
		return match[1], nil
	}
	var out struct {
		UserID      string `json:"user_id"`
		AccessToken string `json:"access_token"`
	}
	err := synapseCall(ctx, http.MethodPost, "/_matrix/client/v3/login", s.DoublePuppet.ASToken, map[string]any{
		"type":                        "m.login.application_service",
		"identifier":                  map[string]any{"type": "m.id.user", "user": name},
		"device_id":                   deviceID,
		"initial_device_display_name": AIDeviceName,
	}, &out)
	if err != nil {
		return "", err
	}
	if out.UserID != userID {
		return "", fmt.Errorf("Synapse signed in %s instead of %s", out.UserID, userID)
	}
	return out.AccessToken, nil
}

// EndAISession signs an AI session out, which also removes its device. An
// already dead session counts as done. Once sign-in is in MAS, Synapse no
// longer has a logout route and MAS answers it.
func (m *Manager) EndAISession(ctx context.Context, token string) error {
	base := synapseURL
	if s := m.settings.Get(); s.Auth.Enabled {
		base = strings.TrimSuffix(render.MASEndpoint(), "/")
	}
	err := matrixCall(ctx, base, http.MethodPost, "/_matrix/client/v3/logout", token, map[string]any{}, nil)
	var se *synapseError
	if errors.As(err, &se) && se.Status == http.StatusUnauthorized {
		return nil
	}
	return err
}

// SynapseURL is where Honeycomb reaches Synapse.
func (m *Manager) SynapseURL() string { return synapseURL }
