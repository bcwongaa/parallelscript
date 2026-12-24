//go:build darwin

package tests

import (
	"fmt"
	"net"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
	"gotest.tools/v3/assert"
)

// netinet/tcp_fsm.h TCPS_ESTABLISHED, reported by TCP_CONNECTION_INFO.
const tcpEstablished uint8 = 4

func tcpInfoState(conn net.Conn) (uint8, error) {
	sys, ok := conn.(syscall.Conn)
	if !ok {
		return 0, fmt.Errorf("%T has no raw socket", conn)
	}
	raw, err := sys.SyscallConn()
	if err != nil {
		return 0, err
	}
	var info *unix.TCPConnectionInfo
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		info, sockErr = unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	})
	if err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, sockErr
	}
	return info.State, nil
}

func tcpUnacked(fd uintptr) (uint32, error) {
	info, err := unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	if err != nil {
		return 0, err
	}
	return info.Snd_sbbytes, nil
}

// serverPeerSnapshot is the server's TCP row for this client's port (netstat),
// not the client's TCP_CONNECTION_INFO. A FIN sitting behind unread data leaves
// the client ESTABLISHED, so the client's state cannot see a write timeout.
func serverPeerSnapshot(t *testing.T, client net.Conn) (state string, sendQ int, raw string) {
	t.Helper()
	serverHost, serverPort, err := net.SplitHostPort(client.RemoteAddr().String())
	assert.NilError(t, err)
	clientHost, clientPort, err := net.SplitHostPort(client.LocalAddr().String())
	assert.NilError(t, err)
	out, err := exec.Command("netstat", "-an", "-p", "tcp").CombinedOutput()
	assert.NilError(t, err)
	raw = string(out)
	state, sendQ = parseDarwinNetstatPeer(raw, serverHost+"."+serverPort, clientHost+"."+clientPort)
	return state, sendQ, raw
}
