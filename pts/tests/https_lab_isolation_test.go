package tests

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

const tlsLabIsolationTimeout = 5 * time.Second
const tlsLabIsolationBody = "n 31"

type tlsLabListenFunc = func(string, string) (net.Listener, error)

type tlsLabIsolationIdentity struct {
	certificate tls.Certificate
	client      *tls.Config
}

func newTLSLabIsolationIdentity(t *testing.T) tlsLabIsolationIdentity {
	t.Helper()
	// A TCP availability probe would recreate the exposure these tests cover.
	probe, err := net.ListenPacket("udp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	_ = probe.Close()
	root := newAuthority(t, "TLS lab isolation root", "p256", nil, nil)
	roots := x509.NewCertPool()
	roots.AddCert(root.cert)
	return tlsLabIsolationIdentity{
		certificate: serverCert(t, root, "p256", nil),
		client:      &tls.Config{RootCAs: roots, ServerName: "localhost", NextProtos: []string{"http/1.1"}},
	}
}

func serveTLSLabIsolation(t *testing.T, listener net.Listener, identity tlsLabIsolationIdentity) {
	t.Helper()
	config := &tls.Config{Certificates: []tls.Certificate{identity.certificate}, NextProtos: []string{"http/1.1"}}
	serve(t, tls.NewListener(listener, config), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, tlsLabIsolationBody)
	}))
}

type tlsLabIsolationResponse struct {
	body string
	err  error
}

type tlsLabHelloConn struct {
	net.Conn
	written chan struct{}
	once    sync.Once
}

func (conn *tlsLabHelloConn) Write(bytes []byte) (int, error) {
	n, err := conn.Conn.Write(bytes)
	if n > 0 {
		conn.once.Do(func() { close(conn.written) })
	}
	return n, err
}

