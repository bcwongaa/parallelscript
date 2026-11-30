package tests

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
)

type tlsLabBindListener struct {
	port   int
	closes int
}

func (listener *tlsLabBindListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (listener *tlsLabBindListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: listener.port}
}
func (listener *tlsLabBindListener) Close() error {
	listener.closes++
	return nil
}

func TestTLSLabIPv6BindStopsOnIPv4Error(t *testing.T) {
	for _, failure := range []struct {
		name string
		err  error
	}{
		{"permission", syscall.EACCES},
		{"busy", fmt.Errorf("bind: %w", syscall.EADDRINUSE)},
	} {
		t.Run(failure.name, func(t *testing.T) {
			calls := 0
			listener, held, err := bindIPv6Loopback(func(network, address string) (net.Listener, error) {
				calls++
				if network != "tcp" || address != "127.0.0.1:0" {
					t.Fatalf("bind(%q, %q), want IPv4 reservation", network, address)
				}
				return nil, failure.err
			})
			if listener != nil || held != nil || err != failure.err || calls != 1 {
				t.Errorf("listener=%v held=%v error=%v calls=%d; want nil, nil, original error, 1", listener, held, err, calls)
			}
		})
	}
}

func TestTLSLabIPv6BindReleasesReservationOnIPv6Error(t *testing.T) {
	for _, failure := range []struct {
		name string
		err  error
	}{
		{"unsupported", syscall.EAFNOSUPPORT},
		{"permission", &net.OpError{Op: "listen", Net: "tcp", Err: syscall.EACCES}},
		{"unexpected", errors.New("listener unavailable")},
	} {
		t.Run(failure.name, func(t *testing.T) {
			reservation := &tlsLabBindListener{port: 41001}
			calls := 0
			listener, held, err := bindIPv6Loopback(func(network, address string) (net.Listener, error) {
				calls++
				if calls == 1 && network == "tcp" && address == "127.0.0.1:0" {
					return reservation, nil
				}
				if calls != 2 || network != "tcp" || address != "[::1]:41001" {
					t.Fatalf("unexpected bind %d: %q %q", calls, network, address)
				}
				return nil, failure.err
			})
			if listener != nil || held != nil || err != failure.err || calls != 2 {
				t.Errorf("listener=%v held=%v error=%v calls=%d; want nil, nil, original error, 2", listener, held, err, calls)
			}
			if reservation.closes != 1 {
				t.Errorf("failed reservation closed %d times, want 1", reservation.closes)
			}
		})
	}
}

func TestTLSLabIPv6BindReleasesBusyReservationBeforeRetry(t *testing.T) {
	rejected := &tlsLabBindListener{port: 41001}
	reservation := &tlsLabBindListener{port: 41002}
	ipv6 := &tlsLabBindListener{port: 41002}
	addresses := []string{"127.0.0.1:0", "[::1]:41001", "127.0.0.1:0", "[::1]:41002"}
	calls := 0
	listener, held, err := bindIPv6Loopback(func(network, address string) (net.Listener, error) {
		calls++
		if calls > len(addresses) || network != "tcp" || address != addresses[calls-1] {
			t.Fatalf("unexpected bind %d: %q %q", calls, network, address)
		}
		switch calls {
		case 1:
			return rejected, nil
		case 2:
			return nil, &net.OpError{Op: "listen", Net: "tcp", Err: fmt.Errorf("bind: %w", syscall.EADDRINUSE)}
		case 3:
			if rejected.closes != 1 {
				t.Errorf("rejected reservation closed %d times before retry, want 1", rejected.closes)
			}
			return reservation, nil
		default:
			return ipv6, nil
		}
	})
	if err != nil || listener != ipv6 || held != reservation || calls != len(addresses) {
		t.Errorf("listener=%v held=%v error=%v calls=%d; want successful second candidate", listener, held, err, calls)
	}
	if rejected.closes != 1 || reservation.closes != 0 || ipv6.closes != 0 {
		t.Errorf("close counts rejected=%d held=%d IPv6=%d; want 1, 0, 0", rejected.closes, reservation.closes, ipv6.closes)
	}
}

