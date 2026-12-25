package devicelink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"time"
)

// Fixed layout on IPC and the authenticated v1.1 chat lane. Owner, profile,
// actor and pin revision are taken from the receiving session and registry.
// Zero Handle requests only the grant-scoped handle and build version.
const (
	serviceTag           = 9
	serviceSize          = 84
	maxServiceReply      = 17 + 8 + 1 + 64*(32+1+64)
	serviceBusy     byte = 8
	serviceOffline  byte = 9
	serviceExpired  byte = 10
)

type serviceRequest struct {
	Tag, Schema  byte
	Key          serviceKey
	ID           [16]byte
	Until        int64
	Handle       [32]byte
	Subscription [16]byte
	Cursor       uint64
}

func parseService(b []byte) (q serviceRequest, code byte) {
	if len(b) != serviceSize || b[0] != serviceTag {
		return q, unsupported
	}
	if b[1] != 1 {
		return q, incompatible
	}
	if _, err := binary.Decode(b, binary.BigEndian, &q); err != nil || q.ID == [16]byte{} {
		return q, invalid
	}
	switch q.Key.Method {
	case metadata:
		if q.Key.Slot != 0 {
			return q, unsupported
		}
	case agentState:
		if q.Key.Slot < 1 || int(q.Key.Slot) >= len(agentNames) {
			return q, unsupported
		}
	case projects, subscribeProjects, nextProjects, unsubscribeProjects:
		if q.Key.Slot < 1 || q.Key.Slot > 16 {
			return q, unsupported
		}
	default:
		return q, unsupported
	}
	watch := q.Key.Method >= subscribeProjects && q.Handle != [32]byte{}
	if watch != (q.Subscription != [16]byte{}) || q.Key.Method > subscribeProjects && !watch || q.Key.Method != nextProjects && q.Cursor != 0 {
		return q, invalid
	}
	now := time.Now().Unix()
	if q.Until <= now || q.Until > now+30 {
		return q, serviceExpired
	}
	return q, ok
}

type projectSubscription struct {
	id       [16]byte
	revision uint64
	digest   [32]byte
}

// An interrupted data lane cannot deliver further callbacks even if control
// stays alive. Release only subscriptions owned by this inbound generation.
func (s *session) dropSubscriptions() {
	p := s.owner.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, g := range p.grants {
		if g.session == s && g.watch != nil {
			g.watch = nil
			p.record(projectWatch, "interrupted")
		}
	}
}

// Pull callback. No unsolicited inbound IPC, remote callback destination,
// idle worker or retained project content. g.watch is protected by policy.mu.
func (q serviceRequest) deliver(g *grant, payload []byte) ([]byte, error) {
	if q.Key.Method < subscribeProjects {
		return payload, nil
	}
	if q.Key.Method == subscribeProjects {
		g.watch = &projectSubscription{id: q.Subscription}
	}
	w := g.watch
	if w == nil || w.id != q.Subscription {
		return nil, errDenied
	}
	digest := sha256.Sum256(payload)
	if w.digest != digest || w.revision == 0 {
		w.revision++
		w.digest = digest
	}
	result := binary.BigEndian.AppendUint64(nil, w.revision)
	if q.Cursor == w.revision {
		return result, nil
	}
	// A missed acknowledgement or cursor gap gets an authoritative snapshot.
	return append(result, payload...), nil
}

func (s *session) serviceFrame(b []byte) []byte {
	q, code := parseService(b)
	if code != ok || s.minor < 1 {
		if len(b) != serviceSize || b[0] != serviceTag || s.minor < 1 {
			return []byte{unsupported}
		}
		return append([]byte{code}, b[4:20]...)
	}
	payload, err := s.dispatch(q)
	switch err {
	case nil:
	case errBusy:
		code = serviceBusy
	case errExpired:
		code = serviceExpired
	case errVersion:
		code = incompatible
	default:
		code = denied
	}
	response := append([]byte{code}, q.ID[:]...)
	if code != ok {
		return response
	}
	return append(response, payload...)
}

