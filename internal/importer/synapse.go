// Package importer reads the config of an existing Synapse server and its
// bridges and works out how each setting carries over into Honeycomb. It
// only looks at parsed YAML; copying files and databases is the stack's job.
package importer

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Note is one line of the dry run: a key and what happens to it.
type Note struct {
	Key  string `json:"key"`
	What string `json:"what"`
}

// Database is where an old service keeps its data.
type Database struct {
	// Kind is "postgres" or "sqlite".
	Kind string `json:"kind"`
	// Postgres connection.
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"-"`
	Name     string `json:"name,omitempty"`
	// URI is the full connection string when the service gave one (bridges).
	URI string `json:"-"`
	// Path is the SQLite file, as the old container saw it.
	Path string `json:"path,omitempty"`
}

// Synapse is what Honeycomb takes from an old homeserver.yaml.
type Synapse struct {
	ServerName    string `json:"serverName"`
	PublicBaseURL string `json:"publicBaseUrl"`

	MacaroonKey        string `json:"-"`
	FormSecret         string `json:"-"`
	RegistrationSecret string `json:"-"`

	OpenRegistration bool   `json:"openRegistration"`
	RequireToken     bool   `json:"requireToken"`
	MaxUploadMB      int    `json:"maxUploadMb"`
	Presence         bool   `json:"presence"`
	URLPreviews      bool   `json:"urlPreviews"`
	Federation       bool   `json:"federation"`
	AdminContact     string `json:"adminContact,omitempty"`
	ScheduledSend    bool   `json:"scheduledSend"`

	Database Database `json:"database"`
	// Paths as the old container saw them.
	MediaPath       string   `json:"mediaPath"`
	SigningKeyPath  string   `json:"signingKeyPath"`
	AppserviceFiles []string `json:"appserviceFiles"`

	// Carried are the keys that go into the Advanced view as they were.
	Carried map[string]any `json:"-"`
	// CarriedKeys, Replaced and Dropped are for the dry run.
	CarriedKeys []string `json:"carried"`
	Replaced    []Note   `json:"replaced"`
	Dropped     []Note   `json:"dropped"`
	// Blockers stop the import; Warnings don't.
	Blockers []string `json:"blockers"`
	Warnings []string `json:"warnings"`
}

// Keys Honeycomb writes itself. The old values are read into settings, or
// replaced because Honeycomb's containers are laid out differently.
var replacedKeys = map[string]string{
	"listeners":                   "Honeycomb's own listener on port 8008",
	"database":                    "Honeycomb's PostgreSQL (your data is copied into it)",
	"log_config":                  "logs go to the container log",
	"media_store_path":            "Honeycomb's media folder (your files are copied into it)",
	"signing_key_path":            "Honeycomb's copy of your signing key",
	"pid_file":                    "Honeycomb's container layout",
	"report_stats":                "off",
	"app_service_config_files":    "the bridges Honeycomb imports and runs",
	"suppress_key_server_warning": "Honeycomb's default",
	"serve_server_wellknown":      "Honeycomb serves .well-known itself",
	"server_name":                 "kept exactly",
	"public_baseurl":              "kept",
	"macaroon_secret_key":         "kept",
	"form_secret":                 "kept",
	"registration_shared_secret":  "kept",
	"enable_registration":         "the sign-up setting",
	"registration_requires_token": "the sign-up setting",
	"enable_registration_without_verification": "the sign-up setting",
	"max_upload_size":                          "the upload limit setting",
	"presence":                                 "the presence setting",
	"url_preview_enabled":                      "the link preview setting",
	"url_preview_ip_range_blacklist":           "Honeycomb's safe default list",
	"federation_domain_whitelist":              "the federation setting",
	"max_event_delay_duration":                 "the scheduled messages setting",
	"admin_contact":                            "the admin contact setting",
}

// Keys that only make sense on the old machine or with workers.
var droppedKeys = map[string]string{
	"tls_certificate_path":                   "your reverse proxy handles TLS",
	"tls_private_key_path":                   "your reverse proxy handles TLS",
	"no_tls":                                 "your reverse proxy handles TLS",
	"web_client_location":                    "points at the old machine",
	"registration_shared_secret_path":        "Honeycomb keeps its own secret",
	"macaroon_secret_key_path":               "Honeycomb keeps its own secret",
	"form_secret_path":                       "Honeycomb keeps its own secret",
	"redis":                                  "Honeycomb runs Synapse as one process, without workers",
	"instance_map":                           "Honeycomb runs Synapse as one process, without workers",
	"stream_writers":                         "Honeycomb runs Synapse as one process, without workers",
	"outbound_federation_restricted_to":      "Honeycomb runs Synapse as one process, without workers",
	"send_federation":                        "Honeycomb runs Synapse as one process, without workers",
	"federation_sender_instances":            "Honeycomb runs Synapse as one process, without workers",
	"start_pushers":                          "Honeycomb runs Synapse as one process, without workers",
	"pusher_instances":                       "Honeycomb runs Synapse as one process, without workers",
	"notify_appservices_from_worker":         "Honeycomb runs Synapse as one process, without workers",
	"update_user_directory_from_worker":      "Honeycomb runs Synapse as one process, without workers",
	"media_instance_running_background_jobs": "Honeycomb runs Synapse as one process, without workers",
	"run_background_tasks_on":                "Honeycomb runs Synapse as one process, without workers",
	"enable_media_repo":                      "Honeycomb runs Synapse as one process, without workers",
	"worker_replication_secret":              "Honeycomb runs Synapse as one process, without workers",
	"media_storage_providers":                "storage provider modules aren't installed in Honeycomb's Synapse; only the local media folder is copied",
	"modules":                                "Python modules aren't installed in Honeycomb's Synapse",
	"password_providers":                     "Python modules aren't installed in Honeycomb's Synapse",
	"metrics_flags":                          "metrics aren't exposed",
	"enable_metrics":                         "metrics aren't exposed",
	"opentracing":                            "tracing isn't set up",
}

// ParseSynapse maps an old homeserver.yaml. configPath is where the old
// container read it from, for resolving relative paths.
func ParseSynapse(cfg map[string]any, configPath string) Synapse {
	out := Synapse{Carried: map[string]any{}, Federation: true, MaxUploadMB: 50, URLPreviews: false}
	dir := path.Dir(configPath)
	resolve := func(p string) string {
		if p == "" || path.IsAbs(p) {
			return p
		}
		return path.Join(dir, p)
	}

	out.ServerName = str(cfg["server_name"])
	if out.ServerName == "" {
		out.Blockers = append(out.Blockers, "homeserver.yaml has no server_name.")
	}
	out.PublicBaseURL = str(cfg["public_baseurl"])
	if out.PublicBaseURL == "" && out.ServerName != "" {
		out.PublicBaseURL = "https://" + out.ServerName + "/"
		out.Warnings = append(out.Warnings, "public_baseurl isn't set; Honeycomb will use "+out.PublicBaseURL+". Change it in Settings if clients use another address.")
	}
	out.MacaroonKey = str(cfg["macaroon_secret_key"])
	out.FormSecret = str(cfg["form_secret"])
	out.RegistrationSecret = str(cfg["registration_shared_secret"])

	out.OpenRegistration = truthy(cfg["enable_registration"])
	out.RequireToken = truthy(cfg["registration_requires_token"])
	if v, ok := cfg["max_upload_size"]; ok {
		if mb, err := sizeMB(v); err == nil {
			out.MaxUploadMB = mb
		} else {
			out.Warnings = append(out.Warnings, fmt.Sprintf("max_upload_size %v isn't a size Honeycomb understands; it will be 50M.", v))
		}
	}
	out.Presence = true
	if p, ok := cfg["presence"].(map[string]any); ok {
		if v, ok := p["enabled"]; ok {
			out.Presence = truthy(v)
		}
	}
	out.URLPreviews = truthy(cfg["url_preview_enabled"])
	if wl, ok := cfg["federation_domain_whitelist"].([]any); ok {
		if len(wl) == 0 {
			out.Federation = false
		} else {
			// A real allow-list is kept as written.
			out.Carried["federation_domain_whitelist"] = wl
		}
	}
	out.AdminContact = str(cfg["admin_contact"])
	_, out.ScheduledSend = cfg["max_event_delay_duration"]

	// Database.
	if db, ok := cfg["database"].(map[string]any); ok {
		args, _ := db["args"].(map[string]any)
		switch str(db["name"]) {
		case "psycopg2", "psycopg":
			out.Database = Database{
				Kind:     "postgres",
				Host:     str(args["host"]),
				Port:     intOr(args["port"], 5432),
				User:     str(args["user"]),
				Password: str(args["password"]),
				Name:     str(args["dbname"]),
			}
			if out.Database.Name == "" {
				out.Database.Name = str(args["database"])
			}
			if out.Database.Host == "" {
				out.Database.Host = "localhost"
			}
			if out.Database.Name == "" {
				out.Database.Name = out.Database.User
			}
		case "sqlite3":
			out.Database = Database{Kind: "sqlite", Path: resolve(str(args["database"]))}
		default:
			out.Blockers = append(out.Blockers, fmt.Sprintf("Synapse uses a database Honeycomb doesn't know (%q).", str(db["name"])))
		}
	} else {
		out.Database = Database{Kind: "sqlite", Path: resolve("homeserver.db")}
	}
	if out.Database.Kind == "sqlite" {
		out.Warnings = append(out.Warnings, "Synapse uses SQLite. Honeycomb moves it to PostgreSQL with Synapse's own synapse_port_db tool.")
	}

	out.MediaPath = resolve(str(cfg["media_store_path"]))
	if out.MediaPath == "" {
		out.MediaPath = resolve("media_store")
	}
	out.SigningKeyPath = resolve(str(cfg["signing_key_path"]))
	if out.SigningKeyPath == "" && out.ServerName != "" {
		out.SigningKeyPath = resolve(out.ServerName + ".signing.key")
	}
	for _, f := range list(cfg["app_service_config_files"]) {
		out.AppserviceFiles = append(out.AppserviceFiles, resolve(str(f)))
	}

	// Sign-in already handled by MAS isn't something Honeycomb can take over yet.
	if mas, ok := cfg["matrix_authentication_service"].(map[string]any); ok && truthy(mas["enabled"]) {
		out.Blockers = append(out.Blockers, "This server already signs in through Matrix Authentication Service. Importing a MAS setup isn't supported yet.")
	}
	if exp, ok := cfg["experimental_features"].(map[string]any); ok {
		if m, ok := exp["msc3861"].(map[string]any); ok && truthy(m["enabled"]) {
			out.Blockers = append(out.Blockers, "This server already signs in through Matrix Authentication Service (msc3861). Importing a MAS setup isn't supported yet.")
		}
	}
	if str(cfg["worker_app"]) != "" {
		out.Blockers = append(out.Blockers, "This is a worker's config, not the main homeserver.yaml.")
	}

	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	workers := false
	for _, k := range keys {
		v := cfg[k]
		if what, ok := replacedKeys[k]; ok {
			if k == "federation_domain_whitelist" && out.Carried[k] != nil {
				continue
			}
			out.Replaced = append(out.Replaced, Note{k, what})
			continue
		}
		if what, ok := droppedKeys[k]; ok {
			if r, isMap := v.(map[string]any); k == "redis" && isMap && !truthy(r["enabled"]) {
				out.Dropped = append(out.Dropped, Note{k, "not enabled"})
				continue
			}
			if strings.Contains(what, "workers") {
				workers = true
			}
			out.Dropped = append(out.Dropped, Note{k, what})
			continue
		}
		if k == "oidc_providers" || k == "saml2_config" || k == "cas_config" {
			out.Warnings = append(out.Warnings, "Single sign-on ("+k+") is carried over as it is, so people keep signing in the same way. OpenID Connect providers are filled in on the Sign-in page, for when you move sign-in to MAS.")
		}
		if p := pathLike(v); p != "" {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s points at %s on the old server. It's carried over as it is; check that the file exists for Honeycomb's Synapse, or change it in the Advanced view.", k, p))
		}
		out.Carried[k] = v
	}
	if workers {
		out.Warnings = append(out.Warnings, "The old server used workers. Honeycomb runs Synapse as a single process, which is fine for a home server; the worker settings are left out.")
	}
	// Leftovers of MAS that's turned off: they'd get in the way of Honeycomb's
	// own, and current Synapse refuses any msc3861 section.
	delete(out.Carried, "matrix_authentication_service")
	if exp, ok := out.Carried["experimental_features"].(map[string]any); ok {
		delete(exp, "msc3861")
		if len(exp) == 0 {
			delete(out.Carried, "experimental_features")
		}
	}
	for k := range out.Carried {
		out.CarriedKeys = append(out.CarriedKeys, k)
	}
	sort.Strings(out.CarriedKeys)
	return out
}

// pathLike returns the first absolute file path in v that isn't a URL.
func pathLike(v any) string {
	switch t := v.(type) {
	case string:
		if strings.HasPrefix(t, "/") && !strings.Contains(t, " ") && strings.Count(t, "/") > 1 {
			return t
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if strings.HasSuffix(k, "_path") || strings.HasSuffix(k, "_dir") || strings.HasSuffix(k, "_directory") || k == "path" {
				if p := pathLike(t[k]); p != "" {
					return p
				}
			}
			if _, isMap := t[k].(map[string]any); isMap {
				if p := pathLike(t[k]); p != "" {
					return p
				}
			}
			if l, isList := t[k].([]any); isList {
				for _, e := range l {
					if _, isMap := e.(map[string]any); isMap {
						if p := pathLike(e); p != "" {
							return p
						}
					}
				}
			}
		}
	case []any:
		for _, e := range t {
			if p := pathLike(e); p != "" {
				return p
			}
		}
	}
	return ""
}

var sizeRe = regexp.MustCompile(`^(\d+)\s*([KMGkmg]?)[Bb]?$`)

func sizeMB(v any) (int, error) {
	switch t := v.(type) {
	case int:
		return max(1, t/(1<<20)), nil
	case string:
		m := sizeRe.FindStringSubmatch(strings.TrimSpace(t))
		if m == nil {
			return 0, fmt.Errorf("bad size")
		}
		n, _ := strconv.Atoi(m[1])
		switch strings.ToUpper(m[2]) {
		case "K":
			return max(1, n/1024), nil
		case "", "M":
			if m[2] == "" {
				return max(1, n/(1<<20)), nil
			}
			return n, nil
		case "G":
			return n * 1024, nil
		}
	}
	return 0, fmt.Errorf("bad size")
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "yes" || t == "on"
	}
	return false
}

func intOr(v any, def int) int {
	switch t := v.(type) {
	case int:
		return t
	case string:
		if n, err := strconv.Atoi(t); err == nil {
			return n
		}
	}
	return def
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}