func TestTLSLabIPv6BindBoundsBusyPortRetries(t *testing.T) {
	const attempts = 100
	var reservations []*tlsLabBindListener
	calls := 0
	listener, held, err := bindIPv6Loopback(func(network, address string) (net.Listener, error) {
		calls++
		if calls > 2*attempts || network != "tcp" {
			t.Fatalf("unbounded or invalid bind %d: %q %q", calls, network, address)
		}
		if calls%2 == 1 {
			if address != "127.0.0.1:0" {
				t.Fatalf("bind %d address=%q, want IPv4 reservation", calls, address)
			}
			if len(reservations) != 0 && reservations[len(reservations)-1].closes != 1 {
				t.Error("previous candidate still held at retry")
			}
			reservation := &tlsLabBindListener{port: 41000 + len(reservations)}
			reservations = append(reservations, reservation)
			return reservation, nil
		}
		want := fmt.Sprintf("[::1]:%d", reservations[len(reservations)-1].port)
		if address != want {
			t.Fatalf("bind %d address=%q, want %q", calls, address, want)
		}
		return nil, syscall.EADDRINUSE
	})
	if listener != nil || held != nil || err == nil || err.Error() != "no port free on both loopbacks" || calls != 2*attempts {
		t.Errorf("listener=%v held=%v error=%v calls=%d; want bounded exhaustion", listener, held, err, calls)
	}
	for i, reservation := range reservations {
		if reservation.closes != 1 {
			t.Errorf("reservation %d closed %d times, want 1", i, reservation.closes)
		}
	}
}

func TestTLSLabIPv6FixtureKeepsListenersUntilCleanup(t *testing.T) {
	reservation := &tlsLabBindListener{port: 41001}
	ipv6 := &tlsLabBindListener{port: 41001}
	calls := 0
	t.Run("fixture", func(t *testing.T) {
		listener := listenIPv6LoopbackWith(t, func(network, address string) (net.Listener, error) {
			calls++
			if calls == 1 && network == "tcp" && address == "127.0.0.1:0" {
				return reservation, nil
			}
			if calls != 2 || network != "tcp" || address != "[::1]:41001" {
				t.Fatalf("unexpected bind %d: %q %q", calls, network, address)
			}
			return ipv6, nil
		})
		if listener != ipv6 || calls != 2 || reservation.closes != 0 || ipv6.closes != 0 {
			t.Errorf("listener=%v calls=%d held closes=%d IPv6 closes=%d; want live IPv6 listener and reservation", listener, calls, reservation.closes, ipv6.closes)
		}
	})
	if reservation.closes != 1 || ipv6.closes != 1 {
		t.Errorf("close counts after fixture cleanup: held=%d IPv6=%d; want 1, 1", reservation.closes, ipv6.closes)
	}
}

func TestTLSLabIPv6CapabilityReleasesListeners(t *testing.T) {
	for _, test := range []struct {
		name      string
		ipv4Error error
		ipv6Error error
		want      bool
	}{
		{name: "available", want: true},
		{name: "IPv4 failure", ipv4Error: syscall.EMFILE},
		{name: "IPv6 failure", ipv6Error: syscall.EAFNOSUPPORT},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := &tlsLabBindListener{port: 41001}
			ipv6 := &tlsLabBindListener{port: 41001}
			calls := 0
			got := canListenIPv6Loopback(func(network, address string) (net.Listener, error) {
				calls++
				if calls == 1 && network == "tcp" && address == "127.0.0.1:0" {
					if test.ipv4Error != nil {
						return nil, test.ipv4Error
					}
					return reservation, nil
				}
				if calls != 2 || network != "tcp" || address != "[::1]:41001" {
					t.Fatalf("unexpected bind %d: %q %q", calls, network, address)
				}
				if test.ipv6Error != nil {
					return nil, test.ipv6Error
				}
				return ipv6, nil
			})
			wantCalls, wantHeldCloses, wantIPv6Closes := 2, 1, 0
			if test.ipv4Error != nil {
				wantCalls, wantHeldCloses = 1, 0
			}
			if test.want {
				wantIPv6Closes = 1
			}
			if got != test.want || calls != wantCalls || reservation.closes != wantHeldCloses || ipv6.closes != wantIPv6Closes {
				t.Errorf("available=%v calls=%d held closes=%d IPv6 closes=%d; want %v, %d, %d, %d", got, calls, reservation.closes, ipv6.closes, test.want, wantCalls, wantHeldCloses, wantIPv6Closes)
			}
		})
	}
}
