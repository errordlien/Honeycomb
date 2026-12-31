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

func TestAIValidate(t *testing.T) {
	base := Settings{ServerName: "example.com", PublicBaseURL: "https://matrix.example.com/"}
	base.Auth.PublicURL = "https://auth.example.com/"
	for u, ok := range map[string]bool{
		"https://ai.example.com/": true, "https://AI.example.com": true,
		"": false, "http://ai.example.com/": false, "https://ai.example.com:8443/": false, "https://ai.example.com/chats": true,
		"https://matrix.example.com/ai/": true, "https://matrix.example.com/api/ai": true, "https://matrix.example.com//ai": false, "https://matrix.example.com/a%20b": false, "https://matrix.example.com/.well-known/x": false,
		"https://matrix.example.com/_matrix/ai": false, "https://matrix.example.com/_honeycomb": false, "https://matrix.example.com/ai#x": false, "https://auth.example.com/ai": false, "https://example.com/ai": false,
		"https://ai.example.com./": false, "https://ai_x.example.com/": false, "https://[::1]/": false, "https://example.com/": false, "https://Matrix.example.com/": false, "https://auth.example.com/": false,
	} {
		s := base
		s.AI = AI{Enabled: true, PublicURL: u}
		if errs := s.validateAI(); (len(errs) == 0) != ok {
			t.Errorf("%q: %v", u, errs)
		}
	}
}

func TestAIAddress(t *testing.T) {
	s := Settings{ServerName: "matrix.example.com", PublicBaseURL: "https://matrix.example.com/", AI: AI{Enabled: true, PublicURL: "https://Matrix.example.com/ai/"}}
	if errs := s.validateAI(); len(errs) != 0 || !s.AIShared() {
		t.Error("the server name can be the Matrix address too", errs)
	}
	if got := s.AI.MCPURL(); got != "https://matrix.example.com/ai/mcp" {
		t.Error(got)
	}
	if got := s.AI.MetadataURL(); got != "https://matrix.example.com/.well-known/oauth-protected-resource/ai/mcp" {
		t.Error(got)
	}
}

func TestNeedsDoublePuppet(t *testing.T) {
	var s Settings
	if s.NeedsDoublePuppet() {
		t.Error("nothing needs it")
	}
	s.AI.PublicURL = "https://ai.example.com/"
	if !s.NeedsDoublePuppet() {
		t.Error("AI access signs in through it before MAS")
	}
	s.Auth.Enabled = true
	if s.NeedsDoublePuppet() {
		t.Error("MAS issues AI sessions itself")
	}
}

func TestHostAddress(t *testing.T) {
	for up, want := range map[string]string{
		"": "", "192.168.1.10": "192.168.1.10", "tower.local:8008": "tower.local", "[fd00::1]:8008": "fd00::1", "honeycomb-synapse:8008": "",
	} {
		if got, _, err := (Proxy{Upstream: up}).HostAddress(); err != nil || got != want {
			t.Errorf("%q = %q, %v", up, got, err)
		}
	}
	for _, up := range []string{"192.168.1.10:0", "a b", "10.0.0.1:x", "10.0.0.1;}", "https://matrix.example.com/x"} {
		if _, _, err := (Proxy{Upstream: up}).HostAddress(); err == nil {
			t.Errorf("%q accepted", up)
		}
	}
}
