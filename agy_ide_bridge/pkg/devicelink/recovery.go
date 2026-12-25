package devicelink

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"
)

var (
	errUDP        = errors.New("udp_unreachable")
	errRefused    = errors.New("connection_refused")
	errOffline    = errors.New("offline")
	errPermission = errors.New("network_permission")
	errAddress    = errors.New("address_changed")
)

// Only classify failures at the socket boundary. Never turn a generic TLS,
// negotiation, storage or authentication failure into a retryable error.
func reachability(err error) error {
	switch {
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return errPermission
	case errors.Is(err, syscall.ECONNREFUSED):
		return errRefused
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return errAddress
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETDOWN), errors.Is(err, context.DeadlineExceeded):
		return errOffline
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" && op.Timeout() {
		return errOffline
	}
	return err
}

// Both peers see the same initiator and TLS exporter, regardless of which
// goroutine acquired the local registry lock first.
func (s *session) initiator() string {
	if s.client {
		return s.owner.pins.local
	}
	return s.peer.ID
}
func (s *session) precedes(old *session) bool {
	if s.initiator() != old.initiator() {
		return s.initiator() < old.initiator()
	}
	return bytes.Compare(s.generation[:], old.generation[:]) < 0
}

func (n *network) verifyRoute(addr netip.AddrPort) error {
	ip := addr.Addr()
	if !ip.IsValid() || ip.Is4In6() || addr.Port() == 0 || ip.Is4() != n.bind.Addr().Is4() ||
		!(ip.IsLoopback() || ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast()) {
		return errAddress
	}
	if ip.Is6() && ip.IsLinkLocalUnicast() {
		if ip.Zone() == "" || n.bind.Addr().Zone() != "" && ip.Zone() != n.bind.Addr().Zone() {
			return errAddress
		}
	} else if ip.Zone() != "" {
		return errAddress
	}
	return nil
}

// Explicit resume/network callbacks can check liveness without running a
// heartbeat. Never send previously queued operations during recovery.
func (s *session) probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	reply, err := s.request(ctx, control, []byte{1})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
			return errOffline
		}
		return reachability(err)
	}
	if !bytes.Equal(reply, []byte{ok}) {
		s.cancel()
		return errFrame
	}
	return nil
}
