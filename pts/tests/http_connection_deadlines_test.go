package tests

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

const (
	// Short enough that a missing clock cannot hide inside the read, long enough
	// that a millisecond timer is not an immediate close.
	connectionKeepAliveBudget = 400 * time.Millisecond
	connectionWriteBudget     = 400 * time.Millisecond
	connectionLatest          = 1200 * time.Millisecond
	connectionObservation     = 2200 * time.Millisecond
	connectionPhasePause      = 1200 * time.Millisecond
	connectionLargeBody       = 8 * 1024 * 1024
	// A correct absolute write budget still has almost all of this left after the
	// short unread gap, so a fast drain must succeed. An immediate close will not.
	connectionLongWriteBudget = 2 * time.Second
	connectionNotImmediate    = 150 * time.Millisecond
	// stop() is requested as soon as the answer is queued. The unread wait after
	// that is longer than connectionStopWriteBudget, so a timer that keeps running
	// across stop() cuts the body.
	connectionStopWriteBudget     = 1500 * time.Millisecond
	connectionStopUnreadAfter     = 2 * time.Second
	connectionKernelWriteBudget   = 800 * time.Millisecond
	connectionUnackedWriteBudget  = 5 * time.Second
	connectionUnackedKeepAlive    = 400 * time.Millisecond
	connectionUnackedHold         = 1200 * time.Millisecond
	connectionFollowerWriteBudget = 1500 * time.Millisecond
	connectionFollowerFirstLook   = 900 * time.Millisecond
)

// connectionKernelBody is a body the kernel socket buffers accept whole (so libuv's
// write queue drains to zero) while leaving >64 KiB unacknowledged in the server's
// Send-Q. On Linux with SO_RCVBUF=4096, client Recv-Q caps at ~4 KiB so 256 KiB leaves
// ~252 KiB in Send-Q. On macOS loopback, client Recv-Q absorbs ~303–319 KiB even with
// SO_RCVBUF=4096, so 416 KiB leaves ~97–113 KiB in Send-Q while still fitting inside
// macOS's Recv-Q + Send-Q floor (~431–463 KiB).
func connectionKernelBody() int {
	if runtime.GOOS == "darwin" {
		return 416 * 1024
	}
	return 256 * 1024
}

type connectionDeadlinePolicy struct {
	keepAlive time.Duration
	write     time.Duration
	// undefinedKeepAlive / undefinedWrite pass the property as undefined (the default).
	undefinedKeepAlive bool
	undefinedWrite     bool
}

type connectionEndpoint struct {
	resourceEndpoint
}

func startConnectionEndpoint(t *testing.T, exe string, secure bool, threads int, policy connectionDeadlinePolicy) connectionEndpoint {
	t.Helper()
	keepAlive := strconvMilliseconds(policy.keepAlive, policy.undefinedKeepAlive)
	write := strconvMilliseconds(policy.write, policy.undefinedWrite)
	env := []string{
		fmt.Sprintf("PTS_THREADS=%d", threads),
		"H14_REUSE_PORT=1",
		"H14_KEEPALIVE_TIMEOUT=" + keepAlive,
		"H14_WRITE_TIMEOUT=" + write,
		fmt.Sprintf("H14_MEDIUM_BYTES=%d", connectionKernelBody()),
	}
	protocol := "http"
	var config *tls.Config
	if secure {
		protocol = "https"
		certFile, keyFile, root := serverFiles(t, t.TempDir())
		env = append(env, "H14_TLS_CERT_FILE="+certFile, "H14_TLS_KEY_FILE="+keyFile)
		config = &tls.Config{RootCAs: pool(root.cert), ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}}
	}
	server, ports := startServer(t, exe, env...)
	assert.Equal(t, len(ports), 1)
	endpoint := connectionEndpoint{resourceEndpoint: resourceEndpoint{
		server: server, address: "127.0.0.1:" + ports[0], tlsConfig: config,
		client: &http.Client{Transport: &http.Transport{TLSClientConfig: config, DisableKeepAlives: true}, Timeout: 20 * time.Second},
		exited: make(chan error, 1),
	}}
	endpoint.base = protocol + "://" + endpoint.address
	go func() { endpoint.exited <- server.cmd.Wait() }()
	t.Cleanup(endpoint.client.CloseIdleConnections)
	return endpoint
}

