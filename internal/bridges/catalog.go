// Package bridges knows the bridges Honeycomb can run: which image
// and binary each uses, how its config is generated, and how to talk to its
// provisioning API for logins.
package bridges

import (
	"fmt"
	"regexp"

	"github.com/errordlien/honeycomb/internal/images"
)

// Type describes one kind of bridge.
type Type struct {
	// ID is the catalogue key, e.g. "whatsapp".
	ID string `json:"id"`
	// Title is what the UI shows, e.g. "WhatsApp".
	Title string `json:"title"`
	// Image is the upstream version this Honeycomb was tested with. Bridges
	// run it or a newer one.
	Image string `json:"image"`
	// Binary is the command that starts the bridge inside the image.
	Binary string `json:"-"`
	// Framework is what the bridge is built on, which decides its config
	// layout and login API.
	Framework Framework `json:"-"`
	// Example is where the image keeps the example config, for frameworks
	// that can't print it.
	Example string `json:"-"`
	// Releases says how the bridge's versions are numbered.
	Releases Releases `json:"-"`
	// Setup are settings the bridge can't start without.
	Setup []Option `json:"setup,omitempty"`
	// Version is shown in the UI.
	Version string `json:"version"`
	// LoginHint explains the login in one sentence.
	LoginHint string `json:"loginHint"`
	// Note is a caveat the UI shows, if any.
	Note string `json:"note,omitempty"`
	// Retired says why nobody can add this bridge any more. Ones already
	// added keep running, and the UI shows them this.
	Retired string `json:"retired,omitempty"`
}

