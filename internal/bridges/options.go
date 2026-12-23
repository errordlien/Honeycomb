package bridges

import (
	"fmt"
	"math"
	"strings"
)

// Option is one setting on a bridge's simple settings form. It edits a key
// in the bridge's config.yaml; saving goes through the same validate, apply
// and rollback path as the Advanced editor, and lands as an override.
type Option struct {
	Path    string   `json:"path"`
	Group   string   `json:"group"`
	Label   string   `json:"label"`
	Help    string   `json:"help,omitempty"`
	Kind    string   `json:"kind"` // bool, int, text, select
	Min     *int     `json:"min,omitempty"`
	Choices []Choice `json:"choices,omitempty"`
}

type Choice struct {
	Value any    `json:"value"`
	Label string `json:"label"`
}

func intp(n int) *int { return &n }

// Groups, in display order.
const (
	GroupHistory = "History"
	GroupChats   = "Chats"
	GroupPrivacy = "Privacy and encryption"
	GroupNetwork = "Network"
)

// commonOptions are the bridgev2 settings every mautrix bridge shares.
var commonOptions = []Option{
	{Path: "backfill.enabled", Group: GroupHistory, Kind: "bool",
		Label: "Bring in message history",
		Help:  "Copy existing messages into Matrix when a chat is first bridged, and fill gaps after downtime."},
	{Path: "backfill.max_initial_messages", Group: GroupHistory, Kind: "int", Min: intp(0),
		Label: "Messages per chat when it's first bridged",
		Help:  "How far back a new chat starts. Larger numbers take longer and use more storage."},
	{Path: "backfill.max_catchup_messages", Group: GroupHistory, Kind: "int", Min: intp(0),
		Label: "Messages to catch up after downtime",
		Help:  "Missed messages fetched per chat when the bridge reconnects."},
	{Path: "backfill.queue.enabled", Group: GroupHistory, Kind: "bool",
		Label: "Keep fetching older history in the background",
		Help:  "After the first batch, slowly pull in the rest of each chat's history. Not every network supports it."},

	{Path: "bridge.personal_filtering_spaces", Group: GroupChats, Kind: "bool",
		Label: "Group each account's chats in a space",
		Help:  "Nectar and other clients can then filter by network."},
	{Path: "network.displayname_template", Group: GroupChats, Kind: "text",
		Label: "Contact name format",
		Help:  "How bridged contacts are named in Matrix. It's a Go template; the default is shown in Advanced if you want to go back."},
	{Path: "matrix.delivery_receipts", Group: GroupChats, Kind: "bool",
		Label: "Delivery receipts",
		Help:  "Show a tick from the bridge bot when your message reaches the network."},
	{Path: "matrix.message_status_events", Group: GroupChats, Kind: "bool",
		Label: "Report failed sends",
		Help:  "Tell your client when a message couldn't be delivered, so it can show an error."},

	{Path: "encryption.default", Group: GroupPrivacy, Kind: "bool",
		Label: "Encrypt new bridged chats",
		Help:  "Chats are end-to-end encrypted between your devices and the bridge. Existing chats keep their setting."},
}

// telegramKeys are asked for when a Telegram bridge is added: it won't start
// with the placeholders in its example config.
var telegramKeys = []Option{
	{Path: "network.api_id", Group: GroupNetwork, Kind: "int", Min: intp(1),
		Label: "Telegram API ID",
		Help:  "The number under App api_id at my.telegram.org/apps."},
	{Path: "network.api_hash", Group: GroupNetwork, Kind: "text",
		Label: "Telegram API hash",
		Help:  "The long code under App api_hash on the same page."},
}

