// Package hive reads and writes the settings a person's Hive apps share,
// kept in their Matrix account data. docs/SETTINGS-SYNC.md is the format.
package hive

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strings"
)

const (
	// Prefix comes before a section's name in the account data type.
	Prefix = "net.hive.settings."
	// Shared is the section every app uses.
	Shared = "shared"

	version = 1
	// maxSize keeps an event under what Matrix servers accept.
	maxSize = 48 << 10
	maxAt   = 1<<53 - 1
)

// ErrNewer means a newer app changed the format, so it must not be written.
var ErrNewer = errors.New("these settings were saved by a newer app, so update this one first")

// Doc is one section. Entries stay as they were read, with whatever a newer
// app put in them.
type Doc struct {
	entries map[string]entry
}

type entry struct {
	raw json.RawMessage
	at  int64
	by  string
}

var byRe = regexp.MustCompile(`^[a-z0-9]{8,32}$`)

func parseEntry(raw json.RawMessage) (entry, bool) {
	var e struct {
		At *int64  `json:"at"`
		By *string `json:"by"`
	}
	if json.Unmarshal(raw, &e) != nil || e.At == nil || e.By == nil || *e.At < 0 || *e.At > maxAt || !byRe.MatchString(*e.By) {
		return entry{}, false
	}
	return entry{raw: raw, at: *e.At, by: *e.By}, true
}

// Parse reads a section. Nothing stored yet is an empty one, and entries
// that make no sense are left out.
func Parse(data []byte) (Doc, error) {
	d := Doc{entries: map[string]entry{}}
	if len(bytes.TrimSpace(data)) == 0 {
		return d, nil
	}
	var in struct {
		Version int                        `json:"version"`
		Entries map[string]json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return d, err
	}
	if in.Version > version {
		return d, ErrNewer
	}
	for key, raw := range in.Entries {
		if e, ok := parseEntry(raw); ok {
			d.entries[key] = e
		}
	}
	return d, nil
}

// Encode is what goes in the account data.
func (d Doc) Encode() (json.RawMessage, error) {
	entries := make(map[string]json.RawMessage, len(d.entries))
	for key, e := range d.entries {
		entries[key] = e.raw
	}
	out, err := json.Marshal(map[string]any{"version": version, "entries": entries})
	if err == nil && len(out) > maxSize {
		return nil, errors.New("too many settings to sync")
	}
	return out, err
}

func (e entry) newerThan(o entry) bool {
	if e.at != o.at {
		return e.at > o.at
	}
	return e.by > o.by
}

// Merge joins two copies: for each setting, the last change wins. The result
// is the same whichever way round.
func Merge(a, b Doc) Doc {
	out := Doc{entries: maps.Clone(a.entries)}
	for key, e := range b.entries {
		if have, ok := out.entries[key]; !ok || e.newerThan(have) {
			out.entries[key] = e
		}
	}
	return out
}

// Get decodes a setting into out. False means it isn't set, was put back to
// the default, or isn't of out's type.
func (d Doc) Get(key string, out any) bool {
	var e struct {
		Value json.RawMessage `json:"value"`
	}
	if json.Unmarshal(d.entries[key].raw, &e) != nil || e.Value == nil || string(e.Value) == "null" {
		return false
	}
	return json.Unmarshal(e.Value, out) == nil
}

// Set changes a setting. It's always later than the change it replaces, even
// one from a device whose clock is ahead.
func (d Doc) Set(key string, value any, now int64) (Doc, error) {
	e := entry{at: now, by: strings.ToLower(rand.Text())}
	if old, ok := d.entries[key]; ok && old.at >= now {
		e.at = old.at + 1
	}
	var err error
	e.raw, err = json.Marshal(map[string]any{"value": value, "at": e.at, "by": e.by})
	if err != nil {
		return d, err
	}
	return Merge(d, Doc{entries: map[string]entry{key: e}}), nil
}

// Has reports whether d holds everything in other, or something later.
func (d Doc) Has(other Doc) bool {
	for key, e := range other.entries {
		if have, ok := d.entries[key]; !ok || e.newerThan(have) {
			return false
		}
	}
	return true
}
