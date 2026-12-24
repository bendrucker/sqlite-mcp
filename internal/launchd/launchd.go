// Package launchd connects the server to launchd: it takes the socket launchd
// opened for it and writes the agent's property list.
//
// With socket activation launchd owns the socket file. It exists from login,
// whether or not the server is running, so a client that connects while the
// server starts or restarts waits in the listen queue instead of failing.
package launchd

import (
	"bytes"
	"encoding/xml"
	"errors"
	"strconv"
)

// SocketName is the key of the socket under Sockets in the property list.
const SocketName = "Listener"

// ErrNotActivated is returned by Listener when launchd holds no socket for
// this process, such as when it was started from a terminal.
var ErrNotActivated = errors.New("not started by launchd socket activation")

// Agent describes the launchd agent.
type Agent struct {
	Label   string
	Program string
	Args    []string
	// Socket is the path launchd creates and listens on, if any.
	Socket string
	// MachService is the name launchd registers for XPC clients, if any.
	MachService string
	// Log receives stdout and stderr.
	Log string
}

// Plist renders the agent's property list. launchd starts the program when a
// client first uses Socket or MachService and again after it exits, never at
// load.
func (a Agent) Plist() []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	key(&b, 1, "Label")
	str(&b, 1, a.Label)
	key(&b, 1, "ProgramArguments")
	b.WriteString("  <array>\n")
	for _, s := range append([]string{a.Program}, a.Args...) {
		str(&b, 2, s)
	}
	b.WriteString("  </array>\n")
	if a.MachService != "" {
		key(&b, 1, "MachServices")
		b.WriteString("  <dict>\n")
		key(&b, 2, a.MachService)
		b.WriteString("    <true/>\n  </dict>\n")
	}
	if a.Socket != "" {
		key(&b, 1, "Sockets")
		b.WriteString("  <dict>\n")
		key(&b, 2, SocketName)
		b.WriteString("    <dict>\n")
		key(&b, 3, "SockPathName")
		str(&b, 3, a.Socket)
		// 0600: only this user can connect. Decimal, as plists have no octal.
		key(&b, 3, "SockPathMode")
		b.WriteString("      <integer>" + strconv.Itoa(0o600) + "</integer>\n")
		b.WriteString("    </dict>\n  </dict>\n")
	}
	// A crash with clients queued would otherwise restart it at once, over
	// and over.
	key(&b, 1, "ThrottleInterval")
	b.WriteString("  <integer>30</integer>\n")
	key(&b, 1, "StandardOutPath")
	str(&b, 1, a.Log)
	key(&b, 1, "StandardErrorPath")
	str(&b, 1, a.Log)
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func indent(b *bytes.Buffer, depth int) {
	for range depth {
		b.WriteString("  ")
	}
}

func key(b *bytes.Buffer, depth int, k string) {
	indent(b, depth)
	b.WriteString("<key>" + k + "</key>\n")
}

func str(b *bytes.Buffer, depth int, s string) {
	indent(b, depth)
	b.WriteString("<string>")
	xml.EscapeText(b, []byte(s))
	b.WriteString("</string>\n")
}
