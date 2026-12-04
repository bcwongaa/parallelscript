package tests

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

const capAttempt = 3 * time.Second

// closedNotTimeout is a peer that hung up. A deadline is a failure: the cap
// must accept and close, not leave the client waiting.
func closedNotTimeout(err error) bool {
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ETIMEDOUT) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	return true
}

type capServer struct {
	server    *httpServer
	address   string
	tlsConfig *tls.Config
	fetches   atomic.Int32
	drained   chan struct{}
}

func startCapServer(t *testing.T, exe string, secure bool, threads int, max *int, extra ...string) *capServer {
	t.Helper()
	env := []string{
		fmt.Sprintf("PTS_THREADS=%d", threads),
		"H14_REUSE_PORT=1",
	}
	env = append(env, extra...)
	if max != nil {
		env = append(env, fmt.Sprintf("H14_MAX_CONNECTIONS=%d", *max))
	}
	var config *tls.Config
	if secure {
		certFile, keyFile, root := serverFiles(t, t.TempDir())
		env = append(env, "H14_TLS_CERT_FILE="+certFile, "H14_TLS_KEY_FILE="+keyFile)
		config = &tls.Config{RootCAs: pool(root.cert), ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}}
	}
	server, ports := startServer(t, exe, env...)
	assert.Equal(t, len(ports), 1)
	started := &capServer{server: server, address: "127.0.0.1:" + ports[0], tlsConfig: config, drained: make(chan struct{})}
	go func() {
		defer close(started.drained)
		for server.lines.Scan() {
			if path, ok := strings.CutPrefix(server.lines.Text(), "fetch "); ok && path != "/stop-true" {
				started.fetches.Add(1)
			}
		}
	}()
	return started
}

func capOf(n int) *int { return &n }

