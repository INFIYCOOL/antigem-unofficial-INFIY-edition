package devicelink

import (
	"context"
	"errors"
	"net/netip"
	"syscall"
	"testing"
)

func TestCrossedDials(t *testing.T) {
	for _, tcp := range []bool{false, true} {
		a, b := synthetic(t, "A"), synthetic(t, "B")
		pairDevices(t, a, b, 0)
		x, y := endpointFor(t, a, "127.0.0.1:0", tcp), endpointFor(t, b, "127.0.0.1:0", tcp)
		if tcp {
			x.listener.Close()
			y.listener.Close()
		}
		start := make(chan struct{})
		done := make(chan error, 2)
		for _, pair := range [][2]*network{{x, y}, {y, x}} {
			go func() { <-start; _, err := pair[0].dial(t.Context(), pair[1].pins.local, pair[1].bind); done <- err }()
		}
		close(start)
		first, second := <-done, <-done
		if first != nil && second != nil {
			t.Fatal(first, second)
		}
		waitFor(t, func() bool {
			s, r := x.lookup(b.id), y.lookup(a.id)
			return s != nil && r != nil && s.generation == r.generation && s.initiator() == min(a.id, b.id) && s.client != r.client
		})
		s, r := x.lookup(b.id), y.lookup(a.id)
		probe(t, s, control)
		probe(t, r, control)
		s.cancel()
		waitFor(t, func() bool { return x.lookup(b.id) == nil && y.lookup(a.id) == nil })
	}
}

func TestRecoveryFences(t *testing.T) {
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x, y := endpointFor(t, a, "127.0.0.1:0", false), endpointFor(t, b, "127.0.0.1:0", false)
	r := &Runtime{ctx: t.Context(), net: x}
	ipc := ipcSession{runtime: r, pairing: a.enrollment}
	pin, _ := a.pins.active(b.id, "")
	q := pairRequest{Action: "connect", Address: y.bind.String(), Peer: b.id, Revision: pin.Revision}
	first, err := ipc.link(q)
	if err != nil {
		t.Fatal(err)
	}
	p := q
	p.Action = "probe"
	if got, err := ipc.link(p); err != nil || got.Generation != first.Generation {
		t.Fatal(err)
	}
	stop := q
	stop.Action = "disconnect"
	stop.Generation = first.Generation
	if _, err = ipc.link(stop); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return y.lookup(a.id) == nil })
	second, err := ipc.link(q)
	if err != nil || second.Generation == first.Generation {
		t.Fatal("generation", err)
	}
	if _, err = ipc.link(stop); err != errChanged {
		t.Fatal("stale stop", err)
	}
	for _, action := range []string{"pause", "resume"} {
		if _, err = ipc.link(pairRequest{Action: action, Peer: b.id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = ipc.link(q); err != errChanged {
		t.Fatal("resurrected old decision", err)
	}
}

func TestRecoveryErrors(t *testing.T) {
	for cause, want := range map[error]error{syscall.EACCES: errPermission, syscall.ECONNREFUSED: errRefused, syscall.ENETUNREACH: errOffline, syscall.EADDRNOTAVAIL: errAddress, errChanged: errChanged, errVersion: errVersion, context.Canceled: errNetwork, errors.New("private detail"): errNetwork} {
		if publicFailure(reachability(cause)) != want {
			t.Fatal(cause)
		}
	}
	n := &network{bind: netip.MustParseAddrPort("[fe80::1%en0]:4444")}
	for _, ip := range []string{"[fe80::2]:123", "[fe80::2%en1]:123", "[::%en0]:123", "[ff02::1%en0]:123", "[2001:db8::1%en0]:123"} {
		if err := n.verifyRoute(netip.MustParseAddrPort(ip)); err != errAddress {
			t.Fatal(ip)
		}
	}
	if err := n.verifyRoute(netip.MustParseAddrPort("[fe80::2%en0]:123")); err != nil {
		t.Fatal(err)
	}
}