func strconvMilliseconds(d time.Duration, undefined bool) string {
	if undefined {
		return "undefined"
	}
	return fmt.Sprintf("%d", d.Milliseconds())
}

func connectionMatrix(t *testing.T, run func(t *testing.T, secure bool, threads int)) {
	t.Helper()
	for _, threads := range []int{1, 4} {
		for _, secure := range []bool{false, true} {
			t.Run(fmt.Sprintf("threads=%d/TLS=%v", threads, secure), func(t *testing.T) {
				run(t, secure, threads)
			})
		}
	}
}

func waitConnection(t *testing.T, d time.Duration) {
	t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

// deadlineLink is one client connection. tcp is the kernel socket (TCP_INFO);
// conn is tcp or the TLS session on top of it.
type deadlineLink struct {
	tcp    net.Conn
	conn   net.Conn
	reader *bufio.Reader
}

func (endpoint connectionEndpoint) open(t *testing.T, smallWindow bool) *deadlineLink {
	t.Helper()
	dialer := net.Dialer{Timeout: 5 * time.Second}
	if smallWindow {
		dialer.Control = func(_, _ string, raw syscall.RawConn) error {
			var sockErr error
			if err := raw.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4096)
			}); err != nil {
				return err
			}
			return sockErr
		}
	}
	tcp, err := dialer.Dial("tcp", endpoint.address)
	assert.NilError(t, err)
	t.Cleanup(func() { _ = tcp.Close() })
	if endpoint.tlsConfig == nil {
		return &deadlineLink{tcp: tcp, conn: tcp, reader: bufio.NewReader(tcp)}
	}
	secured := tls.Client(tcp, endpoint.tlsConfig)
	assert.NilError(t, secured.HandshakeContext(t.Context()))
	assert.Assert(t, len(secured.ConnectionState().VerifiedChains) > 0, "HTTPS must verify the throwaway root")
	t.Cleanup(func() { _ = secured.Close() })
	return &deadlineLink{tcp: tcp, conn: secured, reader: bufio.NewReader(secured)}
}

func (link *deadlineLink) send(t *testing.T, raw string) {
	t.Helper()
	_, err := link.conn.Write([]byte(raw))
	assert.NilError(t, err)
}

func connectionRequest(path string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: loopback\r\n\r\n"
}

type connectionRead struct {
	status int
	body   []byte
	err    error
}

func (r connectionRead) note() string {
	return fmt.Sprintf("status %d, %d bytes, err %v", r.status, len(r.body), r.err)
}

func (link *deadlineLink) response(t *testing.T, wait time.Duration) connectionRead {
	t.Helper()
	if err := link.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return connectionRead{err: err}
	}
	response, err := http.ReadResponse(link.reader, nil)
	if err != nil {
		return connectionRead{err: err}
	}
	body, err := io.ReadAll(response.Body)
	status := response.StatusCode
	closeErr := response.Body.Close()
	if err == nil {
		err = closeErr
	}
	return connectionRead{status: status, body: body, err: err}
}

func wholeLargeBody(r connectionRead) bool {
	if r.err != nil || r.status != http.StatusOK || len(r.body) != connectionLargeBody {
		return false
	}
	for _, b := range r.body {
		if b != 'w' {
			return false
		}
	}
	return true
}

// peerClosed is a kernel-visible end (FIN or reset), not a userspace read.
func peerClosed(state uint8, err error) bool {
	if err == nil {
		return state != tcpEstablished
	}
	return true
}

