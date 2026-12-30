package stack

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/errordlien/honeycomb/internal/hive"
)

// The settings a person's Hive apps share, see docs/SETTINGS-SYNC.md.

// ErrNoHiveSettings means Honeycomb has no way into people's account data:
// it acts for them through the appservice that bridges and AI access use.
var ErrNoHiveSettings = errors.New("settings can sync once the server has a bridge")

func (m *Manager) accountDataURL(userID, section string) (path, token string, err error) {
	s := m.settings.Get()
	if !s.SetupComplete || !s.NeedsDoublePuppet() {
		return "", "", ErrNoHiveSettings
	}
	u := url.PathEscape(userID)
	return "/_matrix/client/v3/user/" + u + "/account_data/" + hive.Prefix + section + "?user_id=" + url.QueryEscape(userID), s.DoublePuppet.ASToken, nil
}

// HiveSettings reads a section of userID's settings.
func (m *Manager) HiveSettings(ctx context.Context, userID, section string) (hive.Doc, error) {
	path, token, err := m.accountDataURL(userID, section)
	if err != nil {
		return hive.Doc{}, err
	}
	var raw json.RawMessage
	err = synapseCall(ctx, http.MethodGet, path, token, nil, &raw)
	var se *synapseError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		err = nil
	}
	if err != nil {
		return hive.Doc{}, err
	}
	return hive.Parse(raw)
}

// SetHiveSetting changes one of userID's settings. Another app may store its
// own change at the same moment and overwrite this one, so it looks again.
func (m *Manager) SetHiveSetting(ctx context.Context, userID, section, key string, value any) error {
	path, token, err := m.accountDataURL(userID, section)
	if err != nil {
		return err
	}
	stored, err := m.HiveSettings(ctx, userID, section)
	if err != nil {
		return err
	}
	want, err := stored.Set(key, value, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	for range 3 {
		data, err := hive.Merge(stored, want).Encode()
		if err != nil {
			return err
		}
		if err := synapseCall(ctx, http.MethodPut, path, token, data, nil); err != nil {
			return err
		}
		if stored, err = m.HiveSettings(ctx, userID, section); err != nil {
			return err
		}
		if stored.Has(want) {
			return nil
		}
	}
	return errors.New("another app is changing your settings right now. Try again in a moment")
}
