package tests

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gotest.tools/v3/assert"
)

// halfClosePause is how long /slow waits. The client must see a dropped answer
// before this, and the "after" line only once it has elapsed.
const halfClosePause = 300 * time.Millisecond

func TestHTTPHalfClose(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "half_close")
	for _, threads := range []int{1, 4} {
		t.Run(fmt.Sprintf("threads=%d", threads), func(t *testing.T) {
			t.Parallel()
			server, ports := startServer(t, exe, fmt.Sprintf("PTS_THREADS=%d", threads), "H14_REUSE_PORT=1")
			address := "127.0.0.1:" + ports[0]
			pid := server.cmd.Process.Pid
			files := classifyFiles(t, pid)

			// A complete request whose handler waits: SHUT_WR, a full close and a
			// reset all abort it, and the late answer is not written (D-163).
			// Node 24 and Bun 1.4 do the same.
			slow := dialTCP(t, address)
			_, err := slow.Write([]byte("GET /slow HTTP/1.1\r\nHost: a\r\n\r\n"))
			assert.NilError(t, err)
			expectServerLine(t, server, "entered /slow false")
			assert.NilError(t, slow.CloseWrite())
			status, body, extra := readHalf(t, slow)
			assert.Equal(t, status, 0, "a slow handler's answer survived SHUT_WR: %q extra %q", body, extra)
			expectServerLine(t, server, "after /slow true")

			// A response already returned is written in full, including a large body.
			status, body, extra = exchangeHalf(t, address, "GET /hello HTTP/1.1\r\nHost: a\r\n\r\n", "shut")
			assert.Equal(t, status, 200)
			assert.Equal(t, body, "hello")
			assert.Equal(t, extra, "")
			expectServerLine(t, server, "entered /hello false")

			status, body, extra = exchangeHalf(t, address, "GET /big HTTP/1.1\r\nHost: a\r\n\r\n", "shut")
			assert.Equal(t, status, 200)
			assert.Equal(t, len(body), 256*1024)
			assert.Equal(t, extra, "")
			expectServerLine(t, server, "entered /big false")

			// Headers complete, body short, then FIN. The handler runs. One that
			// answers without reading the body is sent. Node then appends its own
			// 400; Bun does not, and neither do we.
			short := "POST /immediate HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nab"
			status, body, extra = exchangeHalf(t, address, short, "shut")
			assert.Equal(t, status, 200, "short POST status, body %q extra %q", body, extra)
			assert.Equal(t, body, "other")
			assert.Equal(t, extra, "", "no second response after the handler's: %q", extra)
			expectServerLine(t, server, "entered /immediate false")

			chunked := "POST /immediate HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab"
			status, body, extra = exchangeHalf(t, address, chunked, "shut")
			assert.Equal(t, status, 200, "short chunked status, body %q extra %q", body, extra)
			assert.Equal(t, body, "other")
			assert.Equal(t, extra, "")
			expectServerLine(t, server, "entered /immediate false")

			// Reading the short body fails. The handler's 500 is not written:
			// the client already ended the request, as Bun drops that answer.
			status, body, extra = exchangeHalf(t, address, "POST /read HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nab", "shut")
			assert.Equal(t, status, 0, "reading a short body produced %d %q extra %q", status, body, extra)
			expectServerLine(t, server, "entered /read false")
			expectServerLine(t, server, "body-error AbortError true")

			// Waiting without reading the body also loses the late answer.
			status, body, extra = exchangeHalf(t, address, "POST /slow HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nab", "shut")
			assert.Equal(t, status, 0, "a late answer to a short body was written: %d %q", status, body)
			expectServerLine(t, server, "entered /slow false")
			expectServerLine(t, server, "after /slow true")

			// A full close and a reset are not a readable answer. The handler
			// still runs once headers have arrived, as Node and Bun do.
			exchangeHalf(t, address, short, "full")
			expectServerLine(t, server, "entered /immediate false")
			exchangeHalf(t, address, short, "rst")
			expectServerLine(t, server, "entered /immediate false")

			// An unfinished head is not a request.
			exchangeHalf(t, address, "POST /immediate HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n", "shut")
			status, body, extra = exchangeHalf(t, address, "GET /hello HTTP/1.1\r\nHost: a\r\n\r\n", "shut")
			assert.Equal(t, status, 200)
			assert.Equal(t, body, "hello")
			expectServerLine(t, server, "entered /hello false")

			eventually(t, 2*time.Second, func() bool {
				return filesSettled(files, classifyFiles(t, pid), threads)
			}, "half-closed connections close")

			status, body, extra = exchangeHalf(t, address, "GET /stop HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n", "stay")
			assert.Equal(t, status, 200)
			assert.Equal(t, body, "bye")
			expectServerLine(t, server, "entered /stop false")
			awaitExit(t, server)
			assert.Equal(t, server.stderr.String(), "")
		})
	}
}

