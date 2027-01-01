package watch

import (
	"strings"

	"github.com/errordlien/honeycomb/internal/alerts"
)

// was says what was wrong with a bridge, after "It".
func was(c condition) string {
	switch c {
	case unhealthy:
		return "it stopped answering"
	case crashing:
		return "it keeps crashing"
	case stopped:
		return "it was stopped"
	case missing:
		return "its container is gone"
	case starting:
		return "it didn't finish starting"
	}
	return "it stopped working"
}

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

func memory(oom bool) string {
	if oom {
		return "It ran out of memory."
	}
	return ""
}

func space(s string) string {
	if s != "" {
		s = " " + s
	}
	return s
}

// content is the message for the admin. Nectar knows the details of one that
// needs something done, and of the news that it's over. It shows the others as
// the plain messages they are.
func (n notice) content() map[string]any {
	name := "The " + n.Title + " bridge"
	var body, problem string
	switch n.Kind {
	case "restarted":
		body = name + " stopped working, so Honeycomb restarted it. It's running again." + space(n.Reason)
	case "crashed":
		body = name + " crashed and started again by itself." + space(n.Reason) + " If this keeps happening, look at its logs in Honeycomb."
	case "recovered":
		problem = "connected"
		body = name + " is working again."
	default:
		problem = "stopped"
		body = name + " isn't working. " + n.Reason + " New messages won't arrive until it's fixed.\n\n" +
			"In Honeycomb, open Monitor to read its logs or rebuild it. Rebuilding keeps its sign-ins and chats."
	}
	c := map[string]any{"msgtype": "m.text", "body": body}
	if problem != "" {
		c[alerts.ContentKey] = map[string]any{
			"version": 1, "bridge": n.Bridge, "title": n.Title, "login": "", "account": "", "problem": problem, "reason": n.Reason,
		}
	}
	return c
}
