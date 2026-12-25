package devicelink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func newRead(m method, slot byte) serviceRequest {
	return serviceRequest{Tag: serviceTag, Schema: 1, Key: serviceKey{m, slot}, Until: time.Now().Unix() + 10}
}

func packet(t *testing.T, q serviceRequest) []byte {
	t.Helper()
	rand.Read(q.ID[:])
	b, err := binary.Append(nil, binary.BigEndian, q)
	if err != nil || len(b) != serviceSize {
		t.Fatal(err, len(b))
	}
	return b
}

func callService(t *testing.T, s *session, q serviceRequest, want byte) []byte {
	t.Helper()
	req := packet(t, q)
	kind := chatEvent
	if q.Key.Method == unsubscribeProjects {
		kind = stop
	}
	response, err := s.send(t.Context(), kind, req)
	if err != nil || len(response) < 17 || response[0] != want || !bytes.Equal(response[1:17], req[4:20]) || want != ok && len(response) != 17 {
		t.Fatalf("method %d expected %d, got %x %v", q.Key.Method, want, response, err)
	}
	return response[17:]
}

func resolveService(t *testing.T, s *session, q serviceRequest) serviceRequest {
	t.Helper()
	data := callService(t, s, q, ok)
	if len(data) < 33 || string(data[32:]) != bridgeVersion() {
		t.Fatal("version")
	}
	copy(q.Handle[:], data)
	return q
}

func share(t *testing.T, s *session, q serviceRequest, choice string) permission {
	t.Helper()
	service := s.owner.services.lookup(q.Key)
	if service == nil {
		t.Fatal("missing service")
	}
	return approveFor(t, s, service.binding, choice)
}

func projectFixture(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", ".private"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "private.txt"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestServiceBothDirections(t *testing.T) {
	for _, tcp := range []bool{false, true} {
		a, b := connectedPair(t, tcp, false)
		root := projectFixture(t)
		for _, s := range []*session{a, b} {
			s.owner.services.install(Full, []WorkspaceRoot{{Path: root}, {Path: projectFixture(t)}}, map[Agent]func() bool{Codex: func() bool { return true }})
			s.owner.policy.foreground(true)
		}
		var first []byte
		for _, pair := range [][2]*session{{a, b}, {b, a}} {
			c, h := pair[0], pair[1]
			meta, list, agent := newRead(metadata, 0), newRead(projects, 1), newRead(agentState, byte(Codex))
			callService(t, c, list, denied)
			share(t, h, meta, "once")
			if got := string(callService(t, c, resolveService(t, c, meta), ok)); got != "full\x00"+runtime.GOOS {
				t.Fatal(got)
			}
			callService(t, c, meta, denied)
			grant := share(t, h, list, "session")
			list = resolveService(t, c, list)
			rows := callService(t, c, list, ok)
			if len(rows) != 37 || rows[0] != 1 || string(rows[34:]) != "one" || bytes.Equal(first, rows) {
				t.Fatal("scope or names")
			}
			first = rows
			wrong := list
			wrong.Key.Slot = 2
			callService(t, c, wrong, denied)
			callService(t, c, newRead(subscribeProjects, 1), denied)
			callService(t, c, agent, denied)
			share(t, h, agent, "session")
			agent = resolveService(t, c, agent)
			if got := callService(t, c, agent, ok); !bytes.Equal(got, []byte{1}) {
				t.Fatal("agent")
			}
			agent.Key.Slot = byte(Claude)
			callService(t, c, agent, denied)
			if err := h.owner.policy.revoke(grant.ID); err != nil {
				t.Fatal(err)
			}
			share(t, h, newRead(projects, 1), "session")
			callService(t, c, list, denied)
		}
	}
}

func TestServiceSubscription(t *testing.T) {
	c, h := connectedPair(t, false, true)
	root := projectFixture(t)
	h.owner.services.install(Full, []WorkspaceRoot{{Path: root}}, nil)
	p := h.owner.policy
	p.foreground(true)
	q := newRead(subscribeProjects, 1)
	grant := share(t, h, q, "session")
	q = resolveService(t, c, q)
	rand.Read(q.Subscription[:])
	data := callService(t, c, q, ok)
	if binary.BigEndian.Uint64(data) != 1 || !bytes.Contains(data, []byte("one")) {
		t.Fatal("snapshot")
	}
	callService(t, c, q, serviceBusy)
	q.Key.Method = nextProjects
	q.Cursor = 1
	if got := callService(t, c, q, ok); len(got) != 8 {
		t.Fatal("unchanged")
	}
	if err := os.Mkdir(filepath.Join(root, "two"), 0700); err != nil {
		t.Fatal(err)
	}
	data = callService(t, c, q, ok)
	if binary.BigEndian.Uint64(data) != 2 || !bytes.Contains(data, []byte("two")) {
		t.Fatal("change")
	}
	if !bytes.Equal(data, callService(t, c, q, ok)) {
		t.Fatal("resync")
	}
	q.Key.Method = unsubscribeProjects
	q.Cursor = 0
	other := q
	other.Subscription[0] ^= 1
	callService(t, c, other, denied)
	c.owner.setBackground(true)
	callService(t, c, q, ok)
	c.owner.setBackground(false)
	callService(t, c, q, denied)
	q.Key.Method = subscribeProjects
	rand.Read(q.Subscription[:])
	callService(t, c, q, ok)
	if p.revoke(grant.ID) != nil {
		t.Fatal("revoke")
	}
	q.Key.Method = nextProjects
	callService(t, c, q, denied)
}

