package devicelink

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

func endpointFor(t *testing.T, d *device, addr string, tcp bool) *network {
	t.Helper()
	p, err := propose()
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(p.message()))
	sig, _ := ecdsa.SignASN1(rand.Reader, d.private, hash[:])
	cert, err := p.certificate(d.pins, d.public, sig)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	n, err := listen(t.Context(), socket, cert, d.pins, tcp, false, new(serviceRegistry))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.close)
	return n
}
func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	end := time.Now().Add(2 * time.Second)
	for !f() {
		if time.Now().After(end) {
			t.Fatal("session transition timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
func probe(t *testing.T, s *session, class int) {
	t.Helper()
	b, err := s.request(t.Context(), class, []byte{1})
	if err != nil || !bytes.Equal(b, []byte{ok}) {
		t.Fatalf("probe %x %v", b, err)
	}
}
func TestPeerSessions(t *testing.T) {
	for _, path := range []string{"quic", "tls-tcp"} {
		t.Run(path, func(t *testing.T) {
			a, b := synthetic(t, "A"), synthetic(t, "B")
			pairDevices(t, a, b, 0)
			x, y := endpointFor(t, a, "127.0.0.1:0", true), endpointFor(t, b, "127.0.0.1:0", true)
			if path == "tls-tcp" {
				y.listener.Close()
			}
			connect := func() (*session, error) {
				return x.dial(t.Context(), b.id, y.bind)
			}
			var old [32]byte
			for i := 0; i < 2; i++ {
				s, err := connect()
				if err != nil {
					t.Fatal(err)
				}
				waitFor(t, func() bool { return y.lookup(a.id) != nil })
				r := y.lookup(a.id)
				if s.path() != path || s.generation != r.generation || old == s.generation || s.resumed != (i == 1) || s.resumed != r.resumed {
					t.Fatalf("path %s resumed %v/%v", s.path(), s.resumed, r.resumed)
				}
				old = s.generation
				probe(t, s, control)
				probe(t, r, control)
				probe(t, s, bulk)
				probe(t, r, bulk)
				if _, err = s.request(t.Context(), control, []byte{99}); !errors.Is(err, errCapability) {
					t.Fatal(err)
				}
				// Hold a partial bulk frame open. Neither control direction may wait on it.
				s.streams[bulk].Write([]byte{0, 0, 1, 0})
				probe(t, s, control)
				probe(t, r, control)
				s.cancel()
				waitFor(t, func() bool { return x.lookup(b.id) == nil && y.lookup(a.id) == nil })
				if _, err = s.request(t.Context(), control, []byte{1}); err == nil {
					t.Fatal("stale generation")
				}
			}
			b.send(pairRequest{Action: "pause", Peer: a.id})
			b.send(pairRequest{Action: "resume", Peer: a.id})
			if _, err := connect(); err == nil {
				t.Fatal("stale server ticket")
			}
		})
	}
}

func TestIPv6Session(t *testing.T) {
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x, y := endpointFor(t, a, "[::1]:0", false), endpointFor(t, b, "[::1]:0", false)
	s, err := x.dial(t.Context(), b.id, y.bind)
	if err != nil {
		t.Fatal(err)
	}
	probe(t, s, control)
	b.send(pairRequest{Action: "revoke", Peer: a.id})
	if _, err = s.request(t.Context(), control, []byte{1}); err == nil {
		t.Fatal("revoked")
	}
}
func TestLinkLimits(t *testing.T) {
	if _, err := readFrame(bytes.NewReader([]byte{255, 255, 255, 255}), chunkLimit); err != errFrame {
		t.Fatal(err)
	}
	h := greeting(pathQUIC, 0, [32]byte{1})
	h.Major = 2
	if h.check(pathQUIC) != errVersion {
		t.Fatal("major")
	}
	h.Major = 1
	h.Features = 7
	if h.check(pathQUIC) != errCapability {
		t.Fatal("capability")
	}
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x := endpointFor(t, a, "127.0.0.1:0", false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.dial(ctx, b.id, netip.MustParseAddrPort("127.0.0.1:12345")); err == nil {
		t.Fatal("canceled")
	}
}

func TestIdentityFailureNeverSelectsTCP(t *testing.T) {
	a, b, c := synthetic(t, "A"), synthetic(t, "B"), synthetic(t, "C")
	pairDevices(t, a, b, 0)
	pairDevices(t, a, c, 0)
	x := endpointFor(t, a, "127.0.0.1:0", true)
	wrong := endpointFor(t, c, "127.0.0.1:0", false)
	trap, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(wrong.bind))
	if err != nil {
		t.Fatal(err)
	}
	defer trap.Close()
	if _, err = x.dial(t.Context(), b.id, wrong.bind); err == nil {
		t.Fatal("accepted other enrolled identity")
	}
	trap.SetDeadline(time.Now().Add(50 * time.Millisecond))
	if conn, e := trap.Accept(); e == nil {
		conn.Close()
		t.Fatal("TCP attempted after authentication failure")
	}
	y := endpointFor(t, b, "127.0.0.1:0", true)
	peer, err := a.pins.active(c.id, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), setup)
	defer cancel()
	if _, err = x.dialTCP(ctx, peer, y.bind); err == nil {
		t.Fatal("wrong TCP identity")
	}
	b.send(pairRequest{Action: "revoke", Peer: a.id})
	if _, err = x.dial(ctx, b.id, y.bind); err == nil {
		t.Fatal("revoked peer admitted")
	}
}

func TestNoImplicitFallback(t *testing.T) {
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x, y := endpointFor(t, a, "127.0.0.1:0", false), endpointFor(t, b, "127.0.0.1:0", true)
	y.listener.Close()
	if _, err := x.dial(t.Context(), b.id, y.bind); !errors.Is(err, errUDP) {
		t.Fatal(err)
	}
}

func TestExpiredGuestTicketAndMalformedControl(t *testing.T) {
	for _, tcp := range []bool{false, true} {
		a, b := synthetic(t, "A"), synthetic(t, "B")
		pairDevices(t, a, b, 0)
		x, y := endpointFor(t, a, "127.0.0.1:0", true), endpointFor(t, b, "127.0.0.1:0", true)
		connect := func() (*session, error) {
			if !tcp {
				return x.dial(t.Context(), b.id, y.bind)
			}
			peer, e := a.pins.active(b.id, "")
			if e != nil {
				return nil, e
			}
			ctx, cancel := context.WithTimeout(t.Context(), setup)
			defer cancel()
			return x.dialTCP(ctx, peer, y.bind)
		}
		s, err := connect()
		if err != nil {
			t.Fatal(err)
		}
		probe(t, s, control)
		if _, err = s.streams[control].Write([]byte{255, 255, 255, 255}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return x.lookup(b.id) == nil && y.lookup(a.id) == nil })
		// Keep revision unchanged to exercise the independent expiry check.
		roster, err := b.pins.read()
		if err != nil {
			t.Fatal(err)
		}
		pin := roster.Peers[a.id]
		pin.Guest = time.Now().Unix() - 1
		roster.Peers[a.id] = pin
		if err = b.pins.save(roster); err != nil {
			t.Fatal(err)
		}
		if _, err = connect(); err == nil {
			t.Fatal("expired guest resumed")
		}
	}
}

func TestBackpressureAndCancellation(t *testing.T) {
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x := endpointFor(t, a, "127.0.0.1:0", false)
	pin, err := a.pins.active(b.id, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{owner: x, peer: pin, ctx: ctx, cancel: cancel, expires: time.Now().Add(time.Minute), client: true}
	w, r := net.Pipe()
	defer r.Close()
	defer w.Close()
	s.streams[bulk] = w
	request, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := s.request(request, bulk, make([]byte, chunkLimit)); done <- err }()
	var header [4]byte
	r.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = r.Read(header[:]); err != nil {
		t.Fatal(err)
	}
	if _, err = s.request(ctx, bulk, []byte{1}); err != errBusy {
		t.Fatal("queued behind blocked payload", err)
	}
	stop()
	select {
	case err = <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("stalled write")
	}
	if ctx.Err() != nil {
		t.Fatal("bulk canceled control")
	}
}

func TestActiveGuestExpiry(t *testing.T) {
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x, y := endpointFor(t, a, "127.0.0.1:0", false), endpointFor(t, b, "127.0.0.1:0", false)
	roster, err := b.pins.read()
	if err != nil {
		t.Fatal(err)
	}
	p := roster.Peers[a.id]
	p.Guest = time.Now().Unix() + 2
	roster.Peers[a.id] = p
	if err = b.pins.save(roster); err != nil {
		t.Fatal(err)
	}
	s, err := x.dial(t.Context(), b.id, y.bind)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("idle guest still active")
	}
	if _, err = x.dial(t.Context(), b.id, y.bind); err == nil {
		t.Fatal("expired guest")
	}
}

