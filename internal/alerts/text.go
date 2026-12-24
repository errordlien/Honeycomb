package alerts

import (
	"strings"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

// forgetsLogins reports whether the bridge drops an account that the network
// signed out, instead of keeping it marked as signed out.
func forgetsLogins(b settings.Bridge) bool {
	t, ok := bridges.Lookup(b.Type)
	return ok && t.Framework != bridges.BridgeV2
}

// content is the message: words for any Matrix app, and the details for
// Nectar, which turns them into a notification with a sign-in button.
func (a alert) content() map[string]any {
	who := a.title
	if a.name != "" {
		who += " (" + a.name + ")"
	}
	var body string
	switch a.problem {
	case OK:
		body = who + " is working again."
	case SignedOut:
		body = who + " signed you out. New messages won't arrive until you sign in again: in Nectar, open Settings, then Bridges."
	case NeedsAction:
		body = who + " needs you to check something in its own app. New messages may not arrive until you do."
	case Stopped:
		body = "The " + who + " bridge has stopped on your server. New messages won't arrive until it's running again. Whoever runs the server can look at its logs in Honeycomb."
	case Disconnected:
		body = who + " has been disconnected for a while. It keeps trying, but new messages won't arrive until it's back."
	}
	reason := clean(a.message)
	if reason != "" && a.problem != OK {
		body += "\n\nWhat the bridge said: " + reason
	}
	details := map[string]any{
		"version": 1, "bridge": a.bridge, "title": a.title, "login": a.login, "account": a.name, "problem": names[a.problem],
	}
	if reason != "" {
		details["reason"] = reason
	}
	return map[string]any{"msgtype": "m.text", "body": body, ContentKey: details}
}

// clean makes one short line of a bridge's message.
func clean(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:199]) + "…"
	}
	return s
}