func (s *capServer) awaitFetches(t *testing.T, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for s.fetches.Load() != want {
		if time.Now().After(deadline) || t.Context().Err() != nil {
			t.Fatalf("fetch count = %d, want %d", s.fetches.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// noExtraFetches fails if a refused connection still reached fetch.
func (s *capServer) noExtraFetches(t *testing.T, want int32) {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	assert.Equal(t, s.fetches.Load(), want, "a connection past the cap reached fetch")
}

func (s *capServer) stopOn(t *testing.T, link *capLink) {
	t.Helper()
	status, body, err := link.roundTrip(t, "/stop-true")
	assert.NilError(t, err)
	assert.Equal(t, status, http.StatusOK)
	assert.Equal(t, body, "bye")
	awaitExit(t, s.server)
	<-s.drained
	assert.Equal(t, s.server.stderr.String(), "", "server stderr")
}

type capLink struct {
	tcp    net.Conn
	conn   net.Conn
	reader *bufio.Reader
}

func dialCapTCP(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, capAttempt)
	assert.NilError(t, err, "TCP connect must succeed; a full cap still accepts, then closes")
	return conn
}

func (s *capServer) open(t *testing.T) *capLink {
	t.Helper()
	tcp := dialCapTCP(t, s.address)
	t.Cleanup(func() { _ = tcp.Close() })
	if s.tlsConfig == nil {
		return &capLink{tcp: tcp, conn: tcp, reader: bufio.NewReader(tcp)}
	}
	secured := tls.Client(tcp, s.tlsConfig)
	assert.NilError(t, secured.SetDeadline(time.Now().Add(capAttempt)))
	assert.NilError(t, secured.Handshake())
	assert.Assert(t, len(secured.ConnectionState().VerifiedChains) > 0, "HTTPS must verify the throwaway root")
	return &capLink{tcp: tcp, conn: secured, reader: bufio.NewReader(secured)}
}

func (link *capLink) roundTrip(t *testing.T, path string) (int, string, error) {
	t.Helper()
	if err := link.conn.SetDeadline(time.Now().Add(capAttempt)); err != nil {
		return 0, "", err
	}
	if _, err := io.WriteString(link.conn, "GET "+path+" HTTP/1.1\r\nHost: loopback\r\n\r\n"); err != nil {
		return 0, "", err
	}
	response, err := http.ReadResponse(link.reader, nil)
	if err != nil {
		return 0, "", err
	}
	body, err := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if err == nil {
		err = closeErr
	}
	return response.StatusCode, string(body), err
}

func (link *capLink) mustOK(t *testing.T) {
	t.Helper()
	status, body, err := link.roundTrip(t, "/ok")
	assert.NilError(t, err)
	assert.Equal(t, status, http.StatusOK)
	assert.Equal(t, body, "ok")
}

// refused expects one connection past the cap: TCP connect works, then the peer
// closes with no HTTP response and, for HTTPS, no completed handshake.
func (s *capServer) refused(t *testing.T) {
	t.Helper()
	tcp := dialCapTCP(t, s.address)
	defer tcp.Close()
	assert.NilError(t, tcp.SetDeadline(time.Now().Add(capAttempt)))
	if s.tlsConfig != nil {
		secured := tls.Client(tcp, s.tlsConfig)
		err := secured.Handshake()
		assert.Check(t, closedNotTimeout(err), "HTTPS past the cap must fail the handshake because the connection closed, not time out: %v", err)
		return
	}
	_, werr := io.WriteString(tcp, "GET /refused HTTP/1.1\r\nHost: loopback\r\n\r\n")
	response, rerr := http.ReadResponse(bufio.NewReader(tcp), nil)
	if response != nil {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 256))
		_ = response.Body.Close()
		t.Fatalf("past the cap returned HTTP %d %q", response.StatusCode, body)
	}
	err := rerr
	if werr != nil {
		err = werr
	}
	assert.Check(t, closedNotTimeout(err), "past the cap must close with no HTTP response, not stay open: write=%v read=%v", werr, rerr)
}

// untilServed retries until a connection is actually served. A close frees the
// place only once that connection's loop has run the close callback. A full
// cap closes the new connection; a deadline means it was accepted and then left open.
func (s *capServer) untilServed(t *testing.T) *capLink {
	t.Helper()
	var link *capLink
	eventually(t, 5*time.Second, func() bool {
		tcp, err := net.DialTimeout("tcp", s.address, capAttempt)
		if err != nil {
			return false
		}
		candidate, serveErr := s.classify(tcp, "/again")
		if serveErr != nil {
			_ = tcp.Close()
			if !closedNotTimeout(serveErr) {
				t.Fatalf("connection was accepted and then left open: %v", serveErr)
			}
			return false
		}
		link = candidate
		return true
	}, "a closed connection did not free a place under the cap")
	t.Cleanup(func() { _ = link.tcp.Close() })
	return link
}

// classify serves path on an already-dialed connection, or returns the reason it
// was not served. A non-nil error is a peer close, a timeout, or a bad response.
func (s *capServer) classify(tcp net.Conn, path string) (*capLink, error) {
	if err := tcp.SetDeadline(time.Now().Add(capAttempt)); err != nil {
		return nil, err
	}
	conn := net.Conn(tcp)
	if s.tlsConfig != nil {
		secured := tls.Client(tcp, s.tlsConfig)
		if err := secured.Handshake(); err != nil {
			return nil, err
		}
		conn = secured
	}
	link := &capLink{tcp: tcp, conn: conn, reader: bufio.NewReader(conn)}
	if _, err := io.WriteString(link.conn, "GET "+path+" HTTP/1.1\r\nHost: loopback\r\n\r\n"); err != nil {
		return nil, err
	}
	response, err := http.ReadResponse(link.reader, nil)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || string(body) != "ok" {
		return nil, fmt.Errorf("HTTP %d %q", response.StatusCode, body)
	}
	return link, nil
}

// burst dials n connections before reading any of them, then counts how many
// were served. The rest must have been accepted and closed.
func (s *capServer) burst(t *testing.T, n int) (served []*capLink, refused int) {
	t.Helper()
	conns := make([]net.Conn, n)
	for i := range conns {
		conns[i] = dialCapTCP(t, s.address)
		conn := conns[i]
		t.Cleanup(func() { _ = conn.Close() })
	}
	for _, tcp := range conns {
		link, err := s.classify(tcp, "/ok")
		if err == nil {
			served = append(served, link)
			continue
		}
		if !closedNotTimeout(err) || strings.HasPrefix(err.Error(), "HTTP ") {
			t.Fatalf("a connection past the cap was not closed: %v", err)
		}
		refused++
	}
	return served, refused
}

func capMatrix(t *testing.T, run func(t *testing.T, secure bool, threads int)) {
	t.Helper()
	for _, threads := range []int{1, 4} {
		for _, secure := range []bool{false, true} {
			t.Run(fmt.Sprintf("threads=%d/TLS=%v", threads, secure), func(t *testing.T) {
				run(t, secure, threads)
			})
		}
	}
}

// TestHTTPServerMaxConnectionsValidateBeforeListening checks D-237's integer
// gate. 0 and omission are accepted. Anything else is a RangeError that names
// maxConnections, not a timeout, and it is thrown before listen.
func TestHTTPServerMaxConnectionsValidateBeforeListening(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "max_connections")
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	assert.NilError(t, err)
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	result := execute(t, ".", []string{
		"PTS_THREADS=1",
		"H14_CAP_VALIDATE=1",
		fmt.Sprintf("H14_CAP_OCCUPIED_PORT=%d", port),
	}, exe)
	t.Logf("maxConnections validation: exit=%d stdout=%q stderr=%q", result.exitCode, result.stdout, result.stderr)
	assert.Equal(t, result.exitCode, 0, "stderr=%s", result.stderr)
	assert.Equal(t, result.stderr, "")
	var expected []string
	for _, label := range []string{"undefined", "zero", "negative-zero", "one", "maximum"} {
		expected = append(expected, "maxConnections "+label+" accepted")
	}
	for _, label := range []string{"negative", "fraction", "nan", "infinity", "negative-infinity", "above-maximum", "unsafe-integer", "before-listening"} {
		expected = append(expected, "maxConnections "+label+" true true false")
	}
	expected = append(expected, "occupied false true false", "omitted accepted")
	assert.DeepEqual(t, splitLines(result.stdout), expected)
}

