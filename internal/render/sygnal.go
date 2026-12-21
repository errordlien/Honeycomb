package render

import (
	"fmt"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Sygnal paths and names. Honeycomb mounts <data>/sygnal at /data.
const (
	SygnalContainer  = "honeycomb-sygnal"
	SygnalConfigPath = "/data/sygnal.yaml"
	SygnalKeyPath    = "/data/service_account.json"
	SygnalKeyFile    = "service_account.json"
	SygnalPort       = 5000
)

// SygnalURL is where Honeycomb reaches Sygnal on the Docker network.
func SygnalURL() string { return fmt.Sprintf("http://%s:%d", SygnalContainer, SygnalPort) }

// SygnalBase is the Sygnal config Honeycomb generates before Advanced
// overrides. The log block is required: without a dictConfig version
// Sygnal crashes at start.
func SygnalBase(s settings.Settings) map[string]any {
	return map[string]any{
		"log": map[string]any{
			"setup": map[string]any{
				"version": 1,
				"formatters": map[string]any{
					"normal": map[string]any{"format": "%(asctime)s [%(process)d] %(levelname)-5s %(name)s %(message)s"},
				},
				"handlers": map[string]any{
					"stdout": map[string]any{"class": "logging.StreamHandler", "formatter": "normal", "stream": "ext://sys.stdout"},
				},
				"root":                     map[string]any{"handlers": []any{"stdout"}, "level": "INFO"},
				"disable_existing_loggers": false,
			},
			"access": map[string]any{"x_forwarded_for": true},
		},
		"http": map[string]any{
			"bind_addresses": []any{"0.0.0.0"},
			"port":           SygnalPort,
		},
		"apps": map[string]any{
			s.Push.AppID: map[string]any{
				"type":                 "gcm",
				"api_version":          "v1",
				"project_id":           s.Push.ProjectID,
				"service_account_file": SygnalKeyPath,
			},
		},
	}
}

// SygnalHeader goes at the top of the generated Sygnal config.
const SygnalHeader = `# Managed by Honeycomb. Edit this in Honeycomb's Advanced view, where changes
# are rolled back if Sygnal doesn't come back healthy. The Firebase key is
# uploaded on the Push page and stays in service_account.json next to this file.
`
