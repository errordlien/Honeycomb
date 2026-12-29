package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Chat is one conversation as an assistant sees it.
type Chat struct {
	ID      string `json:"chat_id" jsonschema:"pass this to the other tools"`
	Name    string `json:"name"`
	Network string `json:"network" jsonschema:"where the chat lives, such as WhatsApp, Signal or Matrix"`
	Direct  bool   `json:"direct" jsonschema:"true for a one-to-one chat"`
	Unread  bool   `json:"unread"`
	// Members includes the bridge's own bot in bridged chats.
	Members int      `json:"members"`
	Last    *Message `json:"last_message,omitempty"`

	preview *event.Event
	names   map[id.UserID]string
}

// Message is one message as an assistant sees it.
type Message struct {
	ID      string `json:"message_id"`
	Sender  string `json:"sender"`
	Mine    bool   `json:"from_me" jsonschema:"true when the user sent this themselves"`
	Time    string `json:"time"`
	Text    string `json:"text"`
	Kind    string `json:"kind,omitempty" jsonschema:"set for anything but plain text: image, video, audio, file, sticker, location, poll, unreadable"`
	ReplyTo string `json:"reply_to,omitempty" jsonschema:"the message_id this answers"`
	Edited  bool   `json:"edited,omitempty"`
}

// maxText keeps one huge message from filling an assistant's memory.
const maxText = 8000

type slidingRoom struct {
	Name   string `json:"name"`
	Heroes []struct {
		UserID string `json:"user_id"`
		Name   string `json:"displayname"`
	} `json:"heroes"`
	IsDM        bool           `json:"is_dm"`
	JoinedCount int            `json:"joined_count"`
	BumpStamp   int64          `json:"bump_stamp"`
	State       []*event.Event `json:"required_state"`
	Timeline    []*event.Event `json:"timeline"`
}

type receipt struct {
	Content map[id.EventID]map[string]map[id.UserID]struct{} `json:"content"`
}

// chats lists up to n chats, newest first, without opening messages.
func (a *account) chats(ctx context.Context, n int) ([]*Chat, error) {
	req := map[string]any{
		"lists": map[string]any{"chats": map[string]any{
			"ranges":         [][2]int{{0, n - 1}},
			"timeline_limit": 5,
			"required_state": [][2]string{{"m.bridge", "*"}, {"uk.half-shot.bridge", "*"}, {"m.room.member", "$LAZY"}},
			"filters":        map[string]any{"is_invite": false, "not_room_types": []string{"m.space"}},
		}},
		"extensions": map[string]any{"receipts": map[string]any{"enabled": true, "lists": []string{"*"}}},
	}
	var resp struct {
		Rooms      map[id.RoomID]*slidingRoom `json:"rooms"`
		Extensions struct {
			Receipts struct {
				Rooms map[id.RoomID]receipt `json:"rooms"`
			} `json:"receipts"`
		} `json:"extensions"`
	}
	// Sliding sync gives names, networks and the latest messages of the most
	// recent chats in one quick request, where the older /sync would send
	// every room.
	u := a.cli.BuildURLWithQuery(mautrix.ClientURLPath{"unstable", "org.matrix.simplified_msc3575", "sync"}, map[string]string{"timeout": "0"})
	if _, err := a.cli.MakeRequest(ctx, http.MethodPost, u, req, &resp); err != nil {
		return nil, err
	}
	type entry struct {
		chat  *Chat
		stamp int64
	}
	list := make([]entry, 0, len(resp.Rooms))
	for roomID, r := range resp.Rooms {
		c := &Chat{ID: roomID.String(), Name: r.title(), Network: "Matrix", Direct: r.IsDM, Members: r.JoinedCount, names: map[id.UserID]string{}}
		for _, evt := range r.State {
			switch evt.Type.Type {
			case "m.room.member":
				addName(c.names, evt)
			case "m.bridge", "uk.half-shot.bridge":
				if name := networkName(evt.Content.VeryRaw); name != "" {
					c.Network = name
				}
			}
		}
		for _, h := range r.Heroes {
			if h.Name != "" {
				c.names[id.UserID(h.UserID)] = h.Name
			}
		}
		for _, evt := range r.Timeline {
			prepare(evt, roomID)
			if isMessage(evt) && !isEdit(evt) && evt.Unsigned.RedactedBecause == nil {
				c.preview = evt
			}
		}
		c.Unread = unread(r.Timeline, resp.Extensions.Receipts.Rooms[roomID], a.cli.UserID)
		list = append(list, entry{c, r.BumpStamp})
	}
	slices.SortFunc(list, func(x, y entry) int {
		return cmp.Or(cmp.Compare(y.stamp, x.stamp), cmp.Compare(x.chat.ID, y.chat.ID))
	})
	out := make([]*Chat, len(list))
	for i, e := range list {
		out[i] = e.chat
	}
	return out, nil
}

