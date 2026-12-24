//go:build !darwin

package snapshot

import "syscall"

// noLinks makes open fail if the last component of the path is a symlink.
const noLinks = syscall.O_NOFOLLOW

func realRoot(path string) string { return path }
