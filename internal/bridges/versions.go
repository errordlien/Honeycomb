package bridges

import (
	"regexp"
	"strings"
)

// Releases is how a bridge's versions are numbered.
type Releases int

const (
	// Dated versions are the year and month: v26.12, or v26.12.1 for a fix.
	Dated Releases = iota
	// Numbered versions are the older v0.7.7 kind. A bridge that moves on to
	// dated ones has been rewritten and needs new code here, so those don't
	// count as its versions.
	Numbered
	// Unreleased bridges only have builds, named by digest.
	Unreleased
)

// The registry also holds every commit's image, and dated versions a second
// time as v0.2612.0. Neither matches.
var (
	datedRe    = regexp.MustCompile(`^v\d{2}\.\d{2}(\.\d+)?$`)
	numberedRe = regexp.MustCompile(`^v0\.\d{1,2}\.\d+$`)
	digestRe   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Repo is the image without its version.
func (t Type) Repo() string { return t.Image[:strings.LastIndex(t.Image, ":")] }

// TagPrefix is what comes before the version in the bridge's image tags:
// ig- for Instagram, which shares a repository with Messenger.
func (t Type) TagPrefix() string {
	if strings.HasPrefix(t.Image[len(t.Repo())+1:], "ig-") {
		return "ig-"
	}
	return ""
}

// ImageFor returns the image for a version, which is what VersionID returns.
// ok is false if it doesn't look like one of this bridge's versions.
func (t Type) ImageFor(version string) (image string, ok bool) {
	switch t.Releases {
	case Unreleased:
		return t.Repo() + "@" + version, digestRe.MatchString(version)
	case Numbered:
		ok = numberedRe.MatchString(version)
	default:
		ok = datedRe.MatchString(version)
	}
	return t.Repo() + ":" + t.TagPrefix() + version, ok
}

// VersionID is the version of one of the bridge's own images: a release like
// v26.12, or a digest. It's empty for any other image.
func (t Type) VersionID(image string) string {
	rest, ok := strings.CutPrefix(image, t.Repo())
	if !ok || rest == "" {
		return ""
	}
	id := strings.TrimPrefix(rest[1:], t.TagPrefix())
	if want, ok := t.ImageFor(id); !ok || want != image {
		return ""
	}
	return id
}
