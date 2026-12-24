package stack

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/settings"
)

// What package alerts needs: who uses which bridge, whether a bridge is up,
// and a chat to tell people in.

// ApplyAlerts saves the alert settings. Bridges restart if theirs change:
// with alerts off, their bots go back to reporting lost logins.
func (m *Manager) ApplyAlerts(ctx context.Context, next settings.Alerts, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.settings.Update(func(cur *settings.Settings) error { cur.Alerts = next; return nil })
	if err != nil {
		return err
	}
	log("Saved")
	return m.refreshBridges(ctx, s, log)
}

// BridgeUsers lists who has logged in to each enabled bridge, by bridge ID.
func (m *Manager) BridgeUsers(ctx context.Context) (map[string][]string, error) {
	logins, err := m.bridgeLogins(ctx, m.settings.Get())
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for user, ls := range logins {
		for _, l := range ls {
			out[l.bridge] = append(out[l.bridge], user)
		}
	}
	return out, nil
}

// BridgeUp reports whether a bridge's container is running and healthy.
func (m *Manager) BridgeUp(ctx context.Context, id string) (bool, error) {
	info, err := m.docker.Inspect(ctx, containerName(BridgeService(id)))
	if errors.Is(err, docker.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	health := info.HealthStatus()
	return info.State.Status == "running" && (health == "healthy" || health == ""), nil
}

// BridgeTitle is a bridge's name for people.
func (m *Manager) BridgeTitle(b settings.Bridge) string { return bridgeTitle(b) }

// SendNotice sends user a message from Honeycomb's service account. It goes to
// room if they're still in it, or a new chat otherwise, and the one it went to
// is returned.
func (m *Manager) SendNotice(ctx context.Context, user, room string, content map[string]any) (string, error) {
	tok, err := m.adminToken(ctx)
	if err != nil {
		return "", err
	}
	if room != "" {
		in, err := inRoom(ctx, tok, room, user)
		if err != nil {
			return "", err
		}
		if !in {
			room = ""
		}
	}
	if room == "" {
		if room, err = m.noticeRoom(ctx, tok, user); err != nil {
			return "", err
		}
	}
	return room, synapseCall(ctx, http.MethodPut, "/_matrix/client/v3/rooms/"+url.PathEscape(room)+
		"/send/m.room.message/"+settings.RandomString(16), tok, content, nil)
}

func inRoom(ctx context.Context, tok, room, user string) (bool, error) {
	var out struct {
		Joined map[string]any `json:"joined"`
	}
	err := synapseCall(ctx, http.MethodGet, "/_matrix/client/v3/rooms/"+url.PathEscape(room)+"/joined_members", tok, nil, &out)
	var se *synapseError
	if errors.As(err, &se) && (se.Status == http.StatusForbidden || se.Status == http.StatusNotFound) {
		return false, nil // the room is gone, or the service account was removed from it
	} else if err != nil {
		return false, err
	}
	_, in := out.Joined[user]
	return in, nil
}

// noticeRoom makes a chat between Honeycomb and user, and puts them in it.
// It's open for the moment that takes, because joining someone to a closed
// room sends them an invitation first.
func (m *Manager) noticeRoom(ctx context.Context, tok, user string) (string, error) {
	var made struct {
		RoomID string `json:"room_id"`
	}
	state := func(typ string, content map[string]any) map[string]any {
		return map[string]any{"type": typ, "state_key": "", "content": content}
	}
	if err := synapseCall(ctx, http.MethodPost, "/_matrix/client/v3/createRoom", tok, map[string]any{
		"preset":           "private_chat",
		"visibility":       "private",
		"name":             "Honeycomb",
		"topic":            "Tells you when a bridge signs you out or stops working.",
		"creation_content": map[string]any{"m.federate": false},
		"initial_state": []any{
			state("m.room.join_rules", map[string]any{"join_rule": "public"}),
			state("m.room.history_visibility", map[string]any{"history_visibility": "joined"}),
		},
	}, &made); err != nil {
		return "", err
	}
	err := synapseCall(ctx, http.MethodPost, "/_synapse/admin/v1/join/"+url.PathEscape(made.RoomID), tok, map[string]any{"user_id": user}, nil)
	if err == nil {
		err = synapseCall(ctx, http.MethodPut, "/_matrix/client/v3/rooms/"+url.PathEscape(made.RoomID)+"/state/m.room.join_rules/", tok,
			map[string]any{"join_rule": "invite"}, nil)
	}
	if err != nil {
		// Don't leave a half-made room behind.
		_ = synapseCall(context.WithoutCancel(ctx), http.MethodDelete, "/_synapse/admin/v2/rooms/"+url.PathEscape(made.RoomID), tok, map[string]any{"purge": true}, nil)
		return "", err
	}
	return made.RoomID, nil
}