// previews opens the latest message of each chat.
func (a *account) previews(ctx context.Context, chats []*Chat) {
	each(chats, 6, func(c *Chat) {
		if c.preview == nil {
			return
		}
		if m, ok := a.message(ctx, c.preview, c.names); ok {
			m.Text = shorten(m.Text, 300)
			c.Last = &m
		}
	})
}

// each runs fn over items, a few at a time.
func each[T any](items []T, workers int, fn func(T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, workers)
	for _, it := range items {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			fn(it)
		})
	}
	wg.Wait()
}

func (r *slidingRoom) title() string {
	if r.Name != "" {
		return r.Name
	}
	var names []string
	for _, h := range r.Heroes {
		names = append(names, cmp.Or(h.Name, localpart(id.UserID(h.UserID))))
	}
	if len(names) == 0 {
		return "Unnamed chat"
	}
	return strings.Join(names, ", ")
}

func networkName(raw json.RawMessage) string {
	var b struct {
		Protocol struct {
			ID   string `json:"id"`
			Name string `json:"displayname"`
		} `json:"protocol"`
	}
	_ = json.Unmarshal(raw, &b)
	return cmp.Or(b.Protocol.Name, b.Protocol.ID)
}

// unread looks for a message from someone else after the point the user has
// read up to, or after their own latest message.
func unread(timeline []*event.Event, r receipt, me id.UserID) bool {
	for _, evt := range slices.Backward(timeline) {
		for _, kind := range []string{"m.read", "m.read.private"} {
			if _, ok := r.Content[evt.ID][kind][me]; ok {
				return false
			}
		}
		if evt.Sender == me {
			return false
		}
		if isMessage(evt) {
			return true
		}
	}
	return false
}

var messageTypes = []event.Type{event.EventMessage, event.EventEncrypted, event.EventSticker,
	{Type: "m.poll.start", Class: event.MessageEventType}, {Type: "org.matrix.msc3381.poll.start", Class: event.MessageEventType}}

func isMessage(evt *event.Event) bool {
	return evt.StateKey == nil && slices.ContainsFunc(messageTypes, func(t event.Type) bool { return t.Type == evt.Type.Type })
}

// isEdit reports whether evt changes another message. Encrypted events say
// so in the clear.
func isEdit(evt *event.Event) bool {
	var c struct {
		RelatesTo struct {
			Type string `json:"rel_type"`
		} `json:"m.relates_to"`
	}
	return json.Unmarshal(evt.Content.VeryRaw, &c) == nil && c.RelatesTo.Type == string(event.RelReplace)
}

// prepare fills in what the server leaves out of events in lists.
func prepare(evt *event.Event, room id.RoomID) {
	evt.RoomID = room
	evt.Type.Class = event.MessageEventType
	if evt.StateKey != nil {
		evt.Type.Class = event.StateEventType
	}
	if evt.Content.Parsed == nil {
		_ = evt.Content.ParseRaw(evt.Type)
	}
}

