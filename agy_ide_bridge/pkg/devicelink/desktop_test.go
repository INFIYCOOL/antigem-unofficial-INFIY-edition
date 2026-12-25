package devicelink

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDesktopReaderNeverOwnsRuntime(t *testing.T) {
	c, h := connectedPair(t, false, false)
	r := &Runtime{ctx: t.Context(), opts: Options{IPC: true, State: t.TempDir(), Profile: uuid.NewString()}, net: c.owner}
	parent := ipcSession{runtime: r, pairing: &enrollment{pins: c.owner.pins}}
	key := bytes.Repeat([]byte{6}, 32)
	req := pairRequest{Peer: c.peer.ID, Revision: c.peer.Revision, Key: hex.EncodeToString(key)}
	if parent.lend(c.owner, req) != errChanged {
		t.Fatal("no generation")
	}
	req.Generation = hex.EncodeToString(c.generation[:])
	if err := parent.lend(c.owner, req); err != nil {
		t.Fatal(err)
	}
	defer parent.withdraw()
	if parent.lend(c.owner, req) != errBusy {
		t.Fatal("second lease")
	}
	id := sha256.Sum256(key)
	name := filepath.Join(r.opts.State, "r-"+hex.EncodeToString(id[:8]))
	open := func() *client {
		conn, err := net.DialTimeout("unix", name, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		boot := make([]byte, 40)
		boot[39] = 1
		conn.Write(boot)
		reader := &client{t, conn, key, nil, r}
		reader.header = reader.event(ok)[:headerSize]
		return reader
	}
	first := open()
	first.send(lifecycle, stopLink, nil)
	first.event(denied)
	first.send(provider, registerProvider, nil)
	first.event(denied)
	first.send(enrollmentCapability, 1, []byte(`{"Action":"offline"}`))
	first.event(denied)
	prefix, _ := hex.DecodeString(c.owner.pins.local + c.peer.ID + c.peer.Revision + req.Generation)
	first.send(serviceCapability, 1, append(prefix, packet(t, newRead(subscribeProjects, 1))...))
	first.event(denied)
	prefix[32] ^= 1
	first.send(serviceCapability, 1, append(prefix, packet(t, newRead(metadata, 0))...))
	first.event(denied)
	first.Close()
	second := open()
	if bytes.Equal(first.header[11:27], second.header[11:27]) {
		t.Fatal("challenge reused")
	}
	second.key = make([]byte, 32)
	second.send(enrollmentCapability, 1, []byte(`{"Action":"sessions"}`))
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Fatal("bad MAC accepted")
	}
	second.Close()
	third := open()
	parent.withdraw()
	if _, err := third.Read(make([]byte, 1)); err == nil {
		t.Fatal("withdrawal retained an idle reader")
	}
	third.Close()
	probe(t, c, control)
	probe(t, h, control)
}

func TestDesktopReaderRefusesGuest(t *testing.T) {
	c, _ := connectedPair(t, false, true)
	parent := ipcSession{runtime: &Runtime{opts: Options{IPC: true}}, pairing: &enrollment{pins: c.owner.pins}}
	req := pairRequest{Peer: c.peer.ID, Revision: c.peer.Revision, Generation: hex.EncodeToString(c.generation[:]), Key: nonce()}
	if parent.lend(c.owner, req) == nil {
		parent.withdraw()
		t.Fatal("guest reader")
	}
}
