//go:build darwin && cgo

package launchd

/*
#include <launch.h>
#include <stdlib.h>

static int activate(const char *name, int **fds, size_t *cnt) {
	return launch_activate_socket(name, fds, cnt);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"unsafe"
)

// Listener returns the socket launchd opened under SocketName.
func Listener() (*net.UnixListener, error) {
	name := C.CString(SocketName)
	defer C.free(unsafe.Pointer(name))
	var fds *C.int
	var n C.size_t
	if rc := C.activate(name, &fds, &n); rc != 0 {
		errno := syscall.Errno(rc)
		if errno == syscall.ESRCH || errno == syscall.ENOENT {
			return nil, fmt.Errorf("%w: %w", ErrNotActivated, errno)
		}
		return nil, fmt.Errorf("launch_activate_socket: %w", errno)
	}
	defer C.free(unsafe.Pointer(fds))
	all := unsafe.Slice(fds, int(n))
	files := make([]*os.File, len(all))
	for i, fd := range all {
		files[i] = os.NewFile(uintptr(fd), SocketName)
	}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	if len(files) != 1 {
		return nil, fmt.Errorf("launchd passed %d sockets for %s; want 1", len(files), SocketName)
	}
	// FileListener dups the descriptor, so the deferred Close leaves the
	// listener open.
	ln, err := net.FileListener(files[0])
	if err != nil {
		return nil, err
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		ln.Close()
		return nil, errors.New("launchd socket is not a Unix socket")
	}
	// launchd owns the socket file and keeps it after the server exits.
	ul.SetUnlinkOnClose(false)
	return ul, nil
}
