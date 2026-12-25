package devicelink

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net/netip"
	"time"
)

func (r *Runtime) activate(cert tls.Certificate, pins pinStore, fallback bool) (*network, error) {
	if err := r.enable(); err != nil {
		return nil, publicFailure(reachability(err))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.net != nil || r.ctx.Err() != nil || r.udp == nil {
		return nil, errBusy
	}
	n, err := listen(r.ctx, r.udp, cert, pins, fallback, r.opts.Mode == Headless, &r.services)
	if err != nil {
		r.udp.Close()
		r.udp = nil
		return nil, err
	}
	r.net = n
	if r.opts.Mode != Headless {
		r.workers.Go(func() {
			timer := time.NewTimer(time.Until(cert.Leaf.NotAfter))
			defer timer.Stop()
			select {
			case <-n.ctx.Done():
			case <-timer.C:
				r.mu.Lock()
				if r.net == n {
					r.stopNetwork()
				}
				r.mu.Unlock()
			}
		})
	}
	return n, nil
}

func (r *Runtime) currentNetwork() *network {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.net
}

// Only the DL02 owner can activate the network. A new pairing scope cannot
// inherit a previous installation's transport key or live sessions.
func (s *ipcSession) link(q pairRequest) (pairResult, error) {
	r := s.runtime
	e := s.pairing
	out := pairResult{Local: e.id}
	n := r.currentNetwork()
	switch q.Action {
	case "permissions", "foreground", "background", "reviewStatus", "reviewService", "decide", "revokeGrant", "stopGrants", "readStatus", "checkAccess":
		if n == nil || n.pins.local != e.id {
			return out, errOffline
		}
		return n.permissionCommand(q)
	case "lendDesktop":
		return out, s.lend(n, q)
	case "withdrawDesktop":
		s.withdraw()
		return out, nil
	case "prepare":
		if n != nil {
			return out, errBusy
		}
		p, err := propose()
		if err != nil {
			return out, err
		}
		s.proposal = p
		out.Sign = p.message()
		return out, nil
	case "listen":
		p := s.proposal
		s.proposal = nil
		sig, err := hex.DecodeString(q.Signature)
		if err != nil {
			return out, errChanged
		}
		pub, _ := hex.DecodeString(e.key)
		cert, err := p.certificate(e.pins, pub, sig)
		if err != nil {
			return out, err
		}
		n, err = r.activate(cert, e.pins, q.Fallback)
		if err != nil {
			return out, err
		}
		n.setBackground(s.background)
		out.Address = n.bind.String()
		out.Fallback = n.tcp != nil
		return out, nil
	case "offline":
		s.withdraw()
		s.proposal = nil
		r.disable()
		return out, nil
	case "sessions", "connect", "connection", "disconnect", "probe":
		if n == nil || n.pins.local != e.id {
			return out, errNetwork
		}
		snapshot := func() pairResult {
			rows := n.connections()
			out.Sessions = &rows
			out.Profile = n.pins.profile
			return out
		}
		if q.Action == "sessions" {
			return snapshot(), nil
		}
		conn := n.lookup(q.Peer)
		if _, err := n.pins.active(q.Peer, q.Revision); err != nil {
			return out, err
		}
		if q.Action == "connect" && (conn == nil || conn.ctx.Err() != nil) {
			addr, err := netip.ParseAddrPort(q.Address)
			if err != nil {
				return out, errAddress
			}
			conn, err = n.dial(r.ctx, q.Peer, addr)
			if err != nil {
				// Trust and protocol failures stay terminal even if another
				// connection appeared while this dial was in progress.
				if !errors.Is(err, errBusy) && !errors.Is(err, context.Canceled) {
					return out, publicFailure(err)
				}
				// The opposite dial may have won the tie. Only return an already
				// authenticated session for this exact pin.
				conn = n.lookup(q.Peer)
				if conn == nil || conn.ctx.Err() != nil {
					return out, publicFailure(err)
				}
			}
		}
		if conn == nil || conn.ctx.Err() != nil {
			return out, errOffline
		}
		if q.Revision != "" && conn.peer.Revision != q.Revision {
			return out, errChanged
		}
		if q.Action == "probe" {
			if err := conn.probe(r.ctx); err != nil {
				return out, publicFailure(err)
			}
		}
		if q.Action == "disconnect" {
			if q.Generation != hex.EncodeToString(conn.generation[:]) {
				return out, errChanged
			}
			conn.cancel()
			return snapshot(), nil
		}
		if err := conn.validate(); err != nil {
			conn.cancel()
			return out, err
		}
		out.Remote = conn.peer.ID
		out.Transport = conn.path()
		out.Generation = hex.EncodeToString(conn.generation[:])
		out.Resumed = conn.resumed
		out.Until = conn.expires.Unix()
		return snapshot(), nil
	default:
		result, err := e.step(q)
		if n != nil && (q.Action == "revoke" || q.Action == "pause" || q.Action == "resume" || q.Action == "forget") {
			if revokeErr := n.policy.invalidate(q.Peer); revokeErr != nil && err == nil {
				err = revokeErr
			}
			if conn := n.lookup(q.Peer); conn != nil {
				conn.cancel()
			}
		}
		return result, err
	}
}

func (n *network) ready() bool { return n.ctx.Err() == nil && time.Now().Before(n.cert.Leaf.NotAfter) }

func publicFailure(err error) error {
	for _, cause := range []error{errVersion, errCapability, errBusy, errChanged, errExpired, errStorage, errUDP, errOffline, errAddress, errPermission, errRefused} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	return errNetwork
}
