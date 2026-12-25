package devicelink

import (
	"errors"
	"testing"
	"time"
)

// One local owner and independent synthetic installations with the same label.
func linkedGroup(t *testing.T, count int, tcp bool) []*session {
	t.Helper()
	owner := synthetic(t, "Owner")
	peers := make([]*device, count)
	for i := range peers {
		peers[i] = synthetic(t, "Same")
		pairDevices(t, owner, peers[i], 0)
		owner.send(pairRequest{Action: "rename", Peer: peers[i].id, Name: "Shared alias"})
	}
	n := endpointFor(t, owner, "127.0.0.1:0", tcp)
	var sessions []*session
	for _, peer := range peers {
		remote := endpointFor(t, peer, "127.0.0.1:0", tcp)
		if tcp {
			remote.listener.Close()
		}
		s, err := n.dial(t.Context(), peer.id, remote.bind)
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
	}
	return sessions
}

func TestControllerAndObservers(t *testing.T) {
	all := linkedGroup(t, 3, false)
	a, b, c := all[0], all[1], all[2]
	n := a.owner
	p := n.policy
	p.foreground(true)
	bind := func(op operation) binding {
		return binding{target{op, 1, actor{"human", "local"}, nonce()}, func() bool { return true }}
	}
	one, two := bind(inputControl), bind(inputControl)
	g := approveFor(t, a, one, "once")
	approveFor(t, b, two, "once")
	if _, err := p.reviewAccess(a, one, true); err != errDenied {
		t.Fatal("shared controller")
	}
	l, err := begin(a, one.target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = begin(b, two.target); err != errBusy {
		t.Fatal("second controller", err)
	}
	if _, err = c.send(l, heartbeat, []byte{1}); err != errDenied {
		t.Fatal("forwarded inbound work")
	}
	if _, err = a.send(l, heartbeat, []byte{1}); err != errDenied {
		t.Fatal("loopback")
	}
	if p.revoke(g.ID) != nil {
		t.Fatal("revoke")
	}
	<-l.Done()
	if _, err = begin(b, two.target); err != errBusy {
		t.Fatal("hardware still held")
	}
	l.close()
	second, err := begin(b, two.target)
	if err != nil {
		t.Fatal(err)
	}
	defer second.close()
	view := bind(screenView)
	approveFor(t, c, view, "once")
	only, err := begin(c, view.target)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all[:2] {
		r, err := p.reviewAccess(s, view, true)
		if err != nil || p.decide(r.ID, "once", 0) != nil {
			t.Fatal("observer policy", err)
		}
	}
	if _, err := begin(a, view.target); err != errBusy {
		t.Fatal("observer without mutual opt in")
	}
	only.close()
	for _, s := range all[:2] {
		observer, err := begin(s, view.target)
		if err != nil {
			t.Fatal(err)
		}
		defer observer.close()
	}
	if len(n.connections()) != 3 {
		t.Fatal("missing session")
	}
	c.cancel()
	waitFor(t, func() bool { return n.lookup(c.peer.ID) == nil })
	probe(t, a, control)
	probe(t, b, control)
	n.setBackground(true)
	waitFor(t, func() bool { return n.lookup(b.peer.ID) == nil })
	if len(n.connections()) != 1 || n.lookup(a.peer.ID) != a {
		t.Fatal("background owner")
	}
	if _, err := a.send(t.Context(), transfer, []byte{1}); err != errBusy {
		t.Fatal("background transfer")
	}
	probe(t, a, control)
	n.setBackground(false)
	probe(t, a, bulk)
}

func TestReceiptAfterReconnect(t *testing.T) {
	a, b := synthetic(t, "A"), synthetic(t, "B")
	pairDevices(t, a, b, 0)
	x, y := endpointFor(t, a, "127.0.0.1:0", false), endpointFor(t, b, "127.0.0.1:0", false)
	y.policy.foreground(true)
	dest := binding{target{fileWrite, 1, actor{"human", "local"}, nonce()}, func() bool { return true }}
	open := func() *lease {
		if _, err := x.dial(t.Context(), b.id, y.bind); err != nil {
			t.Fatal(err)
		}
		host := y.lookup(a.id)
		approveFor(t, host, dest, "session")
		l, err := begin(host, dest.target)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	id, until, bytes := nonce(), time.Now().Add(time.Minute), []byte("synthetic")
	calls := 0
	apply := func() error { calls++; return nil }
	if _, err := l.commit(id, until, bytes, apply); err != nil {
		t.Fatal(err)
	}
	l.session.cancel() // Client never observes the commit reply.
	l.close()
	waitFor(t, func() bool { return y.lookup(a.id) == nil && x.lookup(b.id) == nil })
	l = open()
	defer l.close()
	if got, err := l.commit(id, until, bytes, nil); err != nil || got != committed {
		t.Fatal("missing receipt", err)
	}
	if got, err := l.commit(id, until, bytes, apply); err != nil || got != committed {
		t.Fatal("duplicate", err)
	}
	if _, err := l.commit(id, until, []byte("changed"), apply); err != errConflict {
		t.Fatal("conflict")
	}
	lost := nonce()
	if got, err := l.commit(lost, until, bytes, nil); err != nil || got != uncertain {
		t.Fatal("unknown receipt")
	}
	failed := errors.New("ambiguous")
	if _, err := l.commit(lost, until, bytes, func() error { return failed }); err != failed {
		t.Fatal(err)
	}
	if got, err := l.commit(lost, until, bytes, apply); err != nil || got != uncertain {
		t.Fatal("repeated uncertain commit")
	}
	if calls != 1 {
		t.Fatal("side effect repeated")
	}
	for range 30 {
		if _, err := l.commit(nonce(), until, bytes, apply); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.commit(nonce(), until, bytes, apply); err != errBusy {
		t.Fatal("unbounded receipts")
	}
	if _, err := l.commit(id, time.Now(), bytes, apply); err != errExpired {
		t.Fatal("expired")
	}
}
