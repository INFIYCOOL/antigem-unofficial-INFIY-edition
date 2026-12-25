package devicelink

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
)

const (
	pathQUIC = 1
	pathTCP  = 2
)

type network struct {
	services   *serviceRegistry
	ctx        context.Context
	cancel     context.CancelFunc
	cert       tls.Certificate
	pins       pinStore
	policy     *hostPolicy
	cache      tls.ClientSessionCache
	transport  *quic.Transport
	listener   *quic.Listener
	tcp        net.Listener
	bind       netip.AddrPort
	workers    sync.WaitGroup
	mu         sync.Mutex
	sessions   map[string]*session
	background atomic.Bool
	joining    map[[32]byte]*join
}

func quicPolicy() *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout: 1200 * time.Millisecond, MaxIdleTimeout: idle,
		MaxIncomingStreams: classes, MaxIncomingUniStreams: -1,
		InitialStreamReceiveWindow: 64 << 10, MaxStreamReceiveWindow: 64 << 10,
		InitialConnectionReceiveWindow: 256 << 10, MaxConnectionReceiveWindow: maxLanes * (64 << 10),
		Allow0RTT: false, EnableDatagrams: false,
	}
}

func listen(ctx context.Context, udp net.PacketConn, cert tls.Certificate, pins pinStore, fallback, operator bool, services *serviceRegistry) (*network, error) {
	policy, err := loadPolicy(pins, operator)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	n := &network{ctx: ctx, cancel: cancel, cert: cert, pins: pins, policy: policy, cache: tls.NewLRUClientSessionCache(16),
		bind: udp.LocalAddr().(*net.UDPAddr).AddrPort(), sessions: make(map[string]*session), joining: make(map[[32]byte]*join)}
	n.services = services
	slots := make(chan struct{}, 12)
	n.transport = &quic.Transport{Conn: udp, VerifySourceAddress: func(net.Addr) bool { return true },
		ConnContext: func(ctx context.Context, _ *quic.ClientInfo) (context.Context, error) {
			select {
			case slots <- struct{}{}:
				context.AfterFunc(ctx, func() { <-slots })
				return context.WithValue(ctx, handshakePin{}, new(Pin)), nil
			default:
				return nil, errBusy
			}
		}}
	if fallback {
		n.tcp, err = net.Listen("tcp", n.bind.String())
		if err != nil {
			cancel()
			return nil, errNetwork
		}
	}
	n.listener, err = n.transport.Listen(n.serverTLS(), quicPolicy())
	if err != nil {
		cancel()
		if n.tcp != nil {
			n.tcp.Close()
		}
		n.transport.Close()
		return nil, errNetwork
	}
	n.workers.Go(n.acceptQUIC)
	if n.tcp != nil {
		n.workers.Go(n.acceptTCP)
	}
	return n, nil
}
func (n *network) close() {
	n.mu.Lock()
	n.cancel()
	n.mu.Unlock()
	if n.tcp != nil {
		n.tcp.Close()
	}
	n.listener.Close()
	n.transport.Close()
	n.workers.Wait()
}
func (n *network) lookup(id string) *session {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sessions[id]
}

func rejectQUIC(q *quic.Conn, err error) {
	code := quic.ApplicationErrorCode(1)
	switch err {
	case errVersion:
		code = 2
	case errCapability:
		code = 3
	case errBusy:
		code = 4
	}
	q.CloseWithError(code, "")
}

func negotiationError(err error) error {
	var app *quic.ApplicationError
	if errors.As(err, &app) {
		switch app.ErrorCode {
		case 2:
			return errVersion
		case 3:
			return errCapability
		case 4:
			return errBusy
		}
	}
	var transport *quic.TransportError
	if errors.As(err, &transport) && transport.ErrorCode == 0x178 {
		return errVersion
	} // TLS no_application_protocol
	return err
}

func (n *network) acceptQUIC() {
	if n.policy.operator {
		defer n.cancel() // a dead accept loop must withdraw headless readiness
	}
	for {
		q, err := n.listener.Accept(n.ctx)
		if err != nil {
			return
		}
		n.workers.Go(func() {
			ctx, cancel := context.WithTimeout(n.ctx, setup)
			defer cancel()
			if _, err := n.setupQUIC(ctx, q, Pin{}, false); err != nil {
				rejectQUIC(q, err)
			}
		})
	}
}