func TestHelloFixtureAndRefusal(t *testing.T) {
	var buf bytes.Buffer
	h := greeting(pathQUIC, 1, [32]byte{0xaa})
	if err := binary.Write(&buf, binary.BigEndian, h); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), append([]byte{1, 0, 0, 3, 4, 1, 1, 0, 0, 128, 0, 170}, make([]byte, 31)...)) {
		t.Fatal("wire change")
	}
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x, y := endpointFor(t, a, "127.0.0.1:0", true), endpointFor(t, b, "127.0.0.1:0", true)
	peer, err := a.pins.active(b.id, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []error{errVersion, errCapability} {
		ctx, cancel := context.WithTimeout(t.Context(), setup)
		defer cancel()
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: setup}, "tcp", y.bind.String(), x.clientTLS(peer, "tcp", func(error) {}))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(setup))
		q, err := x.transport.Dial(ctx, net.UDPAddrFromAddrPort(y.bind), x.clientTLS(peer, "quic", func(error) {}), quicPolicy())
		if err != nil {
			t.Fatal(err)
		}
		defer q.CloseWithError(0, "")
		stream, err := q.OpenStreamSync(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []byte{pathQUIC, pathTCP} {
			offer := greeting(path, 0, [32]byte{1})
			if want == errVersion {
				offer.Major++
			} else {
				offer.Features = 7
			}
			if path == pathQUIC {
				if err = binary.Write(stream, binary.BigEndian, offer); err != nil {
					t.Fatal(err)
				}
				if _, err = q.AcceptStream(ctx); negotiationError(err) != want {
					t.Fatal(err)
				}
			} else {
				if err = binary.Write(c, binary.BigEndian, offer); err != nil {
					t.Fatal(err)
				}
				var rejected hello
				if err = binary.Read(c, binary.BigEndian, &rejected); err != nil || rejected.check(path) != want {
					t.Fatal(err, rejected)
				}
			}
		}
	}
}