func waitPeerClose(t *testing.T, tcp net.Conn, limit time.Duration) (elapsed time.Duration, closed bool, state uint8, sockErr error) {
	t.Helper()
	started := time.Now()
	deadline := started.Add(limit)
	for {
		state, sockErr = tcpInfoState(tcp)
		elapsed = time.Since(started)
		if peerClosed(state, sockErr) {
			return elapsed, true, state, sockErr
		}
		if !time.Now().Before(deadline) {
			return elapsed, false, state, nil
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-timer.C:
		case <-t.Context().Done():
			timer.Stop()
			t.Fatal(t.Context().Err())
		}
	}
}

func clearReadDeadline(t *testing.T, conn net.Conn) {
	t.Helper()
	assert.NilError(t, conn.SetReadDeadline(time.Time{}))
}

func extraAfterResponse(t *testing.T, link *deadlineLink) (int, error) {
	t.Helper()
	assert.NilError(t, link.conn.SetReadDeadline(time.Now().Add(100*time.Millisecond)))
	buf := make([]byte, 128)
	n, err := link.reader.Read(buf)
	if n < 0 {
		n = 0
	}
	return n, err
}

func readCompletedOK(t *testing.T, link *deadlineLink) {
	t.Helper()
	got := link.response(t, 5*time.Second)
	assert.NilError(t, got.err)
	assert.Equal(t, got.status, http.StatusOK)
	assert.Equal(t, string(got.body), "ok")
	assert.Equal(t, link.reader.Buffered(), 0, "bytes after a finished keep-alive response")
	clearReadDeadline(t, link.conn)
}

// checkIdleClose expects keepAliveTimeout to FIN or reset the connection after the
// response has drained, with no bytes of a later response, and not at once.
func checkIdleClose(t *testing.T, link *deadlineLink, budget, latest, observation time.Duration) {
	t.Helper()
	state, err := tcpInfoState(link.tcp)
	assert.NilError(t, err)
	assert.Equal(t, state, uint8(tcpEstablished), "the keep-alive response closed before the idle clock could start")
	elapsed, closed, state, sockErr := waitPeerClose(t, link.tcp, observation)
	n, readErr := extraAfterResponse(t, link)
	t.Logf("idle keep-alive: elapsed=%s closed=%v state=%d sock=%v extra=%d read_err=%v", elapsed, closed, state, sockErr, n, readErr)
	assert.Check(t, closed, "idle keep-alive stayed open past keepAliveTimeout: still established after %s (state=%d extra=%d read_err=%v)", elapsed, state, n, readErr)
	assert.Check(t, n == 0, "idle close must not send a next response: %d bytes, err=%v", n, readErr)
	assert.Check(t, elapsed >= budget/2, "keepAliveTimeout uses milliseconds, not an immediate close: %s", elapsed)
	assert.Check(t, elapsed < latest, "keepAliveTimeout was not enforced: %s >= %s", elapsed, latest)
}

// TestHTTPServerKeepAliveTimeoutClosesIdleConnection is H14b3's idle clock.
// A short keepAliveTimeout must close a connection that has nothing left queued
// and has not started another request.
func TestHTTPServerKeepAliveTimeoutClosesIdleConnection(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			keepAlive: connectionKeepAliveBudget,
		})
		defer endpoint.stop(t)
		link := endpoint.open(t, false)
		link.send(t, connectionRequest("/ok"))
		readCompletedOK(t, link)
		checkIdleClose(t, link, connectionKeepAliveBudget, connectionLatest, connectionObservation)
	})
}

// TestHTTPServerKeepAliveTimeoutDefaultsToFiveSeconds is the omission case:
// keepAliveTimeout defaults to 5000 ms and writeTimeout stays off. One HTTP
// listener, not the matrix. A close before 4s is not that default; a connection
// still open at 8s means the default was not applied.
func TestHTTPServerKeepAliveTimeoutDefaultsToFiveSeconds(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	endpoint := startConnectionEndpoint(t, exe, false, 1, connectionDeadlinePolicy{
		undefinedKeepAlive: true,
		undefinedWrite:     true,
	})
	defer endpoint.stop(t)
	link := endpoint.open(t, false)
	link.send(t, connectionRequest("/ok"))
	readCompletedOK(t, link)
	checkIdleClose(t, link, 8*time.Second, 8*time.Second, 9*time.Second)
}

