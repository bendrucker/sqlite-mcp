package launchd

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// bootoutTimeout bounds the wait for launchd to stop the old job. The server
// gives open requests five seconds to finish.
const bootoutTimeout = 15 * time.Second

// Install writes the agent's property list to path and loads it, replacing any
// loaded job with the same label. It reports false and touches nothing when
// that exact agent is already loaded, so an installer can call it on every run
// without dropping clients. prepare runs once the old job has stopped, before
// launchd binds the socket.
func (a Agent) Install(path string, prepare func() error) (bool, error) {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	target := domain + "/" + a.Label
	want := a.Plist()

	have, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if loaded(target) {
		if bytes.Equal(have, want) {
			return false, nil
		}
		if err := bootout(target); err != nil {
			return false, err
		}
	}
	if err := prepare(); err != nil {
		return false, err
	}
	for _, dir := range []string{filepath.Dir(path), filepath.Dir(a.Log)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false, err
		}
	}
	if err := os.WriteFile(path, want, 0o644); err != nil {
		return false, err
	}
	return true, launchctl("bootstrap", domain, path)
}

func loaded(target string) bool {
	return exec.Command("launchctl", "print", target).Run() == nil
}

// bootout unloads the job and waits for it to go. launchctl can return while
// the job is still stopping, and a bootstrap before it is gone fails.
func bootout(target string) error {
	stop := launchctl("bootout", target)
	for deadline := time.Now().Add(bootoutTimeout); loaded(target); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			return errors.Join(fmt.Errorf("%s is still loaded", target), stop)
		}
	}
	return nil
}

func launchctl(args ...string) error {
	if out, err := exec.Command("launchctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return nil
}