func addName(names map[id.UserID]string, evt *event.Event) {
	if evt.StateKey == nil {
		return
	}
	var c struct {
		Name string `json:"displayname"`
	}
	if json.Unmarshal(evt.Content.VeryRaw, &c) == nil && c.Name != "" {
		names[id.UserID(*evt.StateKey)] = c.Name
	}
}

func localpart(u id.UserID) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(u.String(), "@"), ":")
	return name
}

// message turns an event into what an assistant reads. ok is false for
// things that aren't messages, such as edits, reactions and deletions.
func (a *account) message(ctx context.Context, evt *event.Event, names map[id.UserID]string) (m Message, ok bool) {
	if evt.Unsigned.RedactedBecause != nil || !isMessage(evt) || isEdit(evt) {
		return m, false
	}
	m = Message{
		ID:     evt.ID.String(),
		Sender: cmp.Or(names[evt.Sender], localpart(evt.Sender)),
		Mine:   evt.Sender == a.cli.UserID,
		Time:   time.UnixMilli(evt.Timestamp).Format(time.RFC3339),
	}
	edit := evt.Unsigned.Relations.GetLatestEdit()
	stale := "" // said after the text when a newer version can't be read
	if evt.Type == event.EventEncrypted {
		plain, err := a.decrypt(ctx, evt)
		if err != nil {
			m.Kind = "unreadable"
			m.Text = "This message is encrypted and its key isn't available here."
			if errors.Is(err, errEncryptedOff) {
				m.Text = "Encrypted. The user can allow encrypted chats under AI access on Honeycomb's My account page."
			} else if a.mach == nil {
				m.Text = "Encrypted, and it can't be opened: " + err.Error() + "."
			}
			return m, true
		}
		evt = plain
	}
	if edit != nil && edit.Sender == evt.Sender {
		prepare(edit, evt.RoomID)
		if edit.Type == event.EventEncrypted {
			if plain, err := a.decrypt(ctx, edit); err == nil {
				edit = plain
			} else {
				m.Edited = true
				stale = "\n[The sender changed this message later. The new version can't be read here.]"
			}
		}
		if c, isMsg := edit.Content.Parsed.(*event.MessageEventContent); isMsg && c.NewContent != nil {
			orig, _ := evt.Content.Parsed.(*event.MessageEventContent)
			if orig != nil && orig.RelatesTo != nil && orig.RelatesTo.InReplyTo != nil {
				m.ReplyTo = orig.RelatesTo.InReplyTo.EventID.String()
			}
			m.Edited = true
			m.Kind, m.Text = describe(c.NewContent)
			m.Text = shorten(m.Text, maxText)
			return m, true
		}
	}
	switch c := evt.Content.Parsed.(type) {
	case *event.MessageEventContent:
		if c.RelatesTo != nil {
			if c.RelatesTo.Type == event.RelReplace {
				return m, false // shown on the message it changes
			}
			if c.RelatesTo.InReplyTo != nil && !c.RelatesTo.IsFallingBack {
				m.ReplyTo = c.RelatesTo.InReplyTo.EventID.String()
				c.RemoveReplyFallback()
			}
		}
		m.Kind, m.Text = describe(c)
		if evt.Type == event.EventSticker {
			m.Kind = "sticker"
		}
	default:
		if !strings.Contains(evt.Type.Type, "poll.start") {
			return m, false
		}
		m.Kind, m.Text = "poll", pollText(evt.Content.VeryRaw)
	}
	m.Text = shorten(m.Text, maxText) + stale
	return m, true
}

func describe(c *event.MessageEventContent) (kind, text string) {
	text = c.Body
	switch c.MsgType {
	case event.MsgImage:
		kind = "image"
	case event.MsgVideo:
		kind = "video"
	case event.MsgAudio:
		kind = "audio"
	case event.MsgFile:
		kind = "file"
	case event.MsgLocation:
		kind = "location"
		text = strings.TrimSpace(text + " " + c.GeoURI)
	}
	return kind, text
}