func (s *session) dispatch(q serviceRequest) ([]byte, error) {
	p := s.owner.policy
	entry := s.owner.services.lookup(q.Key)
	if entry == nil {
		return nil, errDenied
	}
	p.mu.Lock()
	var grant *grant
	for _, g := range p.grants {
		if p.allowed(g, s, entry.target) {
			grant = g
			break
		}
	}
	if grant == nil || s.owner.background.Load() {
		p.record(entry.Operation, "denied")
		p.mu.Unlock()
		return nil, errDenied
	}
	if q.Handle == [32]byte{} {
		p.mu.Unlock()
		version := bridgeVersion()
		if !validLabel(version) || version == "unknown" {
			return nil, errVersion
		}
		return append(grant.handle[:], version...), nil
	}
	if grant.handle != q.Handle || q.Key.Method > subscribeProjects && (grant.watch == nil || grant.watch.id != q.Subscription) {
		p.mu.Unlock()
		return nil, errDenied
	}
	// Stop has independent control capacity and can retire an in-flight refresh.
	if q.Key.Method == unsubscribeProjects {
		grant.watch = nil
		if grant.work != nil {
			grant.work.cancel()
		}
		p.record(projectWatch, "unsubscribed")
		p.mu.Unlock()
		return nil, nil
	}
	if q.Key.Method == subscribeProjects && grant.watch != nil {
		p.mu.Unlock()
		return nil, errBusy
	}
	l, err := p.openLocked(s, entry.target)
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer l.close()
	ctx, cancel := context.WithDeadline(l, time.Unix(q.Until, 0))
	defer cancel()
	data, err := entry.read(ctx)
	if err != nil {
		return nil, err
	}
	var result []byte
	err = l.apply(func() error {
		if time.Now().Unix() >= q.Until {
			return errExpired
		}
		if s.owner.background.Load() {
			return errDenied
		}
		var e error
		result, e = q.deliver(grant, data)
		return e
	})
	return result, err
}

// Local owner binding precedes the exact peer record. Keep operation failures
// inside the authenticated event so refusal cannot tear down sibling peers.
func (s *ipcSession) serviceIPC(data []byte) []byte {
	if len(data) != 128+serviceSize || s.pairing == nil {
		return []byte{denied}
	}
	n := s.runtime.currentNetwork()
	if n == nil || n.pins != s.pairing.pins || n.pins.local != hex.EncodeToString(data[:32]) {
		return []byte{stale}
	}
	peer := hex.EncodeToString(data[32:64])
	c := n.lookup(peer)
	if c == nil || c.peer.Revision != hex.EncodeToString(data[64:96]) || !bytes.Equal(c.generation[:], data[96:128]) {
		return []byte{stale}
	}
	q, code := parseService(data[128:])
	if code != ok {
		return []byte{code}
	}
	ctx, cancel := context.WithTimeout(n.ctx, 2*time.Second)
	defer cancel()
	kind := chatEvent
	if q.Key.Method == unsubscribeProjects {
		kind = stop
	} else if s.background {
		return []byte{denied}
	}
	reply, err := c.send(ctx, kind, data[128:])
	switch {
	case errors.Is(err, errCapability):
		return []byte{unsupported}
	case errors.Is(err, errBusy):
		return []byte{serviceBusy}
	case err != nil:
		return []byte{serviceOffline}
	case n.lookup(peer) != c || c.validate() != nil:
		return []byte{stale}
	case len(reply) == 1 && reply[0] == denied:
		return reply
	case len(reply) < 17 || len(reply) > maxServiceReply || !bytes.Equal(reply[1:17], q.ID[:]):
		return []byte{invalid}
	case reply[0] != ok:
		if len(reply) != 17 {
			return []byte{invalid}
		}
		return reply[:1]
	}
	return reply
}