// Like fetch's address fallback, a failed connect tries the next address, but a TLS
// failure after a successful connect ends the request instead of changing its peer.
func requestTLSLabIsolation(addresses []string, config *tls.Config, firstConnected chan<- bool, helloWritten chan struct{}) tlsLabIsolationResponse {
	var lastError error
	for i, address := range addresses {
		conn, err := net.DialTimeout("tcp", address, tlsLabIsolationTimeout)
		if i == 0 && firstConnected != nil {
			firstConnected <- err == nil
		}
		if err != nil {
			lastError = err
			continue
		}
		defer conn.Close()
		if err = conn.SetDeadline(time.Now().Add(tlsLabIsolationTimeout)); err != nil {
			return tlsLabIsolationResponse{err: err}
		}
		if i == 0 && helloWritten != nil {
			conn = &tlsLabHelloConn{Conn: conn, written: helloWritten}
		}
		secure := tls.Client(conn, config.Clone())
		if err = secure.Handshake(); err != nil {
			return tlsLabIsolationResponse{err: fmt.Errorf("TLS on %s: %w", address, err)}
		}
		if _, err = io.WriteString(secure, "GET /n/31 HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
			return tlsLabIsolationResponse{err: err}
		}
		response, err := http.ReadResponse(bufio.NewReader(secure), &http.Request{Method: "GET"})
		if err != nil {
			return tlsLabIsolationResponse{err: err}
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err == nil && response.StatusCode != http.StatusOK {
			err = fmt.Errorf("HTTP status %d", response.StatusCode)
		}
		return tlsLabIsolationResponse{body: string(body), err: err}
	}
	return tlsLabIsolationResponse{err: fmt.Errorf("no localhost address connected: %w", lastError)}
}

func checkTLSLabIsolationResponse(t *testing.T, response tlsLabIsolationResponse) {
	t.Helper()
	if response.err != nil {
		t.Errorf("verified existing server must answer: %v", response.err)
		return
	}
	if response.body != tlsLabIsolationBody {
		t.Errorf("body = %q, want %q", response.body, tlsLabIsolationBody)
	}
}

func awaitTLSLabIsolation[T any](t *testing.T, event <-chan T) T {
	t.Helper()
	select {
	case value := <-event:
		return value
	case <-time.After(tlsLabIsolationTimeout):
		t.Fatal("timed out waiting for controlled TLS lab event")
		var zero T
		return zero
	}
}

func checkTLSLabIPv6AllocationIsolation(t *testing.T, allocate func(*testing.T, tlsLabListenFunc)) {
	t.Helper()
	identity := newTLSLabIsolationIdentity(t)
	existing := listen(t, "127.0.0.1:0")
	serveTLSLabIsolation(t, existing, identity)
	ipv4 := "127.0.0.1:" + port(existing)
	ipv6 := "[::1]:" + port(existing)
	t.Run("existingIPv4Before", func(t *testing.T) {
		checkTLSLabIsolationResponse(t, requestTLSLabIsolation([]string{ipv4}, identity.client, nil, nil))
	})
	t.Run("allocation", func(t *testing.T) {
		type firstBind struct {
			address string
			err     error
		}
		bound := make(chan firstBind, 1)
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		var calls []string
		bind := func(network, address string) (net.Listener, error) {
			first := len(calls) == 0
			candidate := address
			if first && address == "[::1]:0" {
				candidate = ipv6
			}
			listener, err := net.Listen(network, candidate)
			calls = append(calls, fmt.Sprintf("bind %s -> %s: %v", address, candidate, err))
			if err == nil {
				t.Cleanup(func() { _ = listener.Close() })
			}
			if first {
				bound <- firstBind{candidate, err}
				<-release
			}
			return listener, err
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			allocate(t, bind)
		}()
		candidate := awaitTLSLabIsolation(t, bound)
		if candidate.err != nil {
			t.Fatalf("controlled first bind %s: %v", candidate.address, candidate.err)
		}
		connected := make(chan bool, 1)
		hello := make(chan struct{})
		response := make(chan tlsLabIsolationResponse, 1)
		go func() {
			response <- requestTLSLabIsolation([]string{ipv6, ipv4}, identity.client, connected, hello)
		}()
		intercepted := awaitTLSLabIsolation(t, connected)
		if intercepted {
			awaitTLSLabIsolation(t, hello)
		}
		unblock()
		awaitTLSLabIsolation(t, done)
		for _, call := range calls {
			t.Log(call)
		}
		got := awaitTLSLabIsolation(t, response)
		t.Logf("IPv6-first localhost request connected to temporary IPv6 listener: %v; response=%q; error=%v", intercepted, got.body, got.err)
		if intercepted {
			t.Errorf("allocation accepted a client on the existing server's IPv6 port %s", ipv6)
		}
		checkTLSLabIsolationResponse(t, got)
	})
	t.Run("existingIPv4After", func(t *testing.T) {
		checkTLSLabIsolationResponse(t, requestTLSLabIsolation([]string{ipv4}, identity.client, nil, nil))
	})
}

func TestTLSLabIPv6CandidateDoesNotInterceptExistingServer(t *testing.T) {
	checkTLSLabIPv6AllocationIsolation(t, func(t *testing.T, bind tlsLabListenFunc) {
		_ = listenIPv6LoopbackWith(t, bind)
	})
}

func TestTLSLabIPv6CapabilityCheckDoesNotInterceptExistingServer(t *testing.T) {
	checkTLSLabIPv6AllocationIsolation(t, func(t *testing.T, bind tlsLabListenFunc) {
		if !canListenIPv6Loopback(bind) {
			t.Error("IPv6 capability check failed despite successful controlled bind")
		}
	})
}

func TestTLSLabIPv6UncontendedListenerServesAndReservesBothFamilies(t *testing.T) {
	identity := newTLSLabIsolationIdentity(t)
	listener := listenIPv6Loopback(t)
	serveTLSLabIsolation(t, listener, identity)
	t.Run("verifiedIPv6Server", func(t *testing.T) {
		checkTLSLabIsolationResponse(t, requestTLSLabIsolation([]string{"[::1]:" + port(listener)}, identity.client, nil, nil))
	})
	t.Run("ipv4PortReserved", func(t *testing.T) {
		unexpected, err := net.Listen("tcp", "127.0.0.1:"+port(listener))
		if err == nil {
			_ = unexpected.Close()
			t.Error("IPv6 listener's port can be claimed on IPv4")
		}
	})
}
