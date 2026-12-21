package bridges

import "embed"

//go:embed avatars/*.png
var avatars embed.FS

// Avatar returns Honeycomb's bot avatar for a bridge type (PNG), or nil.
// Honeycomb uploads it to the local media repository, so bridges never
// fetch their default avatar from maunium.net (which fails when federation
// is off and logs 502s).
func Avatar(typeID string) []byte {
	b, err := avatars.ReadFile("avatars/" + typeID + ".png")
	if err != nil {
		return nil
	}
	return b
}
