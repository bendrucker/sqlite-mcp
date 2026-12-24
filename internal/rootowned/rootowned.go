//go:build unix

// Package rootowned checks that only root can change a file.
package rootowned

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Check returns an error unless root alone can change path: path, everything
// in it when it is a directory, and every folder above it are owned by root
// and closed to other writers. A symlink anywhere fails. Once a path passes,
// it stays that way until root changes it, so it can be read afterwards.
func Check(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%s is not an absolute path", path)
	}
	path = filepath.Clean(path)
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if err := one(dir, 0); err != nil {
			return err
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	return filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		// one says more about a folder that WalkDir can't list.
		if oneErr := one(p, 0); oneErr != nil {
			return oneErr
		}
		return err
	})
}

// one checks path alone. uid is root's, except in tests.
func one(path string, uid uint32) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !ok:
		return errors.New("file ownership is not supported on this platform")
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symlink; use the real path", path)
	case !fi.IsDir() && !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a file or folder", path)
	case st.Uid != uid:
		return fmt.Errorf("%s is owned by uid %d; it must be owned by root", path, st.Uid)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%s has mode %v; only root may write to it", path, fi.Mode().Perm())
	}
	return nil
}
