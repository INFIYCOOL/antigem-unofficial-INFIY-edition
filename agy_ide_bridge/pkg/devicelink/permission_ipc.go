package devicelink

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"time"
)

// Local, authenticated IPC only. No remote frame opens a prompt, selects
// an actor, changes policy or enumerates a host's resources.
func (n *network) permissionCommand(q pairRequest) (pairResult, error) {
	p := n.policy
	out := pairResult{Local: n.pins.local}
	if p.operator || n.ctx.Err() != nil {
		return out, errDenied
	}
	switch q.Action {
	case "foreground", "background":
		if q.Action == "foreground" && n.background.Load() {
			return out, errDenied
		}
		p.foreground(q.Action == "foreground")
	case "checkAccess":
		p.mu.Lock()
		defer p.mu.Unlock()
		g := p.grants[q.Decision]
		if g == nil || g.session == nil || g.work == nil || g.work.Err() != nil ||
			g.Actor == deviceActor || !p.allowed(g, g.session, g.target) {
			return out, errDenied
		}
		out.Grants = []permission{g.permission}
	case "permissions":
		out.Profile = p.pins.profile
		out.Services = n.services.options()
		p.mu.Lock()
		defer p.mu.Unlock()
		if r := p.pending; r != nil {
			if time.Now().Unix() >= r.Until || !p.connected(r.session) || !r.binding.valid() {
				p.pending = nil
			} else {
				out.Review = &r.permission
				out.Guest = r.session.peer.Guest
				out.Reason = capabilities[r.Operation].reason
			}
		}
		for _, g := range p.grants {
			out.Grants = append(out.Grants, g.permission)
		}
		sort.Slice(out.Grants, func(i, j int) bool { return out.Grants[i].ID < out.Grants[j].ID })
		out.Audit = append([]event(nil), p.audit...)
	case "reviewStatus", "reviewService", "readStatus":
		s := n.lookup(q.Peer)
		if s == nil || q.Generation != hex.EncodeToString(s.generation[:]) || q.Revision != s.peer.Revision {
			return out, errDenied
		}
		if q.Action != "readStatus" {
			b := statusBinding()
			if q.Action == "reviewService" {
				k := serviceKey{q.Method, q.Slot}
				entry := n.services.lookup(k)
				if entry == nil || entry.key != k || entry.Resource != q.Resource || s.minor < 1 {
					return out, errDenied
				}
				b = entry.binding
			}
			r, err := p.review(s, b)
			if err != nil {
				return out, err
			}
			out.Review = &r
			out.Guest = s.peer.Guest
		} else {
			age, resumed, err := s.readStatus(n.ctx)
			if err != nil {
				return out, err
			}
			out.Age, out.Resumed = age, resumed
		}
	case "decide":
		return out, p.decide(q.Decision, q.Choice, q.Until)
	case "revokeGrant":
		return out, p.revoke(q.Decision)
	case "stopGrants":
		p.mu.Lock()
		defer p.mu.Unlock()
		p.pending = nil
		for _, g := range p.grants {
			p.remove(g, "revoked")
		}
		return out, p.save()
	default:
		return out, errDenied
	}
	return out, nil
}

type statusOffer struct {
	token string
	grant *grant
	epoch uint64
	until time.Time
}

// The fixed v1 device diagnostic uses the control lane.
// A direction-local, single-use negotiation never authorizes another lane,
// generation, grant or actor. No resource handle or policy ID is disclosed.
func (s *session) statusFrame(b []byte) []byte {
	if len(b) < 3 || b[1] != 1 || b[2] != 1 {
		return []byte{unsupported}
	}
	p := s.owner.policy
	t := statusBinding().target
	switch {
	case b[0] == 2 && len(b) == 3:
		p.mu.Lock()
		defer p.mu.Unlock()
		s.offer = statusOffer{}
		for _, g := range p.grants {
			if g.work == nil && p.allowed(g, s, t) {
				s.offer = statusOffer{nonce(), g, p.epoch, time.Now().Add(5 * time.Second)}
				return append([]byte{ok}, s.offer.token...)
			}
		}
		p.record(linkStatus, "denied")
	case b[0] == 3 && len(b) == 67:
		o := s.offer
		s.offer = statusOffer{}
		p.mu.Lock()
		if o.grant == nil || o.token != string(b[3:]) || !time.Now().Before(o.until) ||
			o.epoch != p.epoch || p.grants[o.grant.ID] != o.grant {
			p.mu.Unlock()
			return []byte{denied}
		}
		l, err := p.openLocked(s, t)
		p.mu.Unlock()
		if err != nil {
			return []byte{denied}
		}
		defer l.close()
		reply := make([]byte, 10)
		if l.apply(func() error {
			if s.resumed {
				reply[1] = 1
			}
			binary.BigEndian.PutUint64(reply[2:], uint64(time.Since(s.admitted)/time.Second))
			return nil
		}) == nil {
			return reply
		}
	default:
		return []byte{unsupported}
	}
	return []byte{denied}
}

func (s *session) readStatus(ctx context.Context) (uint64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	offer, err := s.send(ctx, authorization, []byte{2, 1, 1})
	if err != nil {
		return 0, false, publicFailure(err)
	}
	if len(offer) != 65 || offer[0] != ok || !opaque(string(offer[1:])) {
		return 0, false, errDenied
	}
	response, err := s.send(ctx, authorization, append([]byte{3, 1, 1}, offer[1:]...))
	if err != nil {
		return 0, false, publicFailure(err)
	}
	if len(response) != 10 || response[0] != ok || response[1] > 1 {
		return 0, false, errDenied
	}
	return binary.BigEndian.Uint64(response[2:]), response[1] == 1, nil
}
