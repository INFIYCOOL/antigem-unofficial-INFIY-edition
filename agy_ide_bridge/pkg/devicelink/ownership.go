package devicelink

import (
	"crypto/sha256"
	"errors"
	"time"
)

// Inbound handlers cannot use their lease as an outbound request context.
type inboundWork struct{}

func observable(op operation) bool {
	switch op {
	case deviceMetadata, agentStatus, projectList, projectWatch, screenView, chatRead, notificationRead, fileList, fileRead:
		return true
	}
	return false
}

// The same host handle must identify the same resource for every peer.
// Input is host-wide, even if two controllers select different displays.
// Hold the slot through cancellation until the adapter finishes cleanup.
func (p *hostPolicy) contended(g *grant) bool {
	if len(p.held) >= 16 {
		return true
	}
	for l := range p.held {
		other := l.grant
		if g.Operation == linkStatus || other.Operation == linkStatus {
			continue
		}
		if g.Operation == inputControl || other.Operation == inputControl {
			if g.Operation == other.Operation {
				return true
			}
			continue
		}
		if g.Resource == other.Resource && !(g.shared && other.shared && g.Operation == other.Operation) {
			return true
		}
	}
	return false
}

var errConflict = errors.New("request_conflict")

type receiptKey struct {
	peer, revision, id string
	target
}

type outcome byte

const (
	uncertain outcome = iota
	committed
)

type receipt struct {
	digest [32]byte
	until  time.Time
	result outcome
}

// A short final commit only. Store no command bytes or response contents.
// A nil effect is a status query. An unknown result is never a retry signal.
// The service owns durable reconciliation beyond this listener and deadline.
func (l *lease) commit(id string, until time.Time, canonical []byte, effect func() error) (outcome, error) {
	if !opaque(id) || len(canonical) == 0 || len(canonical) > chunkLimit {
		return uncertain, errFrame
	}
	g := l.grant
	switch g.Operation {
	case fileReceive, fileWrite, chatWrite, chatApprove, notificationReply, terminalOpen:
	default:
		return uncertain, errDenied
	}
	p := l.session.owner.policy
	key := receiptKey{g.Peer, g.Revision, id, g.target}
	digest := sha256.Sum256(canonical)
	result := uncertain
	err := l.apply(func() error {
		now := time.Now()
		if !until.After(now) || until.After(now.Add(5*time.Minute)) {
			return errExpired
		}
		var count int
		for k, r := range p.receipts {
			if !r.until.After(now) {
				delete(p.receipts, k)
			} else if k.peer == key.peer {
				count++
			}
		}
		if r, found := p.receipts[key]; found {
			if r.digest != digest || !r.until.Equal(until) {
				return errConflict
			}
			result = r.result
			return nil
		}
		if effect == nil {
			return nil
		}
		if count >= 32 || len(p.receipts) >= 256 {
			return errBusy
		}
		if p.receipts == nil {
			p.receipts = make(map[receiptKey]receipt)
		}
		r := receipt{digest, until, uncertain}
		p.receipts[key] = r
		if err := effect(); err != nil {
			return err
		}
		r.result = committed
		p.receipts[key] = r
		result = committed
		return nil
	})
	return result, err
}