func pollText(raw json.RawMessage) string {
	type words struct {
		Stable []struct {
			Body string `json:"body"`
		} `json:"m.text"`
		Old string `json:"org.matrix.msc1767.text"`
	}
	type poll struct {
		Question words   `json:"question"`
		Answers  []words `json:"answers"`
	}
	var c struct {
		Stable *poll `json:"m.poll"`
		Old    *poll `json:"org.matrix.msc3381.poll.start"`
	}
	_ = json.Unmarshal(raw, &c)
	p := cmp.Or(c.Stable, c.Old)
	if p == nil {
		return "Poll"
	}
	say := func(w words) string {
		if len(w.Stable) > 0 {
			return w.Stable[0].Body
		}
		return w.Old
	}
	var answers []string
	for _, w := range p.Answers {
		answers = append(answers, say(w))
	}
	return say(p.Question) + " (" + strings.Join(answers, " / ") + ")"
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "… (cut)"
	}
	return s
}

// history reads one page of messages, oldest first. next is the cursor for
// the page before it, or "" at the start of the chat.
func (a *account) history(ctx context.Context, room id.RoomID, before string, limit int) (msgs []Message, next string, err error) {
	filter := &mautrix.FilterPart{LazyLoadMembers: true, Types: messageTypes}
	resp, err := a.cli.Messages(ctx, room, before, "", mautrix.DirectionBackward, filter, limit)
	if err != nil {
		return nil, "", err
	}
	names := map[id.UserID]string{}
	for _, evt := range resp.State {
		addName(names, evt)
	}
	msgs = []Message{}
	for _, evt := range slices.Backward(resp.Chunk) {
		prepare(evt, room)
		if m, ok := a.message(ctx, evt, names); ok {
			msgs = append(msgs, m)
		}
	}
	return msgs, resp.End, nil
}

// Hit is a message found by a search.
type Hit struct {
	ChatID   string  `json:"chat_id"`
	ChatName string  `json:"chat_name,omitempty"`
	Message  Message `json:"message"`
}

// search looks for words in messages. Synapse can't search encrypted chats,
// so it reads back through them here, within limits of depth and time.
// complete is false when time ran out or a chat couldn't be read.
func (a *account) search(ctx context.Context, query, chatID string, limit int) (hits []Hit, scanned int, complete bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	const page = 100
	depth, chats := 1, []*Chat{{ID: chatID}}
	if chatID != "" {
		depth = 20
	} else if chats, err = a.chats(ctx, 50); err != nil {
		return nil, 0, false, err
	}
	words := strings.Fields(strings.ToLower(query))
	var mu sync.Mutex
	var firstErr error
	each(chats, 5, func(c *Chat) {
		cursor := ""
		for range depth {
			msgs, next, err := a.history(ctx, id.RoomID(c.ID), cursor, page)
			mu.Lock()
			if err != nil && firstErr == nil {
				firstErr = err
			}
			scanned += len(msgs)
			for _, m := range msgs {
				if m.Kind != "unreadable" && matches(m.Sender+" "+m.Text, words) {
					hits = append(hits, Hit{ChatID: c.ID, ChatName: c.Name, Message: m})
				}
			}
			mu.Unlock()
			if err != nil || next == "" {
				return
			}
			cursor = next
		}
	})
	if scanned == 0 && firstErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			firstErr = errors.New("the search took too long and found nothing yet; try again, or search one chat")
		}
		return nil, 0, false, firstErr
	}
	slices.SortFunc(hits, func(x, y Hit) int { return cmp.Compare(y.Message.Time, x.Message.Time) })
	return hits[:min(len(hits), limit)], scanned, firstErr == nil && ctx.Err() == nil, nil
}

func matches(text string, words []string) bool {
	text = strings.ToLower(text)
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}