// TestHTTPServerWriteTimeoutClosesUnreadResponse is H14b3's slow-reader clock.
// The client does not read a queued 8 MiB answer. A positive writeTimeout must
// close that connection before the whole body can be delivered.
func TestHTTPServerWriteTimeoutClosesUnreadResponse(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			write: connectionWriteBudget,
		})
		defer endpoint.stop(t)
		link := endpoint.open(t, true)
		link.send(t, connectionRequest("/large"))
		waitConnection(t, connectionLatest)
		got := link.response(t, 20*time.Second)
		t.Logf("writeTimeout slow reader: unread=%s then %s", connectionLatest, got.note())
		assert.Check(t, len(got.body) < connectionLargeBody && got.err != nil && !isTimeout(got.err),
			"slow reader was not cut: received %d/%d bytes after staying unread for %s (%s)",
			len(got.body), connectionLargeBody, connectionLatest, got.note())
	})
}

// TestHTTPServerConnectionDeadlineOptionsValidateBeforeListening checks D-231's
// integer range. 0 and omission are accepted. Anything else is a RangeError that
// names the option, thrown before listen.
func TestHTTPServerConnectionDeadlineOptionsValidateBeforeListening(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	assert.NilError(t, err)
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	result := execute(t, ".", []string{
		"PTS_THREADS=1",
		"H14_CONN_VALIDATE=1",
		fmt.Sprintf("H14_CONN_OCCUPIED_PORT=%d", port),
	}, exe)
	t.Logf("connection option validation: exit=%d stdout=%q stderr=%q", result.exitCode, result.stdout, result.stderr)
	assert.Equal(t, result.exitCode, 0, "stderr=%s", result.stderr)
	assert.Equal(t, result.stderr, "")
	var expected []string
	for _, name := range []string{"keepAliveTimeout", "writeTimeout"} {
		for _, label := range []string{"undefined", "zero", "negative-zero", "one", "maximum"} {
			expected = append(expected, name+" "+label+" accepted")
		}
		for _, label := range []string{"negative", "fraction", "nan", "infinity", "negative-infinity", "above-maximum", "unsafe-integer", "before-listening"} {
			expected = append(expected, name+" "+label+" true true")
		}
	}
	expected = append(expected, "omitted accepted")
	got := splitLines(result.stdout)
	assert.Assert(t, len(got) == len(expected), "stdout lines=%d want=%d\n%s", len(got), len(expected), result.stdout)
	for i, want := range expected {
		if len(want) >= len(" accepted") && want[len(want)-len(" accepted"):] == " accepted" {
			assert.Check(t, got[i] == want, "accepted value was rejected: got %q", got[i])
		} else {
			assert.Check(t, got[i] == want, "invalid option was accepted: got %q want %q", got[i], want)
		}
	}
}

func splitLines(stdout string) []string {
	if stdout == "" {
		return nil
	}
	if stdout[len(stdout)-1] == '\n' {
		stdout = stdout[:len(stdout)-1]
	}
	lines := make([]string, 0, 32)
	start := 0
	for i := 0; i < len(stdout); i++ {
		if stdout[i] == '\n' {
			lines = append(lines, stdout[start:i])
			start = i + 1
		}
	}
	return append(lines, stdout[start:])
}

