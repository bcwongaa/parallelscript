package tests

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

// queuedStopBytes is the keep-alive answer whose tail stop() drops on this base (C351).
const queuedStopBytes = 8 * 1024 * 1024

// windowStopBytes is small enough that a tight receive window leaves a tail queued while a
// pipelined follower is already in flight (MAX_QUEUED is 1 MiB; an 8 MiB answer stays in draining).
// Linux loopback accepts ~1.71 MiB into kernel buffers so 2 MiB leaves ~300 KiB in libuv.
// macOS loopback accepts ~463–655 KiB, so 2 MiB leaves > MAX_QUEUED and enters draining;
// 1 MiB leaves ~369–561 KiB in libuv and stays at or below MAX_QUEUED.
func windowStopBytes() int {
	if runtime.GOOS == "darwin" {
		return 1024 * 1024
	}
	return 2 * 1024 * 1024
}

// queuedRead is one HTTP response read without failing the test on a short body.
type queuedRead struct {
	status int
	body   []byte
	err    error
}

func (r queuedRead) note() string {
	return fmt.Sprintf("status %d, %d bytes, %d leading 'q', err %v", r.status, len(r.body), leadingQ(r.body), r.err)
}

func leadingQ(body []byte) int {
	n := 0
	for n < len(body) && body[n] == 'q' {
		n++
	}
	return n
}

// wholeQueuedBody reports whether stop() delivered the whole 8 MiB answer.
func wholeQueuedBody(r queuedRead) bool {
	return r.err == nil && r.status == http.StatusOK && len(r.body) == queuedStopBytes && leadingQ(r.body) == queuedStopBytes
}

// queuedClient is one connection. Its response is unread until answer.
type queuedClient struct {
	net.Conn
	reader *bufio.Reader
	tls    *tlsConn
}

// queuedServer is http/queued_stop.pts, plain or verified HTTPS, on one or more loops.
type queuedServer struct {
	*httpServer
	address string
	tls     *tls.Config
}

func startQueuedStop(t *testing.T, exe string, secure bool, threads int, extra ...string) *queuedServer {
	t.Helper()
	env := append([]string{fmt.Sprintf("PTS_THREADS=%d", threads)}, extra...)
	var config *tls.Config
	if threads > 1 {
		env = append(env, "H14_REUSE_PORT=1")
	}
	if secure {
		certFile, keyFile, root := serverFiles(t, t.TempDir())
		env = append(env, "H14_TLS_CERT_FILE="+certFile, "H14_TLS_KEY_FILE="+keyFile)
		config = &tls.Config{RootCAs: pool(root.cert), ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}}
	}
	server, ports := startServer(t, exe, env...)
	assert.Equal(t, len(ports), 1)
	return &queuedServer{httpServer: server, address: "127.0.0.1:" + ports[0], tls: config}
}

func (s *queuedServer) open(t *testing.T) *queuedClient {
	t.Helper()
	if s.tls == nil {
		raw := dialRaw(t, s.address)
		return &queuedClient{Conn: raw.Conn, reader: raw.reader}
	}
	secured := dialTLS(t, s.address, s.tls.Clone())
	assert.Assert(t, len(secured.ConnectionState().VerifiedChains) > 0, "HTTPS must verify the test root")
	return &queuedClient{Conn: secured.Conn, reader: secured.reader, tls: secured}
}

// openWindow is a plain connection whose receive buffer stays small, so a multi-megabyte
// answer cannot be accepted whole before the client reads it.
func (s *queuedServer) openWindow(t *testing.T) *queuedClient {
	t.Helper()
	assert.Assert(t, s.tls == nil, "the tight window is a plain socket")
	dialer := net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error {
		var sockErr error
		if err := raw.Control(func(fd uintptr) {
			sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4096)
		}); err != nil {
			return err
		}
		return sockErr
	}}
	conn, err := dialer.Dial("tcp", s.address)
	assert.NilError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return &queuedClient{Conn: conn, reader: bufio.NewReader(conn)}
}

func (c *queuedClient) send(t *testing.T, raw string) {
	t.Helper()
	_, err := c.Write([]byte(raw))
	assert.NilError(t, err)
}

func (c *queuedClient) answer(t *testing.T, wait time.Duration) queuedRead {
	t.Helper()
	assert.NilError(t, c.SetReadDeadline(time.Now().Add(wait)))
	response, err := http.ReadResponse(c.reader, nil)
	if err != nil {
		return queuedRead{err: err}
	}
	body, err := io.ReadAll(response.Body)
	return queuedRead{status: response.StatusCode, body: body, err: err}
}

func queuedRequest(path string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: a\r\n\r\n"
}

// serverLine reads the server's next log line. The runtime flushes it when the loop next
// waits, after a handler's response has been queued.
func serverLine(t *testing.T, server *httpServer) string {
	t.Helper()
	type got struct {
		line string
		ok   bool
	}
	ch := make(chan got, 1)
	go func() {
		ok := server.lines.Scan()
		ch <- got{server.lines.Text(), ok}
	}()
	select {
	case result := <-ch:
		assert.Assert(t, result.ok, "stdout ended; stderr:\n%s", server.stderr)
		return result.line
	case <-time.After(15 * time.Second):
		t.Fatalf("no log line within 15s; stderr:\n%s", server.stderr)
		return ""
	}
}

