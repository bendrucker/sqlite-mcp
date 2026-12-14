package peercheck

import (
	"net"

	"golang.org/x/sys/unix"
)

// credentials reads the peer's uid and pid for SameUser, which macOS uses only
// with -allow-same-user. CodeRequirement identifies peers by audit token
// instead: a pid can be reused, and a uid does not tell processes apart.
func credentials(c *net.UnixConn) (Peer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var p Peer
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		var cred *unix.Xucred
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if credErr != nil {
			return
		}
		p.UID = int(cred.Uid)
		if pid, err := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID); err == nil {
			p.PID = pid
		}
	}); err != nil {
		return Peer{}, err
	}
	return p, credErr
}
