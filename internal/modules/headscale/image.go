package headscale

import "strings"

// Image is the release of Headscale that the module runs, by the digest of its image index.
const Image = "ghcr.io/juanfont/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8"

// releaseOf is the release that an image reference of the module names, such as "0.29.9".
func releaseOf(image string) string {
	name, _, _ := strings.Cut(image, "@")
	return name[strings.LastIndexByte(name, ':')+1:]
}