// networkOptions are each bridge's own settings, under network.* in its config.
var networkOptions = map[string][]Option{
	"whatsapp": {
		{Path: "network.history_sync.max_initial_conversations", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Chats to bring in at login",
			Help:  "-1 brings in every chat WhatsApp sends."},
		{Path: "network.history_sync.request_full_sync", Group: GroupHistory, Kind: "bool",
			Label: "Ask the phone for full history",
			Help:  "Request the full history (as WhatsApp desktop does) instead of the last few months. Only applies to new logins."},
		{Path: "network.call_start_notices", Group: GroupNetwork, Kind: "bool",
			Label: "Show a notice when a call starts",
			Help:  "Nectar uses these to ring and to redirect calls to the WhatsApp app."},
		{Path: "network.enable_status_broadcast", Group: GroupNetwork, Kind: "bool",
			Label: "Bridge status updates",
			Help:  "Put contacts' WhatsApp Status posts in a muted chat."},
		{Path: "network.url_previews", Group: GroupNetwork, Kind: "bool",
			Label: "Send link previews to WhatsApp",
			Help:  "Generate a preview when you send a link from Matrix."},
		{Path: "network.disable_view_once", Group: GroupPrivacy, Kind: "bool",
			Label: "Don't bridge view-once media",
			Help:  "View-once photos and videos stay on the phone instead of being saved in Matrix."},
	},
	"signal": {
		{Path: "network.use_contact_avatars", Group: GroupNetwork, Kind: "bool",
			Label: "Use your phone's contact photos",
			Help:  "Fall back to the photo saved in your contacts when someone has no Signal profile photo."},
		{Path: "network.sync_contacts_on_startup", Group: GroupNetwork, Kind: "bool",
			Label: "Sync contacts when the bridge starts"},
		{Path: "network.number_in_topic", Group: GroupNetwork, Kind: "bool",
			Label: "Show the phone number in chat topics"},
		{Path: "network.device_name", Group: GroupNetwork, Kind: "text",
			Label: "Linked device name",
			Help:  "What Signal on your phone lists under Linked devices."},
	},
	"gmessages": {
		{Path: "network.initial_chat_sync_count", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Recent chats to bring in at login"},
		{Path: "network.initial_archive_sync_count", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Archived chats to bring in at login"},
		{Path: "network.aggressive_reconnect", Group: GroupNetwork, Kind: "bool",
			Label: "Reconnect aggressively",
			Help:  "Reconnect as soon as the phone goes quiet. Can help with dropped connections, but uses more of the phone's battery."},
	},
	"meta": {
		{Path: "network.disable_view_once", Group: GroupPrivacy, Kind: "bool",
			Label: "Don't bridge view-once media"},
		{Path: "network.marketplace_space", Group: GroupChats, Kind: "bool",
			Label: "Put Marketplace chats in their own space"},
	},
	"instagram": {
		{Path: "network.disable_view_once", Group: GroupPrivacy, Kind: "bool",
			Label: "Don't bridge view-once media"},
	},
	"wechat": {
		{Path: "network.initial_chats", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Recent chats to bring in when it connects",
			Help:  "Other chats appear when their next message arrives. WeChat only gives a new login the messages from then on."},
		{Path: "network.official_accounts", Group: GroupChats, Kind: "bool",
			Label: "Bridge official accounts",
			Help:  "Companies and publishers. They mostly send articles and adverts."},
		{Path: "network.agent_wechat.computer_name", Group: GroupNetwork, Kind: "text",
			Label: "Computer name",
			Help:  "What WeChat on your phone calls this login. Only applies to new logins."},
	},
	"linkedin": {
		{Path: "network.sync.create_limit", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Chats to bring in at login"},
	},
	"telegram": append([]Option{
		{Path: "network.sync.create_limit", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Chats to bring in at login",
			Help:  "-1 brings in every chat."},
		{Path: "network.bridge_communities", Group: GroupChats, Kind: "bool",
			Label: "Bridge communities as spaces"},
		{Path: "network.contact_names", Group: GroupChats, Kind: "bool",
			Label: "Use the names in your Telegram contacts"},
		{Path: "network.disable_view_once", Group: GroupPrivacy, Kind: "bool",
			Label: "Don't bridge view-once media"},
	}, telegramKeys...),
	"slack": {
		{Path: "network.backfill.conversation_count", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Chats to bring in at login",
			Help:  "-1 brings in every chat Slack lists."},
		{Path: "network.dm_only", Group: GroupChats, Kind: "bool",
			Label: "Only bridge direct messages",
			Help:  "Leave channels out."},
		{Path: "network.mute_channels_by_default", Group: GroupChats, Kind: "bool",
			Label: "Mute channels when they're first bridged"},
	},
	"twitter": {
		{Path: "network.conversation_sync_limit", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Chats to bring in at login",
			Help:  "-1 brings in every chat."},
	},
	"gvoice": {
		{Path: "network.initial_thread_sync_count", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Chats to bring in at login",
			Help:  "-1 brings in every chat."},
	},
	"discord": {
		{Path: "bridge.startup_private_channel_create_limit", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Direct messages to bring in at login"},
		{Path: "bridge.backfill.forward_limits.initial.dm", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Messages per direct chat when it's first bridged"},
		{Path: "bridge.backfill.forward_limits.initial.channel", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Messages per channel when it's first bridged"},
		{Path: "bridge.backfill.forward_limits.missed.dm", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Direct messages to catch up after downtime",
			Help:  "-1 fetches everything that was missed."},
		{Path: "bridge.backfill.forward_limits.missed.channel", Group: GroupHistory, Kind: "int", Min: intp(-1),
			Label: "Channel messages to catch up after downtime",
			Help:  "-1 fetches everything that was missed."},
		{Path: "bridge.displayname_template", Group: GroupChats, Kind: "text",
			Label: "Contact name format"},
		{Path: "bridge.mute_channels_on_create", Group: GroupChats, Kind: "bool",
			Label: "Mute channels when they're first bridged"},
		{Path: "bridge.delivery_receipts", Group: GroupChats, Kind: "bool",
			Label: "Delivery receipts",
			Help:  "Show a tick from the bridge bot when your message reaches Discord."},
		{Path: "bridge.encryption.default", Group: GroupPrivacy, Kind: "bool",
			Label: "Encrypt new bridged chats"},
		{Path: "bridge.forbid_dming_strangers", Group: GroupNetwork, Kind: "bool",
			Label: "Don't message people who aren't your friends",
			Help:  "Discord treats that as suspicious, so leave this on unless you need it."},
	},
	"googlechat": {
		{Path: "bridge.initial_chat_sync", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Chats to bring in at login"},
		{Path: "bridge.backfill.initial_nonthread_limit", Group: GroupHistory, Kind: "int", Min: intp(0),
			Label: "Messages per chat when it's first bridged"},
		{Path: "bridge.displayname_template", Group: GroupChats, Kind: "text",
			Label: "Contact name format"},
		{Path: "bridge.delivery_receipts", Group: GroupChats, Kind: "bool",
			Label: "Delivery receipts",
			Help:  "Show a tick from the bridge bot when your message reaches Google Chat."},
	},
}

// Options lists the form settings for a bridge type. Callers drop the ones
// a given config doesn't have, so the list can run ahead of bridge versions.
func Options(typeID string) []Option {
	return append(append([]Option{}, commonOptions...), networkOptions[typeID]...)
}

// CheckSetup makes sure every setting the bridge can't start without is there.
func CheckSetup(t Type, values map[string]any) error {
	for _, o := range t.Setup {
		v, ok := values[o.Path]
		if !ok || v == nil || v == "" {
			return fmt.Errorf("%s needs its %s", t.Title, o.Label)
		}
		if _, err := coerce(o, v); err != nil {
			return err
		}
	}
	return nil
}

// lookupOption finds an option by path.
func lookupOption(typeID, path string) (Option, bool) {
	for _, o := range Options(typeID) {
		if o.Path == path {
			return o, true
		}
	}
	return Option{}, false
}

// OptionValues reads each option's current value from a config, leaving out
// options this bridge version doesn't have.
func OptionValues(typeID string, cfg map[string]any) ([]Option, map[string]any) {
	var opts []Option
	values := map[string]any{}
	for _, o := range Options(typeID) {
		if v, ok := getPath(cfg, o.Path); ok {
			opts = append(opts, o)
			values[o.Path] = v
		}
	}
	return opts, values
}

// SetOptions writes form values into a config. Only known options that the
// config already has can be set, and values must match the option's kind.
func SetOptions(typeID string, cfg map[string]any, values map[string]any) ([]string, error) {
	var changed []string
	for path, raw := range values {
		o, ok := lookupOption(typeID, path)
		if !ok {
			return nil, fmt.Errorf("%s isn't a setting on this form", path)
		}
		if _, ok := getPath(cfg, path); !ok {
			return nil, fmt.Errorf("this version of the bridge has no %s", path)
		}
		v, err := coerce(o, raw)
		if err != nil {
			return nil, err
		}
		setPath(cfg, path, v)
		changed = append(changed, o.Label)
	}
	return changed, nil
}

func coerce(o Option, raw any) (any, error) {
	switch o.Kind {
	case "bool":
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("%s must be on or off", o.Label)
		}
		return b, nil
	case "int":
		f, ok := raw.(float64) // JSON numbers
		if !ok {
			if n, isInt := raw.(int); isInt {
				f, ok = float64(n), true
			}
		}
		if !ok || f != math.Trunc(f) || math.Abs(f) > 1e9 {
			return nil, fmt.Errorf("%s must be a whole number", o.Label)
		}
		if o.Min != nil && int(f) < *o.Min {
			return nil, fmt.Errorf("%s can't be less than %d", o.Label, *o.Min)
		}
		return int(f), nil
	case "text":
		s, ok := raw.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%s can't be empty", o.Label)
		}
		if len(s) > 500 || strings.ContainsAny(s, "\n\r") {
			return nil, fmt.Errorf("%s must be one line", o.Label)
		}
		return strings.TrimSpace(s), nil
	}
	return nil, fmt.Errorf("unknown option kind %q", o.Kind)
}