func TestHTTPSHalfClose(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "half_close")
	dir := t.TempDir()
	certFile, keyFile, root := serverFiles(t, dir)
	config := &tls.Config{RootCAs: pool(root.cert), ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}}
	server, ports := startServer(t, exe,
		"PTS_THREADS=1",
		"H14_TLS_CERT_FILE="+certFile,
		"H14_TLS_KEY_FILE="+keyFile,
	)
	address := "127.0.0.1:" + ports[0]

	slow := dialTLS(t, address, config)
	_, err := io.WriteString(slow, "GET /slow HTTP/1.1\r\nHost: a\r\n\r\n")
	assert.NilError(t, err)
	expectServerLine(t, server, "entered /slow false")
	assert.NilError(t, slow.CloseWrite())
	status, body, extra := readHalf(t, slow)
	assert.Equal(t, status, 0, "HTTPS slow answer survived close_notify: %q extra %q", body, extra)
	expectServerLine(t, server, "after /slow true")

	status, body, extra = exchangeTLSHalf(t, address, config, "POST /immediate HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nab")
	assert.Equal(t, status, 200, "HTTPS short POST status, body %q extra %q", body, extra)
	assert.Equal(t, body, "other")
	assert.Equal(t, extra, "")
	expectServerLine(t, server, "entered /immediate false")

	stop, err := tls.Dial("tcp", address, config)
	assert.NilError(t, err)
	defer stop.Close()
	_, err = io.WriteString(stop, "GET /stop HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
	assert.NilError(t, err)
	status, body, _ = readHalf(t, stop)
	assert.Equal(t, status, 200)
	assert.Equal(t, body, "bye")
	expectServerLine(t, server, "entered /stop false")
	awaitExit(t, server)
	assert.Equal(t, server.stderr.String(), "")
}

func expectServerLine(t *testing.T, server *httpServer, want string) {
	t.Helper()
	assert.Assert(t, server.lines.Scan(), "no line %q; stderr:\n%s", want, server.stderr)
	assert.Equal(t, server.lines.Text(), want)
}

func dialTCP(t *testing.T, address string) *net.TCPConn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	assert.NilError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	tcp := conn.(*net.TCPConn)
	assert.NilError(t, tcp.SetNoDelay(true))
	return tcp
}

func exchangeHalf(t *testing.T, address, raw, how string) (status int, body, extra string) {
	t.Helper()
	tcp := dialTCP(t, address)
	_, err := tcp.Write([]byte(raw))
	assert.NilError(t, err)
	switch how {
	case "shut":
		assert.NilError(t, tcp.CloseWrite())
		return readHalf(t, tcp)
	case "full":
		assert.NilError(t, tcp.Close())
		return 0, "", ""
	case "rst":
		// Linger 0 discards bytes still sitting unacknowledged, so wait until
		// the request itself has been acked and only then send the reset.
		waitAcked(t, tcp)
		assert.NilError(t, tcp.SetLinger(0))
		assert.NilError(t, tcp.Close())
		return 0, "", ""
	case "stay":
		return readHalf(t, tcp)
	default:
		t.Fatalf("unknown close %q", how)
		return 0, "", ""
	}
}

func readHalf(t *testing.T, conn net.Conn) (status int, body, extra string) {
	t.Helper()
	assert.NilError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("no response and the connection stayed open: %v", err)
		}
		return 0, "", ""
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	assert.NilError(t, err)
	assert.NilError(t, conn.SetReadDeadline(time.Now().Add(halfClosePause+200*time.Millisecond)))
	rest, err := io.ReadAll(reader)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrDeadlineExceeded) {
		var netErr net.Error
		if !(errors.As(err, &netErr) && netErr.Timeout()) {
			assert.NilError(t, err)
		}
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("connection stayed open after %d %q", response.StatusCode, text)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatalf("connection stayed open after %d %q", response.StatusCode, text)
	}
	return response.StatusCode, string(text), string(rest)
}

func waitAcked(t *testing.T, tcp *net.TCPConn) {
	t.Helper()
	raw, err := tcp.SyscallConn()
	assert.NilError(t, err)
	deadline := time.Now().Add(time.Second)
	for {
		var info *unix.TCPInfo
		var infoErr error
		assert.NilError(t, raw.Control(func(fd uintptr) {
			info, infoErr = unix.GetsockoptTCPInfo(int(fd), unix.SOL_TCP, unix.TCP_INFO)
		}))
		assert.NilError(t, infoErr)
		if info.Unacked == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("request bytes were not acknowledged")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func exchangeTLSHalf(t *testing.T, address string, config *tls.Config, raw string) (status int, body, extra string) {
	t.Helper()
	conn := dialTLS(t, address, config)
	conn.send(t, raw)
	assert.NilError(t, conn.CloseWrite())
	return readHalf(t, conn)
}
