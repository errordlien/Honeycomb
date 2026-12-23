package importer

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Registration is what an old appservice registration file says.
type Registration struct {
	ID              string `json:"id"`
	URL             string `json:"url"`
	ASToken         string `json:"-"`
	HSToken         string `json:"-"`
	SenderLocalpart string `json:"senderLocalpart"`
	// Bot is the one exact user the namespace claims, Prefix the start of
	// every ghost's localpart (e.g. whatsapp_).
	Bot    string `json:"bot"`
	Prefix string `json:"prefix"`
}

// Host is the hostname in the registration's URL, which on Docker is
// usually the bridge's container name.
func (r Registration) Host() string {
	u, err := url.Parse(r.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

var nsRe = regexp.MustCompile(`^\^?@(.+?):`)

// ParseRegistration reads an appservice registration.
func ParseRegistration(reg map[string]any) (Registration, error) {
	r := Registration{
		ID:              str(reg["id"]),
		URL:             str(reg["url"]),
		ASToken:         str(reg["as_token"]),
		HSToken:         str(reg["hs_token"]),
		SenderLocalpart: str(reg["sender_localpart"]),
	}
	if r.ID == "" || r.ASToken == "" || r.HSToken == "" {
		return r, fmt.Errorf("the registration is missing its id or tokens")
	}
	ns, _ := reg["namespaces"].(map[string]any)
	for _, u := range list(ns["users"]) {
		m, _ := u.(map[string]any)
		re := str(m["regex"])
		sm := nsRe.FindStringSubmatch(re)
		if sm == nil {
			continue
		}
		local := sm[1]
		if p, ok := cutWildcard(local); ok {
			if r.Prefix == "" && p != "" {
				r.Prefix = p
			}
			continue
		}
		if r.Bot == "" {
			r.Bot = unescape(local)
		}
	}
	return r, nil
}

func cutWildcard(local string) (string, bool) {
	for _, w := range []string{".+", ".*", `[^:]+`, `[^:]*`} {
		if p, ok := strings.CutSuffix(local, w); ok {
			return unescape(p), true
		}
	}
	return "", false
}

func unescape(s string) string {
	return regexp.MustCompile(`\\(.)`).ReplaceAllString(s, "$1")
}

// Bridge is an old bridge as Honeycomb will run it.
type Bridge struct {
	// Type is a catalogue type ("whatsapp", "instagram", ...), or "" when
	// it couldn't be told.
	Type         string       `json:"type"`
	Registration Registration `json:"registration"`
	// UsernameTemplate and BotUsername keep the old ghosts' and bot's IDs.
	UsernameTemplate string   `json:"usernameTemplate"`
	BotUsername      string   `json:"botUsername"`
	BotAvatar        string   `json:"botAvatar,omitempty"`
	PickleKey        string   `json:"-"`
	Database         Database `json:"database"`
	// Carried are the old settings that differ from the new version's
	// defaults and that it still has.
	Carried     map[string]any `json:"-"`
	CarriedKeys []string       `json:"carried"`
	Dropped     []Note         `json:"dropped"`
	Blockers    []string       `json:"blockers"`
	Warnings    []string       `json:"warnings"`
}

// DetectType tells the bridge from its image and config.
func DetectType(image string, cfg map[string]any, reg Registration) (string, string) {
	img := strings.ToLower(image)
	name, tag, _ := strings.Cut(img[strings.LastIndex(img, "/")+1:], ":")
	mode := strings.ToLower(str(get(cfg, "network.mode")))
	switch {
	case strings.Contains(img, "whatsapp"):
		return "whatsapp", ""
	case strings.Contains(img, "signal") && !strings.Contains(img, "sygnal"):
		return "signal", ""
	case strings.Contains(img, "gmessages"):
		return "gmessages", ""
	case strings.Contains(img, "linkedin"):
		return "linkedin", ""
	case strings.Contains(img, "instagram"), name == "meta" && strings.HasPrefix(tag, "ig-"):
		return "instagram", ""
	case name == "meta" || strings.Contains(img, "mautrix-meta") || strings.Contains(img, "mautrix/meta"):
		if mode == "instagram" {
			return "instagram", "This mautrix-meta bridge runs in Instagram mode. Meta switched that API off in August 2026, so Honeycomb moves it to the new mautrix-instagram bridge, which takes the same database."
		}
		return "meta", ""
	}
	if strings.Contains(img, "mautrix") {
		for _, t := range newerTypes {
			if name == t || name == "mautrix-"+t {
				return t, ""
			}
		}
	}
	// No telling image: guess from names.
	for _, s := range []string{reg.ID, reg.Prefix, reg.Bot} {
		s = strings.ToLower(s)
		switch {
		case strings.Contains(s, "whatsapp"):
			return "whatsapp", ""
		case strings.Contains(s, "signal"):
			return "signal", ""
		case strings.Contains(s, "gmessages"):
			return "gmessages", ""
		case strings.Contains(s, "linkedin"):
			return "linkedin", ""
		case strings.Contains(s, "instagram"):
			return "instagram", ""
		case strings.Contains(s, "facebook"), strings.Contains(s, "messenger"), strings.Contains(s, "meta"):
			if mode == "instagram" {
				return "instagram", ""
			}
			return "meta", ""
		}
	}
	// These names are common in other projects' bridges too, so only take one
	// that uses mautrix's own names all through.
	for _, t := range newerTypes {
		if reg.ID == t && reg.Prefix == t+"_" {
			return t, ""
		}
	}
	return "", ""
}

// newerTypes are the bridges with nothing special about telling them apart.
var newerTypes = []string{"telegram", "discord", "slack", "twitter", "gvoice", "googlechat", "bluesky", "zulip", "irc"}

// oldLayout is true for the config of a bridge from before mautrix's current
// framework, which keeps its network's settings under network.
func oldLayout(cfg map[string]any) bool {
	_, ok := cfg["network"]
	return !ok
}

// Paths Honeycomb sets itself in every bridge config.
var bridgeManaged = []string{
	"homeserver",
	"appservice.address", "appservice.hostname", "appservice.port", "appservice.id",
	"appservice.as_token", "appservice.hs_token", "appservice.public_address",
	"appservice.username_template", "appservice.bot.username", "appservice.bot.avatar",
	"appservice.database", "database",
	"provisioning.shared_secret", "provisioning.allow_matrix_auth",
	"double_puppet", "bridge.login_shared_secret_map", "bridge.double_puppet_server_map",
	"logging", "encryption.pickle_key", "encryption.msc4190",
}

// ParseBridge maps an old bridge's config onto the new version's example
// config. reg is the bridge's registration from the old Synapse.
func ParseBridge(typeID, note string, cfg, example map[string]any, reg Registration) Bridge {
	b := Bridge{Type: typeID, Registration: reg, Carried: map[string]any{}}
	if note != "" {
		b.Warnings = append(b.Warnings, note)
	}
	if typeID == "" {
		b.Blockers = append(b.Blockers, "Honeycomb can't tell which bridge this is.")
	}
	if typeID == "meta" {
		if mode := str(get(cfg, "network.mode")); mode != "" && mode != "facebook" && mode != "messenger" && mode != "facebook-tor" {
			b.Warnings = append(b.Warnings, fmt.Sprintf("This mautrix-meta bridge runs in %q mode. If it has Instagram logins, they need to be logged in again on a separate Instagram bridge.", mode))
		}
	}

	if slices.Contains(newerTypes, typeID) && cfg != nil && oldLayout(cfg) {
		what := "This is an older version of the bridge, from before mautrix rewrote it. Update it to the newest version on the old server first, then import it."
		if typeID == "discord" || typeID == "googlechat" {
			what = "Honeycomb can run this bridge but can't import it yet."
		}
		b.Blockers = append(b.Blockers, what+" Or leave it behind and add a new one on the Bridges page.")
		return b
	}

	tmpl := str(get(cfg, "appservice.username_template"))
	if tmpl == "" {
		tmpl = str(get(cfg, "bridge.username_template"))
	}
	if tmpl == "" && reg.Prefix != "" {
		tmpl = reg.Prefix + "{{.}}"
	}
	if !strings.Contains(tmpl, "{{.}}") {
		b.Blockers = append(b.Blockers, "the bridge's username_template is missing, so its ghosts' IDs can't be kept.")
	}
	if reg.Prefix != "" {
		if p, _, _ := strings.Cut(tmpl, "{{.}}"); p != reg.Prefix {
			b.Warnings = append(b.Warnings, fmt.Sprintf("the config's ghost prefix %q doesn't match the registration's %q; Honeycomb uses the registration's.", p, reg.Prefix))
			tmpl = reg.Prefix + "{{.}}"
		}
	}
	b.UsernameTemplate = tmpl
	b.BotUsername = str(get(cfg, "appservice.bot.username"))
	if b.BotUsername == "" {
		b.BotUsername = str(get(cfg, "appservice.bot_username"))
	}
	if b.BotUsername == "" {
		b.BotUsername = reg.Bot
	}
	if b.BotUsername == "" {
		b.Blockers = append(b.Blockers, "the bridge's bot username is missing.")
	}
	if av := str(get(cfg, "appservice.bot.avatar")); strings.HasPrefix(av, "mxc://") {
		b.BotAvatar = av
	}
	b.PickleKey = str(get(cfg, "encryption.pickle_key"))
	if b.PickleKey == "" {
		b.PickleKey = str(get(cfg, "bridge.encryption.pickle_key"))
	}

	dbType := str(get(cfg, "database.type"))
	uri := str(get(cfg, "database.uri"))
	if uri == "" {
		uri = str(get(cfg, "appservice.database.uri"))
		dbType = str(get(cfg, "appservice.database.type"))
	}
	switch {
	case strings.HasPrefix(dbType, "postgres") || strings.HasPrefix(uri, "postgres"):
		b.Database = postgresURI(uri)
	case strings.HasPrefix(dbType, "sqlite") || strings.HasPrefix(uri, "file:") || strings.HasSuffix(uri, ".db"):
		p := strings.TrimPrefix(uri, "file:")
		p, _, _ = strings.Cut(p, "?")
		b.Database = Database{Kind: "sqlite", Path: p}
		if !strings.HasPrefix(p, "/") {
			b.Database.Path = "/data/" + p
		}
		b.Warnings = append(b.Warnings, "The bridge uses SQLite. Honeycomb copies the file and keeps it on SQLite.")
	default:
		b.Blockers = append(b.Blockers, "the bridge's database isn't set in its config.")
	}

	if example != nil {
		b.carry(cfg, example)
	}
	return b
}

func postgresURI(uri string) Database {
	d := Database{Kind: "postgres", URI: uri, Port: 5432}
	if u, err := url.Parse(uri); err == nil {
		d.Host = u.Hostname()
		if p := u.Port(); p != "" {
			fmt.Sscan(p, &d.Port)
		}
		d.User = u.User.Username()
		d.Password, _ = u.User.Password()
		d.Name = strings.TrimPrefix(u.Path, "/")
	}
	return d
}

// carry keeps old settings that differ from the new version's defaults.
// Keys the new version doesn't have any more are listed as dropped.
func (b *Bridge) carry(cfg, example map[string]any) {
	var walk func(prefix string, old, ex map[string]any)
	walk = func(prefix string, old, ex map[string]any) {
		keys := make([]string, 0, len(old))
		for k := range old {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			if managed(p) {
				continue
			}
			ov := old[k]
			ev, ok := ex[k]
			if !ok {
				b.Dropped = append(b.Dropped, Note{p, "this bridge version doesn't have it"})
				continue
			}
			om, oIsMap := ov.(map[string]any)
			em, eIsMap := ev.(map[string]any)
			if oIsMap && eIsMap && !userKeyed(om, em) {
				walk(p, om, em)
				continue
			}
			if equal(ov, ev) {
				continue
			}
			setPath(b.Carried, p, ov)
			b.CarriedKeys = append(b.CarriedKeys, p)
		}
	}
	walk("", cfg, example)
}

// userKeyed reports whether a map is keyed by the user's own names (like
// bridge.permissions: "*", "example.com", "@you:example.com"), not by option
// names, so it's carried whole.
func userKeyed(old, ex map[string]any) bool {
	for _, m := range []map[string]any{old, ex} {
		for k := range m {
			if strings.ContainsAny(k, "*@.:") {
				return true
			}
		}
	}
	return false
}

func managed(p string) bool {
	for _, m := range bridgeManaged {
		if p == m || strings.HasPrefix(p, m+".") {
			return true
		}
	}
	return false
}

func get(m map[string]any, p string) any {
	cur := any(m)
	for _, k := range strings.Split(p, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func setPath(m map[string]any, p string, v any) {
	parts := strings.Split(p, ".")
	cur := m
	for _, k := range parts[:len(parts)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[k] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = v
}

func equal(a, b any) bool { return yamlx.Equal(a, b) }
