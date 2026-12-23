// Package images holds the pinned upstream image of every service Honeycomb
// runs. The versions are in docker-compose.yml, where Dependabot can raise
// them; CI then tests the update before it's merged.
package images

import (
	_ "embed"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed docker-compose.yml
var file []byte

var pinned = parse(file)

func parse(data []byte) map[string]string {
	var f struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		panic("internal/images/docker-compose.yml: " + err.Error())
	}
	out := map[string]string{}
	for name, svc := range f.Services {
		out[name] = svc.Image
	}
	return out
}

// Get returns a service's pinned image. The names are fixed at build time, so
// a missing one is a mistake in the file and stops Honeycomb from starting.
func Get(service string) string {
	image := pinned[service]
	if image == "" {
		panic("internal/images/docker-compose.yml has no image for " + service)
	}
	return image
}

// Version is the version in an image's tag, like v26.12 for
// mautrix/meta:ig-v26.12. An image named by digest has no version, so it's
// "build" and the start of the digest.
func Version(image string) string {
	if _, digest, ok := strings.Cut(image, "@sha256:"); ok {
		return "build " + digest[:min(len(digest), 8)]
	}
	_, tag, _ := strings.Cut(image[strings.LastIndex(image, "/")+1:], ":")
	return strings.TrimPrefix(tag, "ig-")
}
