//go:build linux

package tests

import (
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
	"gotest.tools/v3/assert"
)

// linux/tcp_states.h TCP_ESTABLISHED. unix has no constant for the TCP_INFO state.
const tcpEstablished uint8 = 1

// kernelHeldBytes is a response the server's kernel takes whole (libuv's queue is empty) and
// a client that reads nothing, with a small receive buffer, doesn't acknowledge whole.
// windowHeldBytes is one that also leaves libuv's queue while the client reads nothing; the
// send buffer grows to 4 MiB here (net.ipv4.tcp_wmem).
const (
	kernelHeldBytes = 256 * 1024
	windowHeldBytes = 2 * 1024 * 1024
)

func tcpInfoState(conn net.Conn) (uint8, error) {
	sys, ok := conn.(syscall.Conn)
	if !ok {
		return 0, fmt.Errorf("%T has no raw socket", conn)
	}
	raw, err := sys.SyscallConn()
	if err != nil {
		return 0, err
	}
	var info *unix.TCPInfo
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		info, sockErr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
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
	info, err := unix.GetsockoptTCPInfo(int(fd), unix.SOL_TCP, unix.TCP_INFO)
	if err != nil {
		return 0, err
	}
	return info.Unacked, nil
}

// serverPeerSnapshot is the server's TCP row for this client's port (ss dport),
// not the client's TCP_INFO. A FIN sitting behind unread data leaves the client
// ESTABLISHED, so the client's state cannot see a write timeout.
func serverPeerSnapshot(t *testing.T, client net.Conn) (state string, sendQ int, raw string) {
	t.Helper()
	_, port, err := net.SplitHostPort(client.LocalAddr().String())
	assert.NilError(t, err)
	out, err := exec.Command("ss", "-tin", "dport", "=", ":"+port).CombinedOutput()
	assert.NilError(t, err)
	raw = string(out)
	for _, row := range strings.Split(raw, "\n") {
		fields := strings.Fields(row)
		if len(fields) < 3 || fields[0] == "State" {
			continue
		}
		q, conv := strconv.Atoi(fields[2])
		if conv != nil {
			continue
		}
		return fields[0], q, raw
	}
	return "", 0, raw
}