// linesUntil reads log lines until want and returns the ones before it.
func linesUntil(t *testing.T, server *httpServer, want string) []string {
	t.Helper()
	var extra []string
	for len(extra) < 8 {
		line := serverLine(t, server)
		if line == want {
			return extra
		}
		extra = append(extra, line)
	}
	t.Fatalf("never saw %q; saw %q; stderr:\n%s", want, extra, server.stderr)
	return extra
}

func restLines(server *httpServer) []string {
	var lines []string
	for server.lines.Scan() {
		lines = append(lines, server.lines.Text())
	}
	return lines
}

func assertNotDispatched(t *testing.T, lines []string, name string) {
	t.Helper()
	assert.Check(t, !slices.Contains(lines, "dispatched "+name), "a follower was dispatched: %q", lines)
}

// stopAndRead asks a second connection to stop and reads that connection's own short answer.
func (s *queuedServer) stopAndRead(t *testing.T, path string, log string, body string) {
	t.Helper()
	stop := s.open(t)
	stop.send(t, "GET "+path+" HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
	assert.Equal(t, serverLine(t, s.httpServer), log)
	got := stop.answer(t, 10*time.Second)
	assert.NilError(t, got.err)
	assert.Equal(t, got.status, http.StatusOK)
	assert.Equal(t, string(got.body), body)
}

// expectQueuedBody reads the connection that asked for /big. The read starts only after stop
// has been requested. The assertion is the whole 8 MiB, not the short read this base returns.
func expectQueuedBody(t *testing.T, client *queuedClient) queuedRead {
	t.Helper()
	got := client.answer(t, 20*time.Second)
	assert.Check(t, wholeQueuedBody(got), "queued answer after stop: %s", got.note())
	return got
}

// TestHTTPQueuedStop is H14b1 (D-231). stop() must write a keep-alive answer that is already
// queued, then close; an HTTPS connection sends close_notify after those bytes. A follower
// already buffered, or written after stop, is not dispatched. stop(true) aborts a request the
// handler has not answered, including a handler that calls stop(true) before the request is
// stored, and does not drop an answer already queued. stop(false) from that same shape still
// delivers the handler's answer. An idle keep-alive connection closes promptly. A client reset
// while the answer is queued does not leave the server running.
func TestHTTPQueuedStop(t *testing.T) {
	t.Parallel()
	exe := buildServer(t, "queued_stop")

	t.Run("http_queued_body", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		server.stopAndRead(t, "/stop", "stopped false", "bye")
		expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
	})

	t.Run("https_queued_body", func(t *testing.T) {
		server := startQueuedStop(t, exe, true, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		server.stopAndRead(t, "/stop", "stopped false", "bye")
		got := expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
		if wholeQueuedBody(got) {
			client.tls.endedWithCloseNotify(t)
		}
	})

	t.Run("http_stop_true_keeps_queued_body", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		server.stopAndRead(t, "/stop-true", "stopped true", "bye-true")
		expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
	})

	t.Run("http_buffered_follower", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big")+queuedRequest("/follower"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		stop := server.open(t)
		stop.send(t, "GET /stop HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		before := linesUntil(t, server.httpServer, "stopped false")
		got := stop.answer(t, 10*time.Second)
		assert.NilError(t, got.err)
		assert.Equal(t, string(got.body), "bye")
		expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
		assertNotDispatched(t, append(before, restLines(server.httpServer)...), "/follower")
	})

	t.Run("https_buffered_follower", func(t *testing.T) {
		server := startQueuedStop(t, exe, true, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big")+queuedRequest("/follower"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		stop := server.open(t)
		stop.send(t, "GET /stop HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		before := linesUntil(t, server.httpServer, "stopped false")
		got := stop.answer(t, 10*time.Second)
		assert.NilError(t, got.err)
		assert.Equal(t, string(got.body), "bye")
		body := expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
		assertNotDispatched(t, append(before, restLines(server.httpServer)...), "/follower")
		if wholeQueuedBody(body) {
			client.tls.endedWithCloseNotify(t)
		}
	})

	t.Run("http_follower_after_stop", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		server.stopAndRead(t, "/stop", "stopped false", "bye")
		assert.NilError(t, client.SetWriteDeadline(time.Now().Add(5*time.Second)))
		_, _ = client.Write([]byte(queuedRequest("/after"))) // the connection may already be gone
		expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
		assertNotDispatched(t, restLines(server.httpServer), "/after")
	})

	t.Run("synchronous_stop_true", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/self-true"))
		line := serverLine(t, server.httpServer)
		got := client.answer(t, 10*time.Second)
		assert.Check(t, line == "self-true aborted true", "signal after synchronous stop(true): %q", line)
		assert.Check(t, !bytes.Contains(got.body, []byte("self-late")),
			"synchronous stop(true) delivered the late body: status %d body %q err %v", got.status, got.body, got.err)
		awaitExit(t, server.httpServer)
	})

	t.Run("synchronous_stop_false", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/self-false"))
		assert.Equal(t, serverLine(t, server.httpServer), "self-false aborted false")
		got := client.answer(t, 10*time.Second)
		assert.NilError(t, got.err)
		assert.Equal(t, got.status, http.StatusOK)
		assert.Equal(t, string(got.body), "self-kept")
		awaitExit(t, server.httpServer)
	})

	t.Run("stop_true_aborts_unanswered", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		held := server.open(t)
		held.send(t, queuedRequest("/hold"))
		assert.Equal(t, serverLine(t, server.httpServer), "holding")
		stop := server.open(t)
		stop.send(t, "GET /stop-true HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		saw := map[string]bool{}
		for len(saw) < 2 {
			saw[serverLine(t, server.httpServer)] = true
			if len(saw) > 4 {
				break
			}
		}
		assert.Assert(t, saw["stopped true"], "logs %v; stderr:\n%s", saw, server.stderr)
		assert.Assert(t, saw["hold aborted true"], "logs %v; stderr:\n%s", saw, server.stderr)
		stopped := stop.answer(t, 10*time.Second)
		assert.NilError(t, stopped.err)
		assert.Equal(t, string(stopped.body), "bye-true")
		late := held.answer(t, 5*time.Second)
		assert.Check(t, !bytes.Contains(late.body, []byte("hold-late")), "stop(true) delivered an unanswered handler's body: %q err %v", late.body, late.err)
		awaitExit(t, server.httpServer)
	})

	t.Run("idle_keep_alive_closes", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		idle := server.open(t)
		idle.send(t, queuedRequest("/small"))
		assert.Equal(t, serverLine(t, server.httpServer), "small")
		small := idle.answer(t, 5*time.Second)
		assert.NilError(t, small.err)
		assert.Equal(t, string(small.body), "ok")
		server.stopAndRead(t, "/stop", "stopped false", "bye")
		assert.NilError(t, idle.SetReadDeadline(time.Now().Add(5*time.Second)))
		n, err := idle.reader.Read(make([]byte, 1))
		assert.Assert(t, n == 0 && err == io.EOF, "idle connection stayed open: %d bytes, %v", n, err)
		awaitExit(t, server.httpServer)
	})

	t.Run("reset_while_queued", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, queuedRequest("/big"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		server.stopAndRead(t, "/stop", "stopped false", "bye")
		tcp, ok := client.Conn.(*net.TCPConn)
		assert.Assert(t, ok)
		assert.NilError(t, tcp.SetLinger(0))
		assert.NilError(t, tcp.Close())
		awaitExit(t, server.httpServer)
	})

	t.Run("http_stop_true_keeps_body_beside_inflight", func(t *testing.T) {
		wantBytes := windowStopBytes()
		server := startQueuedStop(t, exe, false, 1, fmt.Sprintf("H14_WINDOW_BYTES=%d", wantBytes))
		client := server.openWindow(t)
		client.send(t, queuedRequest("/window")+queuedRequest("/hold-b"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /window")
		assert.Equal(t, serverLine(t, server.httpServer), "holding /b")
		server.stopAndRead(t, "/stop-true", "stopped true", "bye-true")
		assert.Equal(t, serverLine(t, server.httpServer), "b aborted true")
		got := client.answer(t, 20*time.Second)
		assert.Check(t, got.err == nil && got.status == http.StatusOK && len(got.body) == wantBytes && leadingQ(got.body) == wantBytes,
			"queued answer beside an in-flight request: %s", got.note())
		assert.Check(t, !bytes.Contains(got.body, []byte("b-late")), "stop(true) delivered the in-flight handler's body")
		awaitExit(t, server.httpServer)
	})

	t.Run("sync_stop_true_keeps_returned_body", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1, "H14_SHAPE=sync")
		client := server.open(t)
		client.send(t, "GET /sync-true HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		assert.Equal(t, serverLine(t, server.httpServer), "sync-true handler returned")
		got := client.answer(t, 10*time.Second)
		assert.NilError(t, got.err)
		assert.Equal(t, got.status, http.StatusOK)
		assert.Equal(t, string(got.body), "sync-kept")
		awaitExit(t, server.httpServer)
	})

	t.Run("adopt_stop_true_keeps_returned_body", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 1)
		client := server.open(t)
		client.send(t, "GET /adopt-true HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		assert.Equal(t, serverLine(t, server.httpServer), "adopt-true handler returned")
		got := client.answer(t, 10*time.Second)
		assert.NilError(t, got.err)
		assert.Equal(t, got.status, http.StatusOK)
		assert.Equal(t, string(got.body), "adopt-kept")
		awaitExit(t, server.httpServer)
	})

	t.Run("http_extra_loops_queued_body", func(t *testing.T) {
		server := startQueuedStop(t, exe, false, 4)
		client := server.open(t)
		client.send(t, queuedRequest("/big"))
		assert.Equal(t, serverLine(t, server.httpServer), "answered /big")
		server.stopAndRead(t, "/stop", "stopped false", "bye")
		expectQueuedBody(t, client)
		awaitExit(t, server.httpServer)
	})
}