// TestHTTPServerConnectionDeadlineExclusions are the phases these clocks must not cut:
// an incomplete body, a running handler, a response that is still queued, and a
// connection that has already received the next request's first byte.
func TestHTTPServerConnectionDeadlineExclusions(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			keepAlive: connectionKeepAliveBudget,
		})
		defer endpoint.stop(t)
		t.Run("incomplete_body", func(t *testing.T) {
			link := endpoint.open(t, false)
			link.send(t, "POST /echo HTTP/1.1\r\nHost: loopback\r\nContent-Length: 2\r\n\r\na")
			waitConnection(t, connectionPhasePause)
			link.send(t, "b")
			got := link.response(t, 5*time.Second)
			assert.NilError(t, got.err)
			assert.Equal(t, got.status, http.StatusOK)
			assert.Equal(t, string(got.body), "ab", "keepAliveTimeout closed an incomplete body")
		})
		t.Run("slow_handler", func(t *testing.T) {
			link := endpoint.open(t, false)
			link.send(t, connectionRequest("/slow"))
			got := link.response(t, 5*time.Second)
			assert.NilError(t, got.err)
			assert.Equal(t, string(got.body), "slow:false", "keepAliveTimeout closed a running handler: %s", got.note())
		})
		t.Run("queued_large_answer", func(t *testing.T) {
			link := endpoint.open(t, true)
			link.send(t, connectionRequest("/large"))
			waitConnection(t, connectionPhasePause)
			got := link.response(t, 20*time.Second)
			assert.Check(t, wholeLargeBody(got), "keepAliveTimeout cut a response that was still queued: %s", got.note())
		})
		t.Run("partial_head_stops_idle_close", func(t *testing.T) {
			link := endpoint.open(t, false)
			link.send(t, connectionRequest("/ok"))
			readCompletedOK(t, link)
			link.send(t, "G")
			waitConnection(t, connectionPhasePause)
			link.send(t, "ET /ok HTTP/1.1\r\nHost: loopback\r\n\r\n")
			got := link.response(t, 5*time.Second)
			assert.NilError(t, got.err, "the first byte of the next request did not keep the connection: %s", got.note())
			assert.Equal(t, got.status, http.StatusOK)
			assert.Equal(t, string(got.body), "ok")
		})
	})
}

// TestHTTPServerWriteTimeoutZeroKeepsLargeBody: 0 leaves today's backpressure.
// An unread 8 MiB answer is still delivered whole when the client finally reads.
func TestHTTPServerWriteTimeoutZeroKeepsLargeBody(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{})
		defer endpoint.stop(t)
		link := endpoint.open(t, true)
		link.send(t, connectionRequest("/large"))
		waitConnection(t, connectionPhasePause)
		got := link.response(t, 20*time.Second)
		t.Logf("writeTimeout 0: %s", got.note())
		assert.Check(t, wholeLargeBody(got), "writeTimeout 0 cut a large body: %s", got.note())
	})
}

// TestHTTPServerWriteTimeoutDoesNotCloseImmediately reads before a positive
// budget can fire. The whole body must arrive. An immediate close fails this.
func TestHTTPServerWriteTimeoutDoesNotCloseImmediately(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			write: connectionLongWriteBudget,
		})
		defer endpoint.stop(t)
		link := endpoint.open(t, true)
		link.send(t, connectionRequest("/large"))
		waitConnection(t, connectionNotImmediate)
		got := link.response(t, 20*time.Second)
		t.Logf("writeTimeout not immediate: unread=%s %s", connectionNotImmediate, got.note())
		assert.Check(t, wholeLargeBody(got), "writeTimeout closed before its budget: %s", got.note())
	})
}

