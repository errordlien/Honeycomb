// Package bridges knows the mautrix bridges Honeycomb can run: which image
// and binary each uses, how its config is generated, and how to talk to its
// provisioning API for logins.
package bridges

import (
	"fmt"
	"regexp"
)

// Type describes one kind of bridge.
type Type struct {
	// ID is the catalogue key, e.g. "whatsapp".
	ID string `json:"id"`
	// Title is what the UI shows, e.g. "WhatsApp".
	Title string `json:"title"`
	// Image is the pinned upstream image. Honeycomb only moves it after testing.
	Image string `json:"image"`
	// Binary is the bridge executable inside the image.
	Binary string `json:"-"`
	// Version is shown in the UI.
	Version string `json:"version"`
	// LoginHint explains the login in one sentence.
	LoginHint string `json:"loginHint"`
	// Note is a caveat the UI shows, if any.
	Note string `json:"note,omitempty"`
}

const registry = "dock.mau.dev/mautrix/"

// Catalog lists every bridge Honeycomb supports, in display order.
var Catalog = []Type{
	{
		ID: "whatsapp", Title: "WhatsApp", Version: "v26.12",
		Image: registry + "whatsapp:v26.12", Binary: "/usr/bin/mautrix-whatsapp",
		LoginHint: "Scan a QR code from WhatsApp on your phone (Linked devices), or pair with a code.",
	},
	{
		ID: "signal", Title: "Signal", Version: "v26.12",
		Image: registry + "signal:v26.12", Binary: "/usr/bin/mautrix-signal",
		LoginHint: "Scan a QR code from Signal on your phone (Linked devices).",
	},
	{
		ID: "gmessages", Title: "Google Messages", Version: "v26.12",
		Image: registry + "gmessages:v26.12", Binary: "/usr/bin/mautrix-gmessages",
		LoginHint: "Pair with Google Messages on your phone (Device pairing), by QR code or Google account.",
		Note:      "Google sometimes asks for a security check during the Google account login. If it does, pair by QR code instead, or use mautrix-manager.",
	},
	{
		ID: "meta", Title: "Messenger", Version: "v26.12",
		Image: registry + "meta:v26.12", Binary: "/usr/bin/mautrix-meta",
		LoginHint: "Paste cookies from a signed-in messenger.com or facebook.com browser session.",
	},
	{
		ID: "instagram", Title: "Instagram", Version: "v26.12",
		Image: registry + "meta:ig-v26.12", Binary: "/usr/bin/mautrix-instagram",
		LoginHint: "Paste cookies from a signed-in instagram.com browser session.",
		Note:      "Instagram needs this bridge, not mautrix-meta in Instagram mode: Meta switched off the old API in August 2026.",
	},
	{
		ID: "linkedin", Title: "LinkedIn", Version: "v26.11",
		Image: registry + "linkedin:v26.11", Binary: "/usr/bin/mautrix-linkedin",
		LoginHint: "Paste cookies from a signed-in linkedin.com session in Chrome (other browsers' cookies are rejected).",
		Note:      "LinkedIn ends bridge sessions without warning. When the login shows as disconnected, log in again.",
	},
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
var reserved = map[string]bool{"synapse": true, "postgres": true, "honeycomb": true, "mas": true, "sygnal": true, "doublepuppet": true}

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