func TestServiceRevokedDuringRead(t *testing.T) {
	c, h := connectedPair(t, false, false)
	started := make(chan struct{})
	resume := make(chan struct{})
	h.owner.services.install(Full, nil, map[Agent]func() bool{Claude: func() bool { close(started); <-resume; return true }})
	p := h.owner.policy
	p.foreground(true)
	q := newRead(agentState, byte(Claude))
	g := share(t, h, q, "session")
	q = resolveService(t, c, q)
	req := packet(t, q)
	done := make(chan []byte, 1)
	go func() { b, _ := c.send(t.Context(), chatEvent, req); done <- b }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(resume)
		t.Fatal("read blocked")
	}
	err := p.revoke(g.ID)
	close(resume)
	if reply := <-done; err != nil || len(reply) != 17 || reply[0] != denied {
		t.Fatal("late result")
	}
	probe(t, c, control)
}

func TestServiceOnlyExactRecords(t *testing.T) {
	c, h := connectedPair(t, false, false)
	h.owner.services.install(Full, nil, nil)
	h.owner.policy.foreground(true)
	q := newRead(metadata, 0)
	share(t, h, q, "session")
	frame := packet(t, q)
	for _, raw := range [][]byte{[]byte("GET /api/debug"), []byte("127.0.0.1:1234"), []byte("hub"), []byte("/api/shutdown"), []byte("/api/codex/rpc"), []byte("browser_mcp"), frame[:83], append(frame, 0)} {
		if _, err := c.send(t.Context(), chatEvent, raw); err != errCapability {
			t.Fatal("unregistered", err)
		}
	}
	for _, lane := range []trafficKind{authorization, transition, terminalEvent, transfer} {
		if _, err := c.send(t.Context(), lane, frame); err != errCapability {
			t.Fatal("wrong lane")
		}
	}
	bad := q
	bad.Schema++
	callService(t, c, bad, incompatible)
	bad = q
	bad.Key.Method = 99
	callService(t, c, bad, unsupported)
	bad = q
	bad.Until = time.Now().Unix() - 1
	callService(t, c, bad, serviceExpired)
	bad = q
	bad.Subscription[0] = 1
	callService(t, c, bad, invalid)
	ipc := ipcSession{runtime: &Runtime{net: c.owner}, pairing: &enrollment{pins: c.owner.pins}}
	prefix, _ := hex.DecodeString(c.owner.pins.local + c.peer.ID + c.peer.Revision)
	data := append(append(prefix, c.generation[:]...), frame...)
	for _, index := range []int{0, 32, 64, 96} {
		data[index] ^= 1
		if got := ipc.serviceIPC(data); !bytes.Equal(got, []byte{stale}) {
			t.Fatal("stale IPC")
		}
		data[index] ^= 1
	}
	if got := ipc.serviceIPC(data); len(got) < 49 || got[0] != ok {
		t.Fatal("IPC offer")
	}
}

func TestProjectReaderRejectsReplacementAndOverflow(t *testing.T) {
	root := projectFixture(t)
	read := projectReader(root)
	for i := 0; i < 65; i++ {
		if err := os.Mkdir(filepath.Join(root, nonce()), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := read(t.Context()); err != errBusy {
		t.Fatal("partial list")
	}
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root + "-old") })
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := read(context.Background()); err != errDenied {
		t.Fatal("replaced root")
	}
}

func TestSubscriptionEndsWithDataLane(t *testing.T) {
	c, h := connectedPair(t, false, false)
	h.owner.services.install(Full, []WorkspaceRoot{{Path: projectFixture(t)}}, nil)
	p := h.owner.policy
	p.foreground(true)
	q := newRead(subscribeProjects, 1)
	g := share(t, h, q, "session")
	q = resolveService(t, c, q)
	rand.Read(q.Subscription[:])
	callService(t, c, q, ok)
	c.broken(chat, c.streams[streamIndex(chat, c.client)])
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.grants[g.ID] != nil && p.grants[g.ID].watch == nil
	})
	probe(t, c, control)
}
