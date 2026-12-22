package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidate(t *testing.T) {
	s := Defaults()
	if s.Validate() == nil {
		t.Fatal("empty server name should fail")
	}
	s.ServerName, s.PublicBaseURL = "tuparker.com", "https://matrix.tuparker.com/"
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	s.PublicBaseURL = "http://matrix.tuparker.com/"
	if s.Validate() == nil {
		t.Error("plain http public address should fail")
	}
	s.PublicBaseURL = "https://matrix.tuparker.com/"
	s.ServerName = "localhost"
	if s.Validate() == nil {
		t.Error("a server name without a dot should fail")
	}
}

func TestDelegated(t *testing.T) {
	s := Settings{ServerName: "tuparker.com", PublicBaseURL: "https://matrix.tuparker.com/"}
	if !s.Delegated() {
		t.Error("matrix. subdomain is delegated")
	}
	s.PublicBaseURL = "https://TUPARKER.com/"
	if s.Delegated() {
		t.Error("same host is not delegated")
	}
}

func TestStorePersistsAndKeepsSecrets(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := st.Get().Secrets.MacaroonKey
	if _, err := st.Update(func(s *Settings) error { s.ServerName = "tuparker.com"; return nil }); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "honeycomb.yaml"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings file should be private: %v %v", info, err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Get().ServerName != "tuparker.com" || again.Get().Secrets.MacaroonKey != first {
		t.Fatal("settings or secrets not persisted")
	}
}

func TestULID(t *testing.T) {
	a, b := NewULID(), NewULID()
	if !IsULID(a) || !IsULID(b) || a == b {
		t.Fatalf("bad ULIDs %q %q", a, b)
	}
	if IsULID("not-a-ulid") || IsULID("8ZZZZZZZZZZZZZZZZZZZZZZZZZ") {
		t.Error("accepted a bad ULID")
	}
}

func TestProviderValidate(t *testing.T) {
	p := Provider{ID: NewULID(), Name: "Authentik", Issuer: "https://auth.tuparker.com/application/o/matrix/",
		ClientID: "abc", ClientSecret: "s", AuthMethod: "client_secret_basic", Scope: "openid profile email", UsernameClaim: "preferred_username"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	p.Scope = "profile"
	if p.Validate() == nil {
		t.Error("scope without openid accepted")
	}
	p.Scope, p.ClientSecret = "openid", ""
	if p.Validate() == nil {
		t.Error("missing secret accepted")
	}
	p.AuthMethod = "none"
	if err := p.Validate(); err != nil {
		t.Errorf("public client refused: %v", err)
	}
}

func TestCallsValidate(t *testing.T) {
	s := Defaults()
	s.ServerName, s.PublicBaseURL = "example.com", "https://matrix.example.com/"
	s.Calls.Enabled = true
	if err := s.Validate(); err == nil {
		t.Error("calls on without an address")
	}
	s.Calls.PublicURL = "https://rtc.example.com/"
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Calls.LiveKitURL() != "wss://rtc.example.com" || s.Calls.AuthServiceURL() != "https://rtc.example.com/livekit/jwt" {
		t.Errorf("urls = %s %s", s.Calls.LiveKitURL(), s.Calls.AuthServiceURL())
	}
	s.Calls.NodeIP = "nope"
	if err := s.Validate(); err == nil {
		t.Error("bad node IP accepted")
	}
	s.Calls.NodeIP, s.Calls.TCPPort = "", 7880
	if err := s.Validate(); err == nil {
		t.Error("media port clashing with the LiveKit host port accepted")
	}
}
