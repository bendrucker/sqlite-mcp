//go:build unix

package rootowned

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test can't rely on being root, so it checks one folder at a time and
// takes its own uid for root's.
func TestOne(t *testing.T) {
	uid := uint32(os.Getuid())
	for _, tt := range []struct {
		name  string
		setup func(path string) error
		uid   uint32
		want  string
	}{
		{name: "file", setup: write(0o644), uid: uid},
		{name: "folder", setup: func(p string) error { return os.Mkdir(p, 0o755) }, uid: uid},
		{name: "another owner", setup: write(0o644), uid: uid + 1, want: "must be owned by root"},
		{name: "group can write", setup: write(0o664), uid: uid, want: "only root may write"},
		{name: "others can write", setup: write(0o646), uid: uid, want: "only root may write"},
		{name: "symlink", setup: func(p string) error { return errors.Join(write(0o644)(p+".real"), os.Symlink(p+".real", p)) }, uid: uid, want: "symlink"},
		{name: "missing", setup: func(string) error { return nil }, uid: uid, want: "no such file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x")
			if err := tt.setup(path); err != nil {
				t.Fatal(err)
			}
			err := one(path, tt.uid)
			if tt.want == "" {
				if err != nil {
					t.Error(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestCheckWalks(t *testing.T) {
	if err := Check("config.toml"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("relative path: %v", err)
	}
	// Whoever runs the test, its temporary folder is below one that others can
	// write to or that belongs to them.
	path := filepath.Join(t.TempDir(), "x")
	if err := write(0o644)(path); err != nil {
		t.Fatal(err)
	}
	if err := Check(path); err == nil {
		t.Error("a file in a temporary folder passed")
	}

	if os.Getuid() != 0 {
		t.Skip("the rest makes files that root owns")
	}
	dir, err := os.MkdirTemp("/", "rootowned")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	file := filepath.Join(dir, "pack", "views", "a.sql")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), write(0o644)(file)); err != nil {
		t.Fatal(err)
	}
	if err := Check(filepath.Join(dir, "pack")); err != nil {
		t.Errorf("root's folder: %v", err)
	}
	if err := os.Chown(file, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := Check(filepath.Join(dir, "pack")); err == nil || !strings.Contains(err.Error(), "a.sql is owned by uid 1000") {
		t.Errorf("someone else's file in the folder: %v", err)
	}
	if err := errors.Join(os.Chown(file, 0, 0), os.Chown(dir, 1000, 1000)); err != nil {
		t.Fatal(err)
	}
	if err := Check(file); err == nil || !strings.Contains(err.Error(), "is owned by uid 1000") {
		t.Errorf("someone else's folder above the file: %v", err)
	}
}

func write(mode os.FileMode) func(string) error {
	return func(path string) error {
		return errors.Join(os.WriteFile(path, nil, mode), os.Chmod(path, mode))
	}
}
