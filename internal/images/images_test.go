package images

import (
	"regexp"
	"testing"
)

func TestEveryImageHasAVersion(t *testing.T) {
	version := regexp.MustCompile(`^v?\d+(\.\d+)*(-alpine|-[0-9a-f]{9})?$`)
	for name, image := range pinned {
		if name == "bridge-irc" {
			continue // no releases yet; it runs by digest
		}
		if v := Version(image); !version.MatchString(v) {
			t.Errorf("%s: %s isn't pinned to a version", name, image)
		}
	}
}

func TestVersion(t *testing.T) {
	for image, want := range map[string]string{
		"dock.mau.dev/mautrix/meta:ig-v26.12":              "v26.12",
		"registry:5000/lk-jwt-service:0.11.0":              "0.11.0",
		"registry:5000/lk-jwt-service":                     "",
		"dock.mau.dev/mautrix/irc:latest":                  "latest",
		"dock.mau.dev/mautrix/irc@sha256:0123456789abcdef": "build 01234567",
	} {
		if got := Version(image); got != want {
			t.Errorf("%s: %q, want %q", image, got, want)
		}
	}
}