func (n *network) dial(ctx context.Context, id string, addr netip.AddrPort) (*session, error) {
	ctx, cancel := context.WithTimeout(ctx, setup)
	defer cancel()
	stop := context.AfterFunc(n.ctx, cancel)
	defer stop()
	s, err := n.connect(ctx, id, addr)
	if err != nil {
		return nil, negotiationError(err)
	}
	// Do not announce success until both sides have admitted this generation.
	reply, err := s.request(ctx, control, []byte{1})
	if err != nil || !bytes.Equal(reply, []byte{ok}) {
		s.cancel()
		if err != nil {
			return nil, err
		}
		return nil, errFrame
	}
	return s, nil
}

func (n *network) connect(ctx context.Context, id string, addr netip.AddrPort) (*session, error) {
	if err := n.verifyRoute(addr); err != nil {
		return nil, err
	}
	peer, err := n.pins.active(id, "")
	if err != nil {
		return nil, err
	}

	checked := make(chan error, 1)
	q, err := n.transport.Dial(ctx, net.UDPAddrFromAddrPort(addr), n.clientTLS(peer, "quic", func(e error) { checked <- e }), quicPolicy())
	if err == nil {
		s, e := n.setupQUIC(ctx, q, peer, true)
		if e != nil {
			rejectQUIC(q, e)
		}
		return s, e
	}
	// Only a silent handshake timeout before certificate verification qualifies.
	// TLS alerts, version errors, application rejections and caller cancellation are terminal.
	select {
	case auth := <-checked:
		if auth != nil {
			return nil, auth
		}
		return nil, err
	default:
	}
	var timeout *quic.IdleTimeoutError
	if !errors.As(err, &timeout) || ctx.Err() != nil {
		return nil, reachability(err)
	}
	if n.tcp == nil {
		return nil, errUDP
	}
	if _, err = n.pins.active(id, peer.Revision); err != nil {
		return nil, err
	}
	return n.dialTCP(ctx, peer, addr)
}

func (n *network) setupQUIC(ctx context.Context, q *quic.Conn, expected Pin, client bool) (*session, error) {
	if !client {
		expected = *q.Context().Value(handshakePin{}).(*Pin)
	}
	cs := q.ConnectionState().TLS
	peer, err := n.authenticate(cs, expected)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	abort := context.AfterFunc(ctx, func() { q.CloseWithError(1, "") })
	defer abort()
	id, err := group(cs)
	if err != nil {
		return nil, err
	}
	s := n.candidate(cs, peer, id, client)
	s.quic = q
	defer func() {
		if s.idleTimer == nil {
			s.cancel()
		}
	}()
	// Both sides open their own control and bulk streams. A stream becomes
	// visible to AcceptStream only once its first bytes have been written.
	s.minor = 1
	for i := 0; i < s.laneCount(); i++ {
		if client == initiatedByDialer(i) {
			c, err := q.OpenStreamSync(ctx)
			if err != nil {
				return nil, err
			}
			s.streams[i] = c
			c.SetDeadline(deadline)
			if err = binary.Write(c, binary.BigEndian, trafficHello(pathQUIC, byte(i), s.generation, s.minor)); err != nil {
				return nil, err
			}
		} else {
			c, err := q.AcceptStream(ctx)
			if err != nil {
				return nil, err
			}
			s.streams[i] = c
			c.SetDeadline(deadline)
			var h hello
			if err = binary.Read(c, binary.BigEndian, &h); err != nil {
				return nil, err
			}
			if err = h.check(pathQUIC); err != nil {
				return nil, err
			}

			if i == 0 || i == 2 {
				s.minor = min(h.High, 1)
			}
			if min(h.High, 1) != s.minor || h.Lane != byte(i) || h.Generation != s.generation {
				return nil, errFrame
			}
		}
	}
	if !abort() || ctx.Err() != nil {
		return nil, context.Canceled
	}
	if err = n.publish(s); err != nil {
		return nil, err
	}
	return s, nil
}

// TLS/TCP has no native independent streams. Keep one socket per direction
// and class. The first connection's TLS exporter binds all subsequent joins.
type join struct {
	peer Pin
	leaf []byte
	next chan joined
}

type joined struct {
	lane, minor byte
	conn        *tls.Conn
}

func group(cs tls.ConnectionState) ([32]byte, error) {
	b, err := cs.ExportKeyingMaterial("EXPORTER-AntiGem-Link-v1", nil, 32)
	if err != nil {
		return [32]byte{}, err
	}
	return [32]byte(b), nil
}

func (n *network) acceptTCP() {
	if n.policy.operator {
		defer n.cancel() // a dead accept loop must withdraw headless readiness
	}
	slots := make(chan struct{}, 20)
	config := n.serverTLS()
	for {
		conn, err := n.tcp.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			n.workers.Go(func() {
				defer func() { <-slots }()
				c := tls.Server(conn, config)
				if !n.receiveTCP(c) {
					conn.Close()
				}
			})
		default:
			conn.Close()
		}
	}
}

