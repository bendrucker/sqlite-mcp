//go:build darwin && cgo

package xpc

/*
#include <stdlib.h>
#include "listen_darwin.h"
*/
import "C"

import (
	"fmt"
	"runtime/cgo"
	"unsafe"

	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
)

// Listen serves a Mach service that launchd registered for this process. If
// launchd didn't, Accept returns the error. onReject, if set, is told about
// each refused client.
func Listen(service string, check Check, onReject func(error)) (*Listener, error) {
	l := newListener(service, check, onReject)
	name := C.CString(service)
	defer C.free(unsafe.Pointer(name))
	// The handle is never deleted, since a message can arrive during Close.
	c := C.xpc_listen(name, C.uintptr_t(cgo.NewHandle(l)))
	l.cancel = func() { C.xpc_listen_cancel(c) }
	C.xpc_listen_start(c)
	return l, nil
}

//export xpcMessage
func xpcMessage(h C.uintptr_t, msg unsafe.Pointer, uid, pid C.int) {
	l := cgo.Handle(h).Value().(*Listener)
	client, refusal := l.connect(peercheck.Message{Object: msg, UID: int(uid), PID: int(pid)})
	if client == nil {
		reason := C.CString(refusal)
		defer C.free(unsafe.Pointer(reason))
		C.xpc_reply_error(msg, reason)
		return
	}
	defer client.Close() // the reply holds its own copy
	C.xpc_reply_fd(msg, C.int(client.Fd()))
}

//export xpcFailed
func xpcFailed(h C.uintptr_t) {
	l := cgo.Handle(h).Value().(*Listener)
	l.fail(fmt.Errorf("launchd has no Mach service %s for this process", l.service))
}
