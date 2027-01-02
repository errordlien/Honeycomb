package render

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestSwarm(t *testing.T) {
	s := *settings.Defaults()
	s.ServerName, s.PublicBaseURL = "example.com", "https://matrix.example.com/"
	if len(AppserviceFiles(s)) != 0 {
		t.Error("registered while it's off")
	}
	s.Swarm.Enabled, s.Swarm.Secrets = true, settings.NewSwarmSecrets()
	if files := AppserviceFiles(s); !slices.Contains(files, any("/data/appservices/swarm.yaml")) {
		t.Errorf("appservice files = %v", files)
	}
	ns := SwarmRegistration(s)["namespaces"].(map[string]any)["users"].([]any)[0].(map[string]any)
	re := regexp.MustCompile("^" + ns["regex"].(string) + "$")
	if ns["exclusive"] != true || !re.MatchString("@swarm:example.com") || re.MatchString("@swarm:exampleXcom") || re.MatchString("@errol:example.com") {
		t.Errorf("namespace = %v", ns)
	}

	s.Swarm.Image = "ghcr.io/errordlien/swarm:0.1.6"
	if sender := SwarmRegistration(s)["sender_localpart"].(string); sender == s.Swarm.Bot || len(sender) != 30 || sender != SwarmSender(s) {
		t.Errorf("sender = %q", sender)
	}
	for image, own := range map[string]bool{"ghcr.io/errordlien/swarm:0.1.1": true, "ghcr.io/errordlien/swarm:0.1.6": false, "ghcr.io/errordlien/swarm:0.1.10": false, "honeycomb-swarm:test": false} {
		s := s
		s.Swarm.Image = image
		if (SwarmSender(s) == s.Swarm.Bot) != own {
			t.Errorf("%s: sender = %q", image, SwarmSender(s))
		}
	}

	env := strings.Join(SwarmEnv(s, "Australia/Brisbane"), "\n")
	if strings.Contains(env, "HOME_NETWORK") || strings.Contains(env, "MAS_URL") || strings.Contains(env, "PUSH_URL") || !strings.Contains(env, "TZ=Australia/Brisbane") {
		t.Errorf("env = %s", env)
	}
	s.Swarm.HomeNetwork, s.Auth.Enabled, s.Push.Enabled = true, true, true
	env = strings.Join(SwarmEnv(s, ""), "\n")
	if !strings.Contains(env, "SWARM_HOME_NETWORK=1") || !strings.Contains(env, "SWARM_MAS_URL=http://honeycomb-mas:8080/") || !strings.Contains(env, "SWARM_PUSH_URL=http://honeycomb-sygnal:5000") || strings.Contains(env, "TZ=") {
		t.Errorf("env = %s", env)
	}
}