func (n *network) receiveTCP(c *tls.Conn) bool {
	ctx, cancel := context.WithTimeout(n.ctx, setup)
	defer cancel()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	var verified Pin
	ctx = context.WithValue(ctx, handshakePin{}, &verified)
	stop := context.AfterFunc(n.ctx, func() { c.NetConn().Close() })
	defer stop()
	if c.HandshakeContext(ctx) != nil {
		return false
	}
	cs := c.ConnectionState()
	peer, err := n.authenticate(cs, verified)
	if err != nil {
		return false
	}
	var h hello
	if binary.Read(c, binary.BigEndian, &h) != nil {
		return false
	}
	if err = h.check(pathTCP); err != nil {
		// Authenticated v1 negotiation refusal. Zero major or feature mask is
		// reserved and decoded by the same hello validator on the initiator.
		reject := greeting(pathTCP, h.Lane, h.Generation)
		if err == errVersion {
			reject.Major = 0
		} else if err == errCapability {
			reject.Features = 0
		} else {
			return false
		}
		binary.Write(c, binary.BigEndian, reject)
		return false
	}
	if h.Lane != 0 {
		n.mu.Lock()
		j := n.joining[h.Generation]
		n.mu.Unlock()
		if j == nil || j.peer.ID != peer.ID || j.peer.Revision != peer.Revision || !bytes.Equal(j.leaf, cs.PeerCertificates[0].Raw) {
			return false
		}
		select {
		case j.next <- joined{h.Lane, min(h.High, 1), c}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	id, err := group(cs)
	if err != nil || id != h.Generation {
		return false
	}
	j := &join{peer, cs.PeerCertificates[0].Raw, make(chan joined)}
	n.mu.Lock()
	n.joining[id] = j
	n.mu.Unlock()
	defer func() { n.mu.Lock(); delete(n.joining, id); n.mu.Unlock() }()
	s := n.candidate(cs, peer, id, false)
	s.streams[0] = c
	s.minor = min(h.High, 1)
	for i := 0; i < s.laneCount(); i++ {
		if i > 0 {
			select {
			case extra := <-j.next:
				s.streams[i] = extra.conn
				if int(extra.lane) != i || extra.minor != s.minor {
					s.shutdown()
					return false
				}
			case <-ctx.Done():
				s.shutdown()
				return false
			}
		}
		if binary.Write(s.streams[i], binary.BigEndian, trafficHello(pathTCP, byte(i), id, s.minor)) != nil {
			s.shutdown()
			return false
		}
	}
	if n.publish(s) != nil {
		s.shutdown()
		return false
	}
	return true
}

func (n *network) dialTCP(ctx context.Context, peer Pin, addr netip.AddrPort) (result *session, err error) {
	d := net.Dialer{LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(n.bind.Addr(), 0))}
	deadline, _ := ctx.Deadline()
	var s *session
	var leaf []byte
	defer func() {
		if err != nil && s != nil {
			s.shutdown()
		}
	}()
	for i := 0; i == 0 || i < s.laneCount(); i++ {
		raw, e := d.DialContext(ctx, "tcp", addr.String())
		if e != nil {
			return nil, reachability(e)
		}
		stop := context.AfterFunc(ctx, func() { raw.Close() })
		defer stop()
		c := tls.Client(raw, n.clientTLS(peer, "tcp", func(error) {}))
		c.SetDeadline(deadline)
		if e = c.HandshakeContext(ctx); e != nil {
			raw.Close()
			return nil, e
		}
		cs := c.ConnectionState()
		if i == 0 {
			id, e := group(cs)
			if e != nil {
				raw.Close()
				return nil, e
			}
			s = n.candidate(cs, peer, id, true)
			s.minor = 1
			leaf = cs.PeerCertificates[0].Raw
		} else if !bytes.Equal(leaf, cs.PeerCertificates[0].Raw) {
			raw.Close()
			return nil, errChanged
		}
		s.streams[i] = c
		h := trafficHello(pathTCP, byte(i), s.generation, s.minor)
		if e = binary.Write(c, binary.BigEndian, h); e != nil {
			return nil, e
		}
		var reply hello
		if e = binary.Read(c, binary.BigEndian, &reply); e != nil {
			return nil, e
		}
		if e = reply.check(pathTCP); e != nil {
			return nil, e
		}
		if i == 0 && reply.High == 0 {
			s.minor, h.High = 0, 0
		}
		if reply != h {
			return nil, errFrame
		}
	}
	if err = n.publish(s); err != nil {
		return nil, err
	}
	return s, nil
}
