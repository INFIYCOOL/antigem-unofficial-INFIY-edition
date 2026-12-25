package devicelink

import (
	"encoding/hex"
	"time"
)

const maxSessions = 4

// Only sent over the local authenticated pipe. Direction and guest status
// describe the handshake, never authority over a service.
type connectionInfo struct {
	Peer, Revision, Generation, Transport, Role string
	Resumed, Outbound                           bool
	Until                                       int64
}

func (n *network) connections() []connectionInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	rows := make([]connectionInfo, 0, len(n.sessions))
	for _, s := range n.sessions {
		if s.validate() != nil {
			s.cancel()
			continue
		}
		role := "paired"
		if s.peer.Guest != 0 {
			role = "guest"
		}
		rows = append(rows, connectionInfo{s.peer.ID, s.peer.Revision, hex.EncodeToString(s.generation[:]),
			s.path(), role, s.resumed, s.client, s.expires.Unix()})
	}
	return rows
}

// Keep the oldest live connection, never choose by UI selection or alias.
// A return to the foreground does not redial any retired sessions.
func (n *network) setBackground(value bool) {
	if value {
		n.policy.foreground(false)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.background.Store(value)
	if !value {
		return
	}
	var kept *session
	for _, s := range n.sessions {
		if s.ctx.Err() != nil || !time.Now().Before(s.expires) {
			continue
		}
		if kept == nil || s.admitted.Before(kept.admitted) {
			if kept != nil {
				kept.cancel()
			}
			kept = s
		} else {
			s.cancel()
		}
	}
}