// TestHTTPServerStopFinishesQueuedBodyUnderWriteTimeout is H14b1 under a short
// writeTimeout: stop(false) still writes the queued answer, and the timer must
// not cut it while that answer drains. The client does not read until the
// budget would already have fired.
func TestHTTPServerStopFinishesQueuedBodyUnderWriteTimeout(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			write: connectionStopWriteBudget,
		})
		link := endpoint.open(t, true)
		link.send(t, connectionRequest("/large"))
		assert.Equal(t, serverLine(t, endpoint.server), "queued /large")
		stop := endpoint.open(t, false)
		stop.send(t, "GET /stop HTTP/1.1\r\nHost: loopback\r\nConnection: close\r\n\r\n")
		assert.Equal(t, serverLine(t, endpoint.server), "stopped false")
		bye := stop.response(t, 5*time.Second)
		assert.NilError(t, bye.err)
		assert.Equal(t, string(bye.body), "bye")
		waitConnection(t, connectionStopUnreadAfter)
		got := link.response(t, 20*time.Second)
		t.Logf("stop(false) under writeTimeout %s, unread after stop %s: %s", connectionStopWriteBudget, connectionStopUnreadAfter, got.note())
		assert.Check(t, wholeLargeBody(got), "writeTimeout cut a queued body after stop(false): %s", got.note())
		select {
		case err := <-endpoint.exited:
			assert.NilError(t, err, "stderr=%s", endpoint.server.stderr)
		case <-time.After(15 * time.Second):
			t.Fatal("server did not exit after stop(false)")
		}
		assert.Equal(t, endpoint.server.stderr.String(), "")
	})
}

// parseDarwinNetstatPeer reads the server TCP row from macOS `netstat -an -p tcp`.
// ESTABLISHED is normalised to ESTAB to match Linux ss output.
func parseDarwinNetstatPeer(raw, localAddr, foreignAddr string) (state string, sendQ int) {
	for _, row := range strings.Split(raw, "\n") {
		fields := strings.Fields(row)
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "tcp") {
			continue
		}
		if fields[3] != localAddr || fields[4] != foreignAddr {
			continue
		}
		q, conv := strconv.Atoi(fields[2])
		if conv != nil {
			continue
		}
		if len(fields) >= 6 {
			state = fields[5]
			if state == "ESTABLISHED" {
				state = "ESTAB"
			}
		}
		return state, q
	}
	return "", 0
}

func TestParseDarwinNetstatPeer(t *testing.T) {
	t.Parallel()
	sample := strings.Join([]string{
		"Active Internet connections (including servers)",
		"Proto Recv-Q Send-Q  Local Address          Foreign Address        (state)",
		"tcp4       0      0  127.0.0.1.51234        *.*                    LISTEN",
		"tcp4    4096      0  127.0.0.1.51235        127.0.0.1.51234        ESTABLISHED",
		"tcp4       0 131072  127.0.0.1.51234        127.0.0.1.51235        ESTABLISHED",
		"tcp4       0 131073  127.0.0.1.51234        127.0.0.1.51236        FIN_WAIT_1",
		"tcp4       0      0  127.0.0.1.51234        127.0.0.1.51237",
	}, "\n")
	state, q := parseDarwinNetstatPeer(sample, "127.0.0.1.51234", "127.0.0.1.51235")
	assert.Equal(t, state, "ESTAB")
	assert.Equal(t, q, 131072)

	state, q = parseDarwinNetstatPeer(sample, "127.0.0.1.51234", "127.0.0.1.51236")
	assert.Equal(t, state, "FIN_WAIT_1")
	assert.Equal(t, q, 131073)

	state, q = parseDarwinNetstatPeer(sample, "127.0.0.1.51234", "127.0.0.1.51237")
	assert.Equal(t, state, "")
	assert.Equal(t, q, 0)

	state, q = parseDarwinNetstatPeer(sample, "127.0.0.1.51234", "127.0.0.1.59999")
	assert.Equal(t, state, "")
	assert.Equal(t, q, 0)
}

func collectServerLines(lines <-chan string, d time.Duration) []string {
	timer := time.NewTimer(d)
	defer timer.Stop()
	var got []string
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return got
			}
			got = append(got, line)
		case <-timer.C:
			return got
		}
	}
}

func hasLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

func watchServerLines(server *httpServer) <-chan string {
	lines := make(chan string, 16)
	go func() {
		for server.lines.Scan() {
			lines <- server.lines.Text()
		}
		close(lines)
	}()
	return lines
}

