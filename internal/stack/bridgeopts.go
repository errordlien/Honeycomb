package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// --- Simple settings per bridge ------------------------------------------------

// BridgeOptions returns the simple settings form for a bridge: the options
// its version has and their current values (generated config plus overrides).
func (m *Manager) BridgeOptions(id string) ([]bridges.Option, map[string]any, error) {
	s := m.settings.Get()
	svc := BridgeService(id)
	b, _, err := bridgeOf(svc, s)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := m.effectiveTree(svc, s)
	if err != nil {
		return nil, nil, err
	}
	opts, values := bridges.OptionValues(b.Type, cfg)
	if opts == nil {
		opts = []bridges.Option{}
	}
	return opts, values, nil
}

func (m *Manager) effectiveTree(svc string, s settings.Settings) (map[string]any, error) {
	data, _, err := m.Effective(svc, s)
	if err != nil {
		return nil, err
	}
	return yamlx.Parse(data)
}

// ApplyBridgeOptions saves form values into the bridge's config and restarts
// it, with the same checks, history and rollback as an Advanced edit.
func (m *Manager) ApplyBridgeOptions(ctx context.Context, id string, values map[string]any, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	svc := BridgeService(id)
	b, _, err := bridgeOf(svc, s)
	if err != nil {
		return err
	}
	cfg, err := m.effectiveTree(svc, s)
	if err != nil {
		return err
	}
	changed, err := bridges.SetOptions(b.Type, cfg, values)
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		log("Nothing to change")
		return nil
	}
	out, err := yamlx.Marshal(cfg)
	if err != nil {
		return err
	}
	reason := "Settings: " + strings.Join(changed, ", ")
	if len(reason) > 120 {
		reason = reason[:117] + "..."
	}
	return m.apply(ctx, svc, s, nil, append([]byte(header(svc)), out...), reason, log)
}

// --- Bot avatars ------------------------------------------------------------------

// synapseURL is where Honeycomb reaches Synapse on the honeycomb network.
var synapseURL = bridges.SynapseAddress

// uploadBotAvatar puts Honeycomb's avatar for the bridge in the local media
// repository, as the bridge's appservice, and returns its mxc:// URI.
func (m *Manager) uploadBotAvatar(ctx context.Context, b settings.Bridge) (string, error) {
	img := bridges.Avatar(b.Type)
	if img == nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		synapseURL+"/_matrix/media/v3/upload?filename="+b.Type+"-bridge.png", bytes.NewReader(img))
	if err != nil {
		return "", err
	}
	// No user_id: the upload is made as the appservice's own sender user,
	// which Synapse registers when it loads the registration.
	req.Header.Set("Authorization", "Bearer "+b.Secrets.ASToken)
	req.Header.Set("Content-Type", "image/png")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Synapse answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ContentURI string `json:"content_uri"`
	}
	if err := json.Unmarshal(body, &out); err != nil || !strings.HasPrefix(out.ContentURI, "mxc://") {
		return "", fmt.Errorf("unexpected upload response: %s", body)
	}
	return out.ContentURI, nil
}

// ensureBotAvatar uploads the bot avatar for bridge id if it has none yet and
// saves it in the settings. It returns the updated settings. Failure only
// costs the bot its picture, so callers log it and carry on.
func (m *Manager) ensureBotAvatar(ctx context.Context, s settings.Settings, id string) (settings.Settings, bool, error) {
	b, ok := s.Bridge(id)
	if !ok || b.BotAvatar != "" {
		return s, false, nil
	}
	uri, err := m.uploadBotAvatar(ctx, *b)
	if err != nil || uri == "" {
		return s, false, err
	}
	saved, err := m.settings.Update(func(cur *settings.Settings) error {
		if cb, ok := cur.Bridge(id); ok {
			cb.BotAvatar = uri
		}
		return nil
	})
	if err != nil {
		return s, false, err
	}
	return saved, true, nil
}

// backfillAvatars gives bridges added before Honeycomb had its own avatars
// one, then rewrites and restarts them.
func (m *Manager) backfillAvatars(ctx context.Context, log func(string, ...any)) {
	s := m.settings.Get()
	var missing []string
	for _, b := range s.EnabledBridges() {
		if b.BotAvatar == "" && bridges.Avatar(b.Type) != nil {
			missing = append(missing, b.ID)
		}
	}
	if len(missing) == 0 {
		return
	}
	if err := m.waitHealthy(ctx, containerName("synapse"), func(string, ...any) {}); err != nil {
		log("Bot avatars: Synapse isn't ready (%v); will try at the next start", err)
		return
	}
	for _, id := range missing {
		next, changed, err := m.ensureBotAvatar(ctx, s, id)
		if err != nil {
			log("Bridge %s: couldn't upload its bot avatar: %v", id, err)
			continue
		}
		if !changed {
			continue
		}
		s = next
		if err := m.refreshBridge(ctx, s, id, log); err != nil {
			log("Bridge %s: %v", id, err)
		}
	}
}

// refreshBridge rewrites one bridge's config from settings and restarts it
// if the config changed.
func (m *Manager) refreshBridge(ctx context.Context, s settings.Settings, id string, log func(string, ...any)) error {
	svc := BridgeService(id)
	cfg, _, err := m.Effective(svc, s)
	if err != nil {
		return err
	}
	if err := m.writeBridgeFiles(svc, s, cfg); err != nil {
		return err
	}
	started, err := m.ensureContainer(ctx, m.bridgeSpec(svc, s, hashBytes(cfg)), log)
	if err == nil && started {
		err = m.waitHealthy(ctx, containerName(svc), log)
	}
	return err
}
