// Package audit keeps a permanent record of who changed what: admin actions,
// people's own changes, sign-ins, and messages an assistant sent for someone.
// It says that something happened, never what a message, password or key was.
package audit

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// Entry is one line of the file.
type Entry struct {
	Time time.Time `json:"time"`
	// Who is a Matrix ID, "admin" for the admin password, "honeycomb" for
	// what runs by itself, or "" for a visitor who isn't signed in.
	Who string `json:"who,omitempty"`
	// From is the address the request came from.
	From   string `json:"from,omitempty"`
	Action string `json:"action"`
	// On is what the action was about, such as a service, user or chat.
	On     string `json:"on,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Job ties a request to the entry for how its job ended.
	Job    string `json:"job,omitempty"`
	Result string `json:"result"`
}

// Results.
const (
	OK      = "ok"
	Started = "started"
	Failed  = "failed"
	Refused = "refused"
)

// Log appends entries to a file. A nil Log drops them.
type Log struct {
	path string
	mu   sync.Mutex

	limitMu sync.Mutex
	counts  map[string]*count
}

// count is how many entries somebody caused since an hour began.
type count struct {
	since time.Time
	n     int
}

func New(path string) *Log { return &Log{path: path, counts: map[string]*count{}} }

// maxField keeps what a request made up from filling the file.
const maxField = 300

func short(s string) string {
	if len(s) > maxField {
		return strings.ToValidUTF8(s[:maxField], "") + "…"
	}
	return s
}

// Add writes e to the disk before it returns. It never stops the action
// itself: if the file can't be written, the container's log says so.
func (l *Log) Add(e Entry) {
	if l == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Time = e.Time.UTC().Truncate(time.Millisecond)
	e.Who, e.On, e.Detail = short(e.Who), short(e.On), short(e.Detail)
	line, err := json.Marshal(e)
	if err == nil {
		err = l.append(append(line, '\n'))
	}
	if err != nil {
		log.Printf("Couldn't write to the audit log: %v (%s by %q: %s)", err, e.Action, e.Who, e.Result)
	}
}

// perHour is plenty for what a person does by hand.
const perHour = 100

// AddLimited is Add for what anyone with an account can do, so that nobody
// fills the disk by repeating it. The entry where it stops says so.
func (l *Log) AddLimited(e Entry) {
	if l == nil {
		return
	}
	now := time.Now()
	l.limitMu.Lock()
	// Each kind of thing by itself, so nobody hides one behind a hundred of another.
	of := e.Who + "\n" + e.Action
	c := l.counts[of]
	if c == nil || now.Sub(c.since) >= time.Hour {
		c = &count{since: now}
		l.counts[of] = c
	}
	c.n++
	n := c.n
	l.limitMu.Unlock()
	if n == perHour {
		e.Detail = strings.TrimSpace(e.Detail + " (more of this from them this hour isn't recorded)")
	}
	if n <= perHour {
		l.Add(e)
	}
}

// append opens the file each time, because restoring a backup replaces it.
func (l *Log) append(line []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	// A power cut can leave half a line. Don't glue the next one to it.
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	if _, err := f.Write(line); err != nil {
		return err
	}
	return f.Sync()
}