// TestHTTPServerWriteTimeoutClosesUnreadKernelBufferedResponse is the hole in
// TestHTTPServerWriteTimeoutClosesUnreadResponse: a body that fits in the socket
// buffer leaves libuv's queue at once. writeTimeout must still close the server
// socket while the client has not read it.
func TestHTTPServerWriteTimeoutClosesUnreadKernelBufferedResponse(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			write: connectionKernelWriteBudget,
		})
		defer endpoint.stop(t)
		link := endpoint.open(t, true)
		link.send(t, connectionRequest("/medium"))
		waitConnection(t, connectionObservation)
		state, sendQ, raw := serverPeerSnapshot(t, link.tcp)
		t.Logf("kernel-buffered %d bytes, writeTimeout %s: state=%s sendq=%d\n%s", connectionKernelBody(), connectionKernelWriteBudget, state, sendQ, raw)
		assert.Check(t, state != "ESTAB", "writeTimeout left an unacked response established: state=%s sendq=%d", state, sendQ)
	})
}

// TestHTTPServerKeepAliveTimeoutWaitsUntilKernelTakesResponse: keepAliveTimeout
// must not start while the kernel still holds the response. writeTimeout is long
// enough that only the idle clock could close the socket during the hold.
func TestHTTPServerKeepAliveTimeoutWaitsUntilKernelTakesResponse(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			keepAlive: connectionUnackedKeepAlive,
			write:     connectionUnackedWriteBudget,
		})
		defer endpoint.stop(t)
		link := endpoint.open(t, true)
		sent := time.Now()
		link.send(t, connectionRequest("/medium"))
		waitConnection(t, 150*time.Millisecond)
		earlyState, earlyQ, earlyRaw := serverPeerSnapshot(t, link.tcp)
		t.Logf("before idle budget: state=%s sendq=%d\n%s", earlyState, earlyQ, earlyRaw)
		assert.Check(t, earlyQ > 64*1024, "the kernel did not hold the response; an idle close would be ambiguous: state=%s sendq=%d", earlyState, earlyQ)
		remain := connectionUnackedHold - time.Since(sent)
		if remain > 0 {
			waitConnection(t, remain)
		}
		state, sendQ, raw := serverPeerSnapshot(t, link.tcp)
		t.Logf("after %s with keepAlive %s and writeTimeout %s: state=%s sendq=%d\n%s", time.Since(sent), connectionUnackedKeepAlive, connectionUnackedWriteBudget, state, sendQ, raw)
		assert.Check(t, state == "ESTAB", "keepAliveTimeout closed a response the kernel still held: state=%s sendq=%d", state, sendQ)
	})
}

// TestHTTPServerWriteTimeoutDoesNotDispatchUnackedFollower: a pipelined request
// behind a response the kernel has not acknowledged must not run. The client
// never reads, so the follower must still be undispatched after the write budget.
func TestHTTPServerWriteTimeoutDoesNotDispatchUnackedFollower(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "connection_deadlines")
	connectionMatrix(t, func(t *testing.T, secure bool, threads int) {
		endpoint := startConnectionEndpoint(t, exe, secure, threads, connectionDeadlinePolicy{
			write: connectionFollowerWriteBudget,
		})
		defer endpoint.stop(t)
		lines := watchServerLines(endpoint.server)
		link := endpoint.open(t, true)
		link.send(t, connectionRequest("/medium")+connectionRequest("/follower"))
		got := collectServerLines(lines, connectionFollowerFirstLook)
		got = append(got, collectServerLines(lines, connectionObservation-connectionFollowerFirstLook)...)
		t.Logf("follower while unacked: %q", got)
		assert.Check(t, hasLine(got, "queued /medium"), "the medium response was not queued: %q", got)
		assert.Check(t, !hasLine(got, "dispatched /follower"), "a pipelined follower ran while the response was still unacked: %q", got)
	})
}