// Catalog lists every bridge Honeycomb supports, in display order.
var Catalog = []Type{
	{
		ID: "whatsapp", Title: "WhatsApp",
		Image: images.Get("bridge-whatsapp"), Binary: "/usr/bin/mautrix-whatsapp",
		LoginHint: "Scan a QR code from WhatsApp on your phone (Linked devices), or pair with a code.",
	},
	{
		ID: "signal", Title: "Signal",
		Image: images.Get("bridge-signal"), Binary: "/usr/bin/mautrix-signal",
		LoginHint: "Scan a QR code from Signal on your phone (Linked devices).",
	},
	{
		ID: "gmessages", Title: "Google Messages",
		Image: images.Get("bridge-gmessages"), Binary: "/usr/bin/mautrix-gmessages",
		LoginHint: "Pair with Google Messages on your phone (Device pairing), by QR code or Google account.",
		Note:      "Google sometimes asks for a security check during the Google account login. If it does, pair by QR code instead, or use mautrix-manager.",
	},
	{
		ID: "meta", Title: "Messenger",
		Image: images.Get("bridge-meta"), Binary: "/usr/bin/mautrix-meta",
		LoginHint: "Paste cookies from a signed-in messenger.com or facebook.com browser session.",
	},
	{
		ID: "instagram", Title: "Instagram",
		// The published ig- images hold the Instagram bridge under mautrix-meta's name.
		Image: images.Get("bridge-instagram"), Binary: "/usr/bin/mautrix-meta",
		LoginHint: "Paste cookies from a signed-in instagram.com browser session.",
		Note:      "Instagram needs this bridge, not mautrix-meta in Instagram mode: Meta switched off the old API in August 2026.",
	},
	{
		ID: "linkedin", Title: "LinkedIn",
		Image: images.Get("bridge-linkedin"), Binary: "/usr/bin/mautrix-linkedin",
		LoginHint: "Paste cookies from a signed-in linkedin.com session in Chrome (other browsers' cookies are rejected).",
		Note:      "LinkedIn ends bridge sessions without warning. When the login shows as disconnected, log in again.",
	},
	{
		ID: "telegram", Title: "Telegram",
		Image: images.Get("bridge-telegram"), Binary: "/usr/bin/mautrix-telegram",
		LoginHint: "Log in with your phone number and the code Telegram sends to your other devices, or scan a QR code (Settings, Devices, Link Desktop Device).",
		Note:      "Needs your own API ID and hash, free from my.telegram.org/apps. Telegram sometimes bans brand-new accounts that use other apps; established ones are fine.",
		Setup:     telegramKeys,
	},
	{
		ID: "discord", Title: "Discord",
		Image: images.Get("bridge-discord"), Binary: "/usr/bin/mautrix-discord",
		Framework: OldGo, Example: "/opt/mautrix-discord/example-config.yaml", Releases: Numbered,
		LoginHint: "Paste a request from a signed-in discord.com browser session, or use a bot token.",
		Note:      "Direct messages come across by themselves. To add a Discord server, send the bridge bot the word guilds. Discord's rules don't allow other apps on a personal account, so there's some risk of a ban.",
	},
	{
		ID: "slack", Title: "Slack",
		Image: images.Get("bridge-slack"), Binary: "/usr/bin/mautrix-slack",
		LoginHint: "Log in with a token and cookie from a signed-in Slack browser session, or as a Slack app.",
	},
	{
		ID: "twitter", Title: "X (Twitter)",
		Image: images.Get("bridge-twitter"), Binary: "/usr/bin/mautrix-twitter",
		LoginHint: "Paste cookies from a signed-in x.com browser session. Direct messages only.",
	},
	{
		ID: "gvoice", Title: "Google Voice",
		Image: images.Get("bridge-gvoice"), Binary: "/usr/bin/mautrix-gvoice",
		LoginHint: "Paste cookies from a signed-in voice.google.com session in a private Firefox window.",
		Note:      "Google Voice doesn't offer numbers in Australia. With a personal account you can only receive: sending needs a program that isn't in mautrix's image. Workspace accounts can send.",
	},
	{
		ID: "googlechat", Title: "Google Chat",
		Image: images.Get("bridge-googlechat"), Binary: "python3 -m mautrix_googlechat",
		Framework: OldPython, Example: "/opt/mautrix-googlechat/example-config.yaml", Releases: Numbered,
		LoginHint: "Paste cookies from a signed-in chat.google.com session in a private Firefox window, then close the window.",
		Note:      "mautrix hasn't released a new version since July 2024, so expect rough edges. Its chats aren't encrypted on your server.",
	},
	{
		ID: "bluesky", Title: "Bluesky",
		Image: images.Get("bridge-bluesky"), Binary: "/usr/bin/mautrix-bluesky",
		LoginHint: "Log in with your handle and an app password (Settings, Privacy and security, App passwords). Direct messages only.",
	},
	{
		ID: "zulip", Title: "Zulip",
		Image: images.Get("bridge-zulip"), Binary: "/usr/bin/mautrix-zulip",
		LoginHint: "Log in with your Zulip address, email and API key (Personal settings, Account & privacy).",
	},
	{
		ID: "irc", Title: "IRC",
		Image: images.Get("bridge-irc"), Binary: "/usr/bin/mautrix-irc", Releases: Unreleased,
		LoginHint: "Pick a network and a nickname. Libera.Chat, OFTC, IRCnet and Ergo are set up; add others under networks in Advanced.",
		Note:      "Early days: mautrix hasn't made a first release, so this runs its newest build.",
	},
	{
		ID: "wechat", Title: "WeChat",
		// Honeycomb's own bridge: mautrix has none for WeChat.
		Image: images.Get("bridge-wechat"), Binary: "/usr/bin/honeycomb-wechat", Releases: Numbered,
		LoginHint: "Scan a QR code with WeChat on your phone (+, then Scan). It counts as your WeChat computer, so it can sign out WeChat on your desktop.",
		Retired:   "The project it signs in with has stopped, after reports of WeChat restricting accounts. Sign out and remove this bridge.",
	},
}

func init() {
	for i := range Catalog {
		Catalog[i].Version = images.Version(Catalog[i].Image)
	}
}

// Lookup returns the catalogue entry for a type ID.
func Lookup(id string) (Type, bool) {
	for _, t := range Catalog {
		if t.ID == id {
			return t, true
		}
	}
	return Type{}, false
}

var instanceRe = regexp.MustCompile(`^[a-z][a-z0-9]{1,23}$`)

// reserved names are taken by Honeycomb's own services and routes.
var reserved = map[string]bool{"synapse": true, "postgres": true, "honeycomb": true, "mas": true, "sygnal": true, "swarm": true, "doublepuppet": true}

// ValidateInstanceID checks a bridge instance name. It becomes part of the
// container name, appservice ID, database name and bot user ID.
func ValidateInstanceID(id string) error {
	if !instanceRe.MatchString(id) {
		return fmt.Errorf("instance name %q must be 2 to 24 lowercase letters or digits, starting with a letter", id)
	}
	if reserved[id] {
		return fmt.Errorf("%q is reserved", id)
	}
	return nil
}

// SuggestInstanceID returns the type ID, or type ID plus a number when that
// is taken, e.g. whatsapp, whatsapp2.
func SuggestInstanceID(typeID string, taken map[string]bool) string {
	if !taken[typeID] {
		return typeID
	}
	for n := 2; ; n++ {
		id := fmt.Sprintf("%s%d", typeID, n)
		if !taken[id] {
			return id
		}
	}
}
