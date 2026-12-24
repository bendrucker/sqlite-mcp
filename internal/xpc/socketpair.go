//go:build unix

package xpc

import (
	"net"
	"os"
	"syscall"
)

func socketPair() (server *net.UnixConn, client *os.File, err error) {
	// The lock keeps a fork from inheriting either end before it is marked.
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	client = os.NewFile(uintptr(fds[1]), "client")
	f := os.NewFile(uintptr(fds[0]), "server")
	defer f.Close() // FileConn dups it
	c, err := net.FileConn(f)
	if err != nil {
		client.Close()
		return nil, nil, err
	}
	return c.(*net.UnixConn), client, nil
}
