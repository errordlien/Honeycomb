package stack

import (
	"slices"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestBackupDue(t *testing.T) {
	loc := time.FixedZone("AEST", 10*3600)
	at := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 5, 0, 0, loc) } // 20 Dec 2026 is a Sunday
	b := settings.Backup{Schedule: "daily", Hour: 3, Keep: 7}
	if BackupDue(b, at(21, 2)) {
		t.Error("due before the hour")
	}
	if !BackupDue(b, at(21, 3)) {
		t.Error("not due at the hour with no backup yet")
	}
	b.LastRun = at(21, 3).Format(time.RFC3339)
	if BackupDue(b, at(21, 15)) {
		t.Error("due twice on one day")
	}
	if !BackupDue(b, at(22, 3)) {
		t.Error("not due the next day")
	}
	b.LastError = "disk full"
	if BackupDue(b, at(21, 3).Add(30*time.Minute)) {
		t.Error("retried within the hour after a failure")
	}
	if !BackupDue(b, at(21, 4).Add(10*time.Minute)) {
		t.Error("not retried an hour after a failure")
	}
	w := settings.Backup{Schedule: "weekly", Hour: 3, Keep: 4}
	if BackupDue(b, at(22, 9)) {
		t.Error("due outside the window")
	}
	late := settings.Backup{Schedule: "daily", Hour: 22, Keep: 7}
	if !BackupDue(late, at(22, 23)) || BackupDue(late, at(23, 2)) {
		t.Error("window across midnight")
	}
	late.LastRun = at(22, 22).Format(time.RFC3339)
	if BackupDue(late, at(23, 1)) {
		t.Error("ran twice in one slot across midnight")
	}
	if BackupDue(w, at(21, 4)) || !BackupDue(w, at(20, 4)) {
		t.Error("weekly backups should run on Sundays only")
	}
	if BackupDue(settings.Backup{Schedule: "off"}, at(21, 4)) {
		t.Error("off is due")
	}
}

func TestParseBackupList(t *testing.T) {
	out := `B honeycomb-20261221-030500 2048 {"time":"2026-12-21T03:05:00+10:00","version":"v1","serverName":"example.com","databases":["synapse"],"media":false}
noise
B honeycomb-20261222-030500 4096 {"time":"2026-12-22T03:05:00+10:00","version":"v1","serverName":"example.com","databases":["synapse","bridge_whatsapp"],"media":true}
B ../etc 1 {}
`
	l := parseBackupList(out)
	if len(l) != 2 || l[0].Name != "honeycomb-20261222-030500" || l[0].Bytes != 4096*1024 || !l[0].Media || len(l[0].Databases) != 2 {
		t.Fatalf("%+v", l)
	}
}

func TestUpdatesDontPushOutBackups(t *testing.T) {
	list := []BackupInfo{
		{Name: "u5", Reason: "before updating"}, {Name: "u4", Reason: "before changing irc's version"},
		{Name: "f2", Reason: "scheduled"}, {Name: "u3", Reason: "before updating"},
		{Name: "u2", Reason: "before updating"}, {Name: "f1", Reason: "by hand"}, {Name: "f0", Reason: "scheduled"},
	}
	if got := oldBackups(list, 2); !slices.Equal(got, []string{"u2", "f0"}) {
		t.Errorf("deletes %v", got)
	}
}
