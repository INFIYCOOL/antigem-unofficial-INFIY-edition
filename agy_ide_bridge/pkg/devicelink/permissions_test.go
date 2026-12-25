package devicelink

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func connectedPair(t *testing.T, tcp, guest bool) (*session, *session) {
	t.Helper()
	a, b := synthetic(t, "Requester"), synthetic(t, "Host")
	var until int64
	if guest {
		a.seconds = time.Now().Unix()
		b.seconds = a.seconds
		until = a.seconds + 120
	}
	pairDevices(t, a, b, until)
	x, y := endpointFor(t, a, "127.0.0.1:0", tcp), endpointFor(t, b, "127.0.0.1:0", tcp)
	if tcp {
		y.listener.Close()
	}
	s, err := x.dial(t.Context(), b.id, y.bind)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return y.lookup(a.id) != nil })
	return s, y.lookup(a.id)
}

func approveFor(t *testing.T, s *session, b binding, choice string) permission {
	t.Helper()
	p := s.owner.policy
	r, err := p.review(s, b)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.decide(r.ID, choice, time.Now().Unix()+30); err != nil {
		t.Fatal(err)
	}
	if p.decide(r.ID, choice, 0) == nil {
		t.Fatal("decision replay")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, g := range p.grants {
		if g.target == b.target && g.Peer == s.peer.ID {
			return g.permission
		}
	}
	t.Fatal("missing grant")
	return permission{}
}

func begin(s *session, t target) (*lease, error) {
	p := s.owner.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.openLocked(s, t)
}

func TestPermissionWire(t *testing.T) {
	for _, tcp := range []bool{false, true} {
		client, host := connectedPair(t, tcp, false)
		p := host.owner.policy
		assertDenied := func(s *session) {
			t.Helper()
			if _, _, err := s.readStatus(t.Context()); err != errDenied {
				t.Fatal("diagnostics exposed", err)
			}
		}
		assertDenied(client)
		if _, err := p.review(host, statusBinding()); err == nil {
			t.Fatal("no visible host")
		}
		p.foreground(true)
		approveFor(t, host, statusBinding(), "once")
		assertDenied(host)
		if _, _, err := client.readStatus(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertDenied(client)
		g := approveFor(t, host, statusBinding(), "session")
		for _, b := range [][]byte{{2}, {2, 0, 1}, {2, 1, 0}, {2, 1, 1, 1}} {
			if _, err := client.request(t.Context(), control, b); err != errCapability {
				t.Fatal("unknown", err)
			}
		}
		if _, err := client.request(t.Context(), bulk, []byte{2, 1, 1}); err != errCapability {
			t.Fatal("bulk negotiation")
		}
		offer, err := client.request(t.Context(), control, []byte{2, 1, 1})
		if err != nil || len(offer) != 65 {
			t.Fatal(err)
		}
		if p.revoke(g.ID) != nil {
			t.Fatal("revoke")
		}
		approveFor(t, host, statusBinding(), "session")
		old := append([]byte{3, 1, 1}, offer[1:]...)
		if r, err := client.request(t.Context(), control, old); err != nil || len(r) != 1 || r[0] != denied {
			t.Fatal("stale grant")
		}
		if _, _, err := client.readStatus(t.Context()); err != nil {
			t.Fatal(err)
		}
		p.foreground(false)
		assertDenied(client)
		probe(t, client, control)
	}
}

func TestFileGuestAndActors(t *testing.T) {
	_, h := connectedPair(t, false, true)
	p := h.owner.policy
	p.foreground(true)
	human := actor{"human", "local"}
	b := binding{target{fileReceive, 1, human, nonce()}, func() bool { return true }}
	g := approveFor(t, h, b, "timed")
	if g.Until > h.peer.Guest {
		t.Fatal("guest extended")
	}
	tool := actor{"tool", nonce()}
	for _, bad := range []target{
		{}, {fileReceive, 0, human, b.Resource}, {fileReceive, 1, human, nonce()},
		{fileReceive, 1, tool, b.Resource}, {fileReceive, 1, actor{"rule", tool.ID}, b.Resource},
		{fileList, 1, human, b.Resource}, {fileRead, 1, human, b.Resource}, {fileWrite, 1, human, b.Resource},
		{inputControl, 1, human, b.Resource}, {terminalOpen, 1, human, b.Resource}, {chatRead, 1, human, b.Resource},
		{notificationReply, 1, human, b.Resource}, {screenView, 1, human, b.Resource}, {cameraCapture, 1, human, b.Resource},
	} {
		if _, err := begin(h, bad); err != errDenied {
			t.Fatal("scope widened")
		}
	}
	for _, bad := range []binding{{}, {target{"unknown", 1, human, nonce()}, b.current}, {target{fileRead, 1, human, "/tmp"}, b.current}, {b.target, nil}} {
		if _, err := p.review(h, bad); err == nil {
			t.Fatal("unregistered")
		}
	}
	l, err := begin(h, b.target)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.apply(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = p.revoke(g.ID); err != nil {
		t.Fatal(err)
	}
	<-l.Done()
	if l.apply(func() error { t.Fatal("queued commit"); return nil }) != errDenied {
		t.Fatal("not canceled")
	}
	l.close() // The canceled receiver has released its destination.
	b.Actor = tool
	approveFor(t, h, b, "once")
	other := b.target
	other.Actor.ID = nonce()
	if _, err = begin(h, other); err == nil {
		t.Fatal("different tool")
	}
	l, err = begin(h, b.target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = begin(h, b.target); err == nil {
		t.Fatal("duplicate")
	}
	l.close()
	if _, err = begin(h, b.target); err == nil {
		t.Fatal("one time reused")
	}
	r, _ := p.review(h, statusBinding())
	if p.decide(r.ID, "persistent", 0) == nil {
		t.Fatal("persistent guest")
	}
}

func TestSensitivePermissionLifetime(t *testing.T) {
	_, h := connectedPair(t, false, false)
	p := h.owner.policy
	p.foreground(true)
	osOK := true
	b := binding{target{inputControl, 1, actor{"human", "local"}, nonce()}, func() bool { return osOK }}
	for _, choice := range []string{"session", "persistent", "timed", ""} {
		r, _ := p.review(h, b)
		if p.decide(r.ID, choice, time.Now().Unix()+60) == nil {
			t.Fatal("sensitive reuse")
		}
	}
	r, _ := p.review(h, b)
	p.foreground(false)
	p.foreground(true)
	if p.decide(r.ID, "once", 0) == nil {
		t.Fatal("stale prompt")
	}
	approveFor(t, h, b, "once")
	l, err := begin(h, b.target)
	if err != nil {
		t.Fatal(err)
	}
	osOK = false
	if l.apply(func() error { t.Fatal("no OS grant"); return nil }) == nil {
		t.Fatal("missing OS guard")
	}
	l.close()
	osOK = true
	approveFor(t, h, b, "once")
	keys, _ := begin(h, b.target)
	b.Operation = screenView
	approveFor(t, h, b, "once")
	media, _ := begin(h, b.target)
	if err = p.disable(inputControl); err != nil {
		t.Fatal(err)
	}
	<-keys.Done()
	if media.Err() != nil {
		t.Fatal("unrelated stop")
	}
	p.foreground(false)
	<-media.Done()
	keys.close()
	media.close()
	p.foreground(true)
	b.Operation = inputControl
	if _, err = p.review(h, b); err == nil {
		t.Fatal("disabled")
	}
	b.Operation = fileList
	r, _ = p.review(h, b)
	if p.decide(r.ID, "timed", time.Now().Unix()+2) != nil {
		t.Fatal("timed")
	}
	l, err = begin(h, b.target)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-l.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expiry")
	}
	l.close()
	approveFor(t, h, b, "session")
	l, _ = begin(h, b.target)
	h.cancel()
	<-l.Done()
	l.close()
}

func TestPermissionStorageAndAudit(t *testing.T) {
	c, h := connectedPair(t, false, false)
	n, p := h.owner, h.owner.policy
	p.foreground(true)
	q := pairRequest{Action: "reviewStatus", Peer: h.peer.ID, Generation: hex.EncodeToString(h.generation[:]), Revision: h.peer.Revision}
	if _, err := n.permissionCommand(q); err != nil {
		t.Fatal(err)
	}
	q.Generation = nonce()
	if _, err := n.permissionCommand(q); err == nil {
		t.Fatal("stale session")
	}
	g := approveFor(t, h, statusBinding(), "persistent")
	p.foreground(false)
	if _, _, err := c.readStatus(t.Context()); err != errDenied {
		t.Fatal("hidden")
	}
	p.foreground(true)
	if _, _, err := c.readStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	stored, err := loadPolicy(p.pins, false)
	if err != nil || stored.grants[g.ID] == nil {
		t.Fatal(err)
	}
	if other, err := loadPolicy(p.pins, true); err != nil || len(other.grants) != 0 {
		t.Fatal("operator inherited")
	}
	for i := 0; i < 40; i++ {
		begin(h, target{fileRead, 1, actor{"tool", nonce()}, nonce()})
	}
	out, _ := n.permissionCommand(pairRequest{Action: "permissions"})
	raw, _ := json.Marshal(out.Audit)
	if len(out.Audit) != 32 || strings.Contains(string(raw), h.peer.ID) || strings.Contains(string(raw), g.ID) || strings.Contains(string(raw), h.peer.Alias) {
		t.Fatal("audit")
	}
	if _, err = p.pins.manage(pairRequest{Action: "pause", Peer: h.peer.ID}, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err = begin(h, g.target); err == nil {
		t.Fatal("stale revision")
	}
	if stored, err = loadPolicy(p.pins, false); err != nil || len(stored.grants) != 0 {
		t.Fatal("revived")
	}
	if err = os.WriteFile(p.path(), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadPolicy(p.pins, false); err != errStorage {
		t.Fatal("malformed")
	}
}

func TestPlatformAdapterRequiresActiveLease(t *testing.T) {
	_, s := connectedPair(t, false, false)
	n := s.owner
	p := n.policy
	p.foreground(true)
	b := binding{target{cameraCapture, 1, actor{"human", "local"}, nonce()}, func() bool { return true }}
	g := approveFor(t, s, b, "once")
	q := pairRequest{Action: "checkAccess", Decision: g.ID}
	if _, err := n.permissionCommand(q); err != errDenied {
		t.Fatal("grant alone allowed OS access")
	}
	l, err := begin(s, b.target)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if out, err := n.permissionCommand(q); err != nil || len(out.Grants) != 1 || out.Grants[0] != g {
		t.Fatal("missing adapter scope")
	}
	if _, err := n.permissionCommand(pairRequest{Action: "stopGrants"}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.permissionCommand(q); err != errDenied || l.Err() == nil {
		t.Fatal("adapter survived emergency stop")
	}
}

func TestPermissionOwnerIsolation(t *testing.T) {
	_, s := connectedPair(t, false, false)
	p := s.owner.policy
	p.foreground(true)
	approveFor(t, s, statusBinding(), "persistent")
	foreign := p.pins
	foreign.profile = "different"
	if _, err := loadPolicy(foreign, false); err != errStorage {
		t.Fatal("foreign profile")
	}
	foreign = p.pins
	foreign.local = nonce()
	if _, err := loadPolicy(foreign, false); err != errStorage {
		t.Fatal("other host")
	}
	_, other := connectedPair(t, false, false)
	if _, err := p.review(other, statusBinding()); err == nil {
		t.Fatal("unrelated session")
	}
	if _, err := begin(other, statusBinding().target); err == nil {
		t.Fatal("other peer inherited")
	}
}
