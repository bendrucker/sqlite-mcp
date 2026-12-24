package snapshot

import (
	"strings"

	"golang.org/x/sys/unix"
)

// noLinks makes open fail if any component of the path is a symlink.
const noLinks = unix.O_NOFOLLOW_ANY

// realRoot rewrites the root-owned links macOS ships in / to their targets.
func realRoot(path string) string {
	for _, dir := range []string{"/etc/", "/tmp/", "/var/"} {
		if strings.HasPrefix(path, dir) {
			return "/private" + path
		}
	}
	return path
}
