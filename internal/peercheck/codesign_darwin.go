//go:build darwin && cgo

package peercheck

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation -lbsm
#include <stdlib.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <bsm/libbsm.h>
#include <Security/Security.h>

static int peer_token(int fd, audit_token_t *tok) {
	socklen_t len = sizeof(*tok);
	return getsockopt(fd, SOL_LOCAL, LOCAL_PEERTOKEN, tok, &len);
}

static int token_pid(audit_token_t *tok) { return audit_token_to_pid(*tok); }
static unsigned int token_euid(audit_token_t *tok) { return audit_token_to_euid(*tok); }

static OSStatus make_requirement(const char *text, SecRequirementRef *req) {
	CFStringRef s = CFStringCreateWithCString(NULL, text, kCFStringEncodingUTF8);
	if (s == NULL) return errSecParam;
	OSStatus st = SecRequirementCreateWithString(s, kSecCSDefaultFlags, req);
	CFRelease(s);
	return st;
}

// check_peer looks up the running code behind the audit token, checks its
// signature and the requirement, and copies its signing identifier.
static OSStatus check_peer(audit_token_t *tok, SecRequirementRef req, char *ident, size_t identlen) {
	ident[0] = 0;
	CFDataRef data = CFDataCreate(NULL, (const UInt8 *)tok, sizeof(*tok));
	const void *keys[] = { kSecGuestAttributeAudit };
	const void *vals[] = { data };
	CFDictionaryRef attrs = CFDictionaryCreate(NULL, keys, vals, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	SecCodeRef code = NULL;
	OSStatus st = SecCodeCopyGuestWithAttributes(NULL, attrs, kSecCSDefaultFlags, &code);
	if (st == errSecSuccess) st = SecCodeCheckValidity(code, kSecCSDefaultFlags, req);
	if (st == errSecSuccess) {
		CFDictionaryRef info = NULL;
		if (SecCodeCopySigningInformation((SecStaticCodeRef)code, kSecCSSigningInformation, &info) == errSecSuccess && info != NULL) {
			CFStringRef id = (CFStringRef)CFDictionaryGetValue(info, kSecCodeInfoIdentifier);
			if (id != NULL) CFStringGetCString(id, ident, identlen, kCFStringEncodingUTF8);
			CFRelease(info);
		}
	}
	if (code != NULL) CFRelease(code);
	CFRelease(attrs);
	CFRelease(data);
	return st;
}

static void sec_error(OSStatus st, char *msg, size_t msglen) {
	msg[0] = 0;
	CFStringRef s = SecCopyErrorMessageString(st, NULL);
	if (s != NULL) {
		CFStringGetCString(s, msg, msglen, kCFStringEncodingUTF8);
		CFRelease(s);
	}
}
*/
import "C"

import (
	"errors"
	"fmt"
	"net"
	"os"
	"unsafe"
)

type requirement struct {
	ref  C.SecRequirementRef
	text string
}

// CodeRequirement returns a Check that accepts peers running as this user
// whose code satisfies text, a code requirement in the language that
// `codesign -d -r-` prints. The peer is identified by its audit token, so a
// reused pid cannot stand in for it.
func CodeRequirement(text string) (Check, error) {
	ctext := C.CString(text)
	defer C.free(unsafe.Pointer(ctext))
	r := &requirement{text: text}
	if st := C.make_requirement(ctext, &r.ref); st != 0 {
		return nil, fmt.Errorf("code requirement %q: %s", text, secError(st))
	}
	return r.check, nil
}

func (r *requirement) check(c *net.UnixConn) (Peer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var tok C.audit_token_t
	var rc C.int
	if err := raw.Control(func(fd uintptr) { rc = C.peer_token(C.int(fd), &tok) }); err != nil {
		return Peer{}, err
	}
	if rc != 0 {
		return Peer{}, errors.New("peer audit token unavailable")
	}
	p := Peer{UID: int(C.token_euid(&tok)), PID: int(C.token_pid(&tok))}
	if p.UID != os.Getuid() {
		return p, fmt.Errorf("peer %s is not uid %d", p, os.Getuid())
	}
	var ident [256]C.char
	if st := C.check_peer(&tok, r.ref, &ident[0], C.size_t(len(ident))); st != 0 {
		return p, fmt.Errorf("peer %s does not satisfy %s: %s", p, r.text, secError(st))
	}
	p.Identity = C.GoString(&ident[0])
	return p, nil
}

func secError(st C.OSStatus) string {
	var msg [256]C.char
	C.sec_error(st, &msg[0], C.size_t(len(msg)))
	return fmt.Sprintf("%s (%d)", C.GoString(&msg[0]), int(st))
}