// TestHTTPServerMaxConnectionsEnforced is one place per open connection.
// Two requests on one keep-alive connection hold one place. A further
// connection is accepted and closed with no request and no TLS handshake.
// Closing the held one frees the place.
func TestHTTPServerMaxConnectionsEnforced(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "max_connections")
	capMatrix(t, func(t *testing.T, secure bool, threads int) {
		server := startCapServer(t, exe, secure, threads, capOf(1))
		held := server.open(t)
		held.mustOK(t)
		held.mustOK(t)
		server.awaitFetches(t, 2)
		for range 7 {
			server.refused(t)
		}
		server.noExtraFetches(t, 2)
		assert.NilError(t, held.conn.Close())
		freed := server.untilServed(t)
		server.awaitFetches(t, 3)
		server.stopOn(t, freed)
	})
}

// TestHTTPServerMaxConnectionsAreGlobal is one cap for every loop, not one
// per loop. Eight simultaneous connections on four loops, with a cap of two,
// serve two and close six. A per-loop cap of two would serve up to eight.
func TestHTTPServerMaxConnectionsAreGlobal(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "max_connections")
	capMatrix(t, func(t *testing.T, secure bool, threads int) {
		server := startCapServer(t, exe, secure, threads, capOf(2))
		served, refused := server.burst(t, 8)
		assert.Equal(t, len(served), 2, "connections served")
		assert.Equal(t, refused, 6, "connections closed past the cap")
		server.awaitFetches(t, 2)
		server.noExtraFetches(t, 2)
		assert.NilError(t, served[0].conn.Close())
		freed := server.untilServed(t)
		server.awaitFetches(t, 3)
		server.refused(t)
		server.noExtraFetches(t, 3)
		served[1].mustOK(t)
		server.awaitFetches(t, 4)
		server.stopOn(t, freed)
	})
}

