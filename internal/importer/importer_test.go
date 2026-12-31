package importer

import (
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/yamlx"
)

func parse(t *testing.T, y string) map[string]any {
	t.Helper()
	m, err := yamlx.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestParseSynapse(t *testing.T) {
	cfg := parse(t, `
server_name: example.com
public_baseurl: https://matrix.example.com/
macaroon_secret_key: mac
form_secret: form
registration_shared_secret: reg
enable_registration: false
max_upload_size: 200M
url_preview_enabled: true
presence: {enabled: false}
database:
  name: psycopg2
  args: {user: synapse, password: pw, dbname: synapse, host: synapse-db}
media_store_path: /data/media_store
signing_key_path: /data/example.com.signing.key
app_service_config_files: [/data/whatsapp-registration.yaml, appservices/signal.yaml]
oidc_providers: [{idp_id: authentik, issuer: https://auth.example.com/}]
redis: {enabled: true}
send_federation: false
email: {smtp_host: mail, template_dir: /data/templates}
listeners: [{port: 8008}]
`)
	s := ParseSynapse(cfg, "/data/homeserver.yaml")
	if s.ServerName != "example.com" || s.MacaroonKey != "mac" || s.MaxUploadMB != 200 || s.Presence || !s.URLPreviews || !s.Federation {
		t.Fatalf("settings wrong: %+v", s)
	}
	if s.Database.Kind != "postgres" || s.Database.Host != "synapse-db" || s.Database.Port != 5432 || s.Database.Name != "synapse" {
		t.Fatalf("database wrong: %+v", s.Database)
	}
	if s.AppserviceFiles[1] != "/data/appservices/signal.yaml" {
		t.Fatalf("relative path not resolved: %v", s.AppserviceFiles)
	}
	if _, ok := s.Carried["oidc_providers"]; !ok {
		t.Fatal("oidc_providers not carried")
	}
	if _, ok := s.Carried["redis"]; ok {
		t.Fatal("redis carried")
	}
	if _, ok := s.Carried["listeners"]; ok {
		t.Fatal("listeners carried")
	}
	joined := strings.Join(s.Warnings, "\n")
	if !strings.Contains(joined, "workers") || !strings.Contains(joined, "/data/templates") {
		t.Fatalf("warnings missing: %s", joined)
	}
	if len(s.Blockers) != 0 {
		t.Fatal(s.Blockers)
	}
}

func TestParseSynapseSQLiteAndMAS(t *testing.T) {
	s := ParseSynapse(parse(t, `
server_name: example.com
database: {name: sqlite3, args: {database: homeserver.db}}
matrix_authentication_service: {enabled: true}
`), "/data/homeserver.yaml")
	if s.Database.Kind != "sqlite" || s.Database.Path != "/data/homeserver.db" {
		t.Fatalf("%+v", s.Database)
	}
	if len(s.Blockers) != 1 {
		t.Fatalf("MAS should block: %v", s.Blockers)
	}
	if s.SigningKeyPath != "/data/example.com.signing.key" || s.MediaPath != "/data/media_store" {
		t.Fatalf("defaults wrong: %q %q", s.SigningKeyPath, s.MediaPath)
	}
}

func TestParseSynapseOldMASLeftovers(t *testing.T) {
	s := ParseSynapse(parse(t, `
server_name: example.com
matrix_authentication_service: {enabled: false, secret: x}
experimental_features: {msc3861: {enabled: false}, msc3266_enabled: true}
`), "/data/homeserver.yaml")
	exp, _ := s.Carried["experimental_features"].(map[string]any)
	if s.Carried["matrix_authentication_service"] != nil || exp["msc3861"] != nil || exp["msc3266_enabled"] != true || len(s.Blockers) != 0 {
		t.Fatalf("%v %v", s.Carried, s.Blockers)
	}
}

func TestParseRegistration(t *testing.T) {
	r, err := ParseRegistration(parse(t, `
id: whatsapp
url: http://mautrix-whatsapp:29318
as_token: a
hs_token: h
sender_localpart: xyz
namespaces:
  users:
    - {regex: '^@whatsappbot:example\.com$', exclusive: true}
    - {regex: '^@whatsapp_.*:example\.com$', exclusive: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Bot != "whatsappbot" || r.Prefix != "whatsapp_" || r.Host() != "mautrix-whatsapp" {
		t.Fatalf("%+v", r)
	}
}

func TestParseBridge(t *testing.T) {
	example := parse(t, `
homeserver: {address: http://example.localhost:8008, domain: example.com}
appservice: {id: whatsapp, username_template: "whatsapp_{{.}}", bot: {username: whatsappbot, displayname: WhatsApp bridge bot}}
database: {type: postgres, uri: postgres://x}
bridge:
  personal_filtering_spaces: true
  permissions: {"*": relay, "example.com": user, "@admin:example.com": admin}
network: {os_name: Mautrix-WhatsApp bridge, history_sync: {max_initial_conversations: -1}}
encryption: {allow: false, pickle_key: generate}
`)
	cfg := parse(t, `
homeserver: {address: http://synapse:8008, domain: example.com}
appservice: {id: whatsapp, username_template: "wa_{{.}}", bot: {username: wabot, displayname: My WA}}
database: {type: postgres, uri: "postgres://wa:secret@db:5433/whatsapp?sslmode=disable"}
bridge:
  personal_filtering_spaces: true
  permissions: {"*": relay, "@me:example.com": admin}
  some_removed_option: 1
network: {os_name: Mautrix-WhatsApp bridge, history_sync: {max_initial_conversations: 50}}
encryption: {allow: true, pickle_key: oldpickle}
`)
	reg := Registration{ID: "whatsapp", Bot: "wabot", Prefix: "wa_"}
	typ, _ := DetectType("dock.mau.dev/mautrix/whatsapp:v0.12.0", cfg, reg)
	b := ParseBridge(typ, "", cfg, example, reg)
	if b.Type != "whatsapp" || b.UsernameTemplate != "wa_{{.}}" || b.BotUsername != "wabot" || b.PickleKey != "oldpickle" {
		t.Fatalf("%+v", b)
	}
	if b.Database.Host != "db" || b.Database.Port != 5433 || b.Database.Name != "whatsapp" || b.Database.User != "wa" {
		t.Fatalf("%+v", b.Database)
	}
	want := map[string]bool{"appservice.bot.displayname": true, "bridge.permissions": true, "network.history_sync.max_initial_conversations": true, "encryption.allow": true}
	for _, k := range b.CarriedKeys {
		if !want[k] {
			t.Errorf("unexpected carried key %s", k)
		}
		delete(want, k)
	}
	if len(want) > 0 {
		t.Errorf("missing carried keys %v", want)
	}
	if len(b.Dropped) != 1 || b.Dropped[0].Key != "bridge.some_removed_option" {
		t.Errorf("dropped: %v", b.Dropped)
	}
	if len(b.Blockers) != 0 {
		t.Error(b.Blockers)
	}
}

func TestDetectInstagramMode(t *testing.T) {
	cfg := parse(t, `network: {mode: instagram}`)
	typ, note := DetectType("dock.mau.dev/mautrix/meta:v0.5.0", cfg, Registration{})
	if typ != "instagram" || note == "" {
		t.Fatalf("%s %q", typ, note)
	}
	typ, _ = DetectType("dock.mau.dev/mautrix/meta:v0.5.0", parse(t, `network: {mode: messenger}`), Registration{})
	if typ != "meta" {
		t.Fatal(typ)
	}
}
