//go:build darwin && cgo

package sqlitemcp

/*
#include <stdlib.h>
#include "xpc_darwin.h"
*/
import "C"

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime/cgo"
	"unsafe"
)

type xpcReply struct {
	conn net.Conn
	err  error
}

// DialXPC asks the process that registered the Mach service for a connection.
// The server has to satisfy requirement, a code requirement in the language
// that `codesign -d -r-` prints, or its reply is refused. launchd starts the
// server if it isn't running.
func DialXPC(ctx context.Context, service, requirement string) (net.Conn, error) {
	cservice, creq := C.CString(service), C.CString(requirement)
	defer C.free(unsafe.Pointer(cservice))
	defer C.free(unsafe.Pointer(creq))

	// Buffered, so that a reply after ctx is done doesn't block XPC's thread.
	replies := make(chan xpcReply, 1)
	h := cgo.NewHandle(replies)
	c := C.xpc_dial(cservice, creq, C.uintptr_t(h))
	if c == nil {
		h.Delete()
		return nil, fmt.Errorf("code requirement %q doesn't parse", requirement)
	}
	// The socket in the reply outlives the XPC connection.
	defer C.xpc_dial_close(c)
	select {
	case r := <-replies:
		return r.conn, r.err
	case <-ctx.Done():
		go func() {
			if r := <-replies; r.conn != nil {
				r.conn.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

//export xpcReplied
func xpcReplied(handle C.uintptr_t, status, fd C.int, reason *C.char) {
	h := cgo.Handle(handle)
	defer h.Delete()
	var r xpcReply
	switch status {
	case C.XPC_DIAL_OK:
		f := os.NewFile(uintptr(fd), "xpc")
		r.conn, r.err = net.FileConn(f) // dups f
		f.Close()
	case C.XPC_DIAL_NO_SERVICE:
		r.err = fmt.Errorf("%w: launchd has no such service", ErrNotRunning)
	case C.XPC_DIAL_WRONG_SERVER:
		r.err = ErrWrongServer
	default:
		if s := C.GoString(reason); s == "forbidden" {
			r.err = ErrNotAuthorized
		} else {
			r.err = fmt.Errorf("sqlite-mcp: XPC: %s", s)
		}
	}
	h.Value().(chan xpcReply) <- r
}