// TestHTTPServerMaxConnectionsUnlimited is omission and an explicit 0: both
// mean no cap, including across loops.
func TestHTTPServerMaxConnectionsUnlimited(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "max_connections")
	for _, max := range []*int{nil, capOf(0)} {
		name := "omitted"
		if max != nil {
			name = "zero"
		}
		t.Run(name, func(t *testing.T) {
			capMatrix(t, func(t *testing.T, secure bool, threads int) {
				server := startCapServer(t, exe, secure, threads, max)
				links := make([]*capLink, 8)
				for i := range links {
					links[i] = server.open(t)
				}
				for _, link := range links {
					_, err := io.WriteString(link.conn, "GET /ok HTTP/1.1\r\nHost: loopback\r\n\r\n")
					assert.NilError(t, err)
				}
				for _, link := range links {
					assert.NilError(t, link.conn.SetReadDeadline(time.Now().Add(capAttempt)))
					response, err := http.ReadResponse(link.reader, nil)
					assert.NilError(t, err)
					body, err := io.ReadAll(response.Body)
					assert.NilError(t, err)
					assert.NilError(t, response.Body.Close())
					assert.Equal(t, response.StatusCode, http.StatusOK)
					assert.Equal(t, string(body), "ok")
				}
				server.awaitFetches(t, 8)
				server.stopOn(t, links[0])
			})
		})
	}
}

// TestHTTPServerMaxConnectionsReleaseResources bursts past a cap of one.
// Refused connections must drop their descriptors, and resident memory must
// not grow without bound. The connection that held the place still answers.
func TestHTTPServerMaxConnectionsReleaseResources(t *testing.T) {
	t.Parallel()
	exe := buildShared(t, "max_connections")
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("TLS=%v", secure), func(t *testing.T) {
			server := startCapServer(t, exe, secure, 4, capOf(1))
			held := server.open(t)
			held.mustOK(t)
			server.awaitFetches(t, 1)
			pid := server.server.cmd.Process.Pid
			baselineFiles := classifyFiles(t, pid)
			baselineRSS := residentMB(t, pid)
			for batch := 0; batch < 4; batch++ {
				for range 16 {
					server.refused(t)
				}
				awaitConnectionFiles(t, pid, baselineFiles, 4) // one libuv spare per loop; this server has four
			}
			growth := residentMB(t, pid) - baselineRSS
			t.Logf("refused connections: TLS=%v files_before=%s files_after=%s rss_growth_mb=%.3f", secure, baselineFiles, classifyFiles(t, pid), growth)
			assert.Check(t, growth < 16, "64 refused connections retained too much resident memory: %.3f MiB", growth)
			held.mustOK(t)
			server.stopOn(t, held)
		})
	}
}

// TestHTTPServerMaxConnectionsUnderSanitizer runs the accept-then-close path
// under AddressSanitizer and UndefinedBehaviorSanitizer.
func TestHTTPServerMaxConnectionsUnderSanitizer(t *testing.T) {
	t.Parallel()
	source, err := filepath.Abs(filepath.Join("http", "max_connections.pts"))
	assert.NilError(t, err)
	exe := buildSanitized(t, source)
	// Worker loops and libuv's accept queue live until the process does. Every other
	// HTTP sanitizer run turns leak detection off; heap and undefined-behavior errors stay on.
	server := startCapServer(t, exe, false, 4, capOf(1), "ASAN_OPTIONS=detect_leaks=0:detect_stack_use_after_return=0", "UBSAN_OPTIONS=halt_on_error=1")
	held := server.open(t)
	held.mustOK(t)
	for range 16 {
		server.refused(t)
	}
	server.awaitFetches(t, 1)
	server.noExtraFetches(t, 1)
	assert.NilError(t, held.conn.Close())
	freed := server.untilServed(t)
	server.stopOn(t, freed)
	combined := server.server.stderr.String()
	assert.Assert(t, !strings.Contains(combined, "Sanitizer") && !strings.Contains(combined, "runtime error:"), combined)
}
