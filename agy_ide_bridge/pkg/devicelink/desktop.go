package devicelink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"path/filepath"
	"runtime"
	"time"

	"github.com/google/uuid"
)

// Only the authenticated parent may lend an already verified generation.
// One private local reader at a time. EOF here never drains the runtime.
type desktopLoan struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *ipcSession) withdraw() {
	if s.loan != nil {
		s.loan.cancel()
		<-s.loan.done
		s.loan = nil
	}
}

func (s *ipcSession) lend(n *network, q pairRequest) error {
	if runtime.GOOS == "android" || !s.runtime.opts.IPC || s.background || n == nil ||
		n.background.Load() || n.pins != s.pairing.pins || !opaque(q.Key) {
		return errDenied
	}
	c := n.lookup(q.Peer)
	if c == nil || c.peer.Guest != 0 || c.peer.Revision != q.Revision ||
		hex.EncodeToString(c.generation[:]) != q.Generation || c.validate() != nil {
		return errChanged
	}
	if s.loan != nil {
		return errBusy
	}
	// Private DL01 state directory. No abstract names, TCP fallback, path
	// from the caller, or removal of another process's socket.
	key, _ := hex.DecodeString(q.Key)
	id := sha256.Sum256(key)
	name := filepath.Join(s.runtime.opts.State, "r-"+hex.EncodeToString(id[:8]))
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return errStorage
	}
	ctx, cancel := context.WithCancel(c.ctx)
	loan := &desktopLoan{cancel, make(chan struct{})}
	s.loan = loan
	r := s.runtime
	go func() {
		defer close(loan.done)
		defer cancel()
		defer clear(key)
		defer listener.Close()
		stop := context.AfterFunc(ctx, func() { listener.Close() })
		defer stop()
		for ctx.Err() == nil {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			closeConn := context.AfterFunc(ctx, func() { conn.Close() })
			// A fresh challenge prevents replay, even with the same parent
			// and epoch. Unlike the parent pipe this never accepts a key.
			reader := ipcSession{runtime: r, pipe: conn, pairing: &enrollment{pins: n.pins}, borrowed: c}
			copy(reader.key[:], key)
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			reader.serve(uuid.New())
			closeConn()
			conn.Close()
		}
	}()
	return nil
}

func (s *ipcSession) desktopRead(capability, command byte, data []byte) (byte, []byte) {
	c := s.borrowed
	n := c.owner
	if command != 1 || n.background.Load() || n.lookup(c.peer.ID) != c || c.validate() != nil {
		return denied, nil
	}
	if conn, ok := s.pipe.(net.Conn); ok {
		conn.SetDeadline(c.expires)
	}
	switch capability {
	case enrollmentCapability:
		if !bytes.Equal(data, []byte(`{"Action":"sessions"}`)) {
			return denied, nil
		}
		for _, row := range n.connections() {
			if row.Peer == c.peer.ID && row.Generation == hex.EncodeToString(c.generation[:]) {
				out, err := json.Marshal(pairResult{Local: n.pins.local, Profile: n.pins.profile, Sessions: &[]connectionInfo{row}})
				if err == nil {
					return ok, out
				}
			}
		}
	case serviceCapability:
		if len(data) == 128+serviceSize && hex.EncodeToString(data[32:64]) == c.peer.ID &&
			bytes.Equal(data[96:128], c.generation[:]) {
			q, code := parseService(data[128:])
			if code == ok && (q.Key.Method == metadata || q.Key.Method == agentState || q.Key.Method == projects) {
				return ok, s.serviceIPC(data)
			}
		}
	}
	return denied, nil
}
