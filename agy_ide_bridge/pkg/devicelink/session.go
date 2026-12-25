package devicelink

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
)

const (
	control = iota
	bulk
	input
	chat
	terminal
	classes
	lanes    = 4 // v1.0 base streams
	maxLanes = 2 * classes
	idle     = 60 * time.Second
	setup    = 4 * time.Second
)

var errFrame = errors.New("invalid_frame")

// The base greeting remains readable by v1.0 peers.
type hello struct {
	Major, Low, High, Features, Streams, Path, Lane byte
	Limit                                           uint32
	Generation                                      [32]byte
}

func greeting(path, lane byte, id [32]byte) hello {
	return hello{1, 0, 0, 3, lanes, path, lane, chunkLimit, id}
}
func trafficHello(path, lane byte, id [32]byte, minor byte) hello {
	h := greeting(path, lane, id)
	h.High = minor
	if lane >= lanes {
		h.Streams = maxLanes
	}
	return h
}

// Base lanes 0,1 and 2,3. Minor 1 adds lanes 4..6 and 7..9.
func streamIndex(class int, dialer bool) int {
	if class < input {
		if dialer {
			return class
		}
		return class + 2
	}
	if dialer {
		return lanes + class - input
	}
	return lanes + classes - input + class - input
}

func initiatedByDialer(i int) bool {
	return i < 2 || i >= lanes && i < streamIndex(input, false)
}

func (s *session) laneCount() int {
	if s.minor == 0 {
		return lanes
	}
	return maxLanes
}

func (h hello) check(path byte) error {
	if h.Major != 1 || h.Low != 0 {
		return errVersion
	}
	streams := byte(lanes)
	if h.Lane >= lanes && h.High >= 1 {
		streams = maxLanes
	}
	if h.Features != 3 || h.Streams != streams || h.Path != path || h.Limit != chunkLimit {
		return errCapability
	}
	if h.Lane >= streams || h.Generation == [32]byte{} {
		return errFrame
	}
	return nil
}

type channel interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

func writeFrame(w io.Writer, b []byte, limit int) error {
	if len(b) == 0 || len(b) > limit {
		return errFrame
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(b)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}
func readFrame(r io.Reader, limit int) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n == 0 || n > uint32(limit) {
		return nil, errFrame
	}
	data := make([]byte, n)
	_, err := io.ReadFull(r, data)
	return data, err
}

type session struct {
	owner      *network
	peer       Pin
	generation [32]byte
	expires    time.Time
	resumed    bool
	quic       *quic.Conn
	client     bool
	minor      byte
	streams    [maxLanes]channel
	traffic    scheduler
	ctx        context.Context
	cancel     context.CancelFunc
	idleTimer  *time.Timer
	admitted   time.Time
	offer      statusOffer // inbound control lane only
}

func (s *session) path() string {
	if s.quic != nil {
		return "quic"
	}
	return "tls-tcp"
}
func (s *session) validate() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(s.expires) {
		return errExpired
	}
	_, err := s.owner.pins.active(s.peer.ID, s.peer.Revision)
	return err
}
func (s *session) limit(class int) int {
	if class == control || class == input {
		return 1024
	}
	return chunkLimit
}

// Losing a data lane leaves control available. A broken control lane ends the generation.
func (s *session) broken(class int, c channel) {
	if class == control {
		s.cancel()
		return
	}
	if q, ok := c.(*quic.Stream); ok {
		q.CancelRead(1)
		q.CancelWrite(1)
	} else {
		c.Close()
	}
}
func (s *session) request(ctx context.Context, class int, data []byte) ([]byte, error) {
	if class == control {
		return s.send(ctx, heartbeat, data)
	}
	if class == bulk {
		return s.send(ctx, transfer, data)
	}
	return nil, errCapability
}

func (s *session) exchange(ctx context.Context, class int, data []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.validate(); err != nil {
		s.cancel()
		return nil, err
	}
	idx := streamIndex(class, s.client)
	c := s.streams[idx]
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	c.SetDeadline(deadline)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { c.SetDeadline(time.Now()); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	err := writeFrame(c, data, s.limit(class))
	var reply []byte
	if err == nil {
		reply, err = readFrame(c, s.limit(class))
	}
	if err != nil {
		s.broken(class, c)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if err = s.validate(); err != nil {
		s.cancel()
		return nil, err
	}
	s.idleTimer.Reset(idle)
	if len(reply) == 1 && reply[0] == unsupported {
		return nil, errCapability
	}
	return reply, ctx.Err()
}

func (s *session) serve(class int, c channel) {
	defer s.broken(class, c)
	if class == chat {
		defer s.dropSubscriptions()
	}
	// Bound probe CPU and trust-store reads independently on each lane.
	window, count := time.Now(), 0
	for {
		c.SetDeadline(time.Time{})
		var first [1]byte
		if _, err := io.ReadFull(c, first[:]); err != nil {
			return
		}
		c.SetDeadline(time.Now().Add(10 * time.Second))
		b, err := readFrame(io.MultiReader(bytes.NewReader(first[:]), c), s.limit(class))
		if err != nil {
			return
		}
		if time.Since(window) >= time.Second {
			window, count = time.Now(), 0
		}
		count++
		if count > s.frameRate(class) {
			return
		}
		if s.validate() != nil {
			s.cancel()
			return
		}
		// Probe stays independent of operational permissions.
		response := []byte{unsupported}
		if class != control && s.owner.background.Load() {
			response = []byte{denied}
		} else if len(b) == 1 && b[0] == 1 {
			response = []byte{ok}
		} else if len(b) == serviceSize && b[0] == serviceTag && s.minor >= 1 {
			end := method(b[2]) == unsubscribeProjects
			if (class == chat && !end) || (class == control && end) {
				response = s.serviceFrame(b)
			}
		} else if class == control {
			response = s.statusFrame(b)
		}
		c.SetDeadline(time.Now().Add(10 * time.Second))
		if writeFrame(c, response, s.limit(class)) != nil {
			return
		}
		s.idleTimer.Reset(idle)
	}
}

func (s *session) shutdown() {
	s.cancel()
	if s.quic != nil {
		s.quic.CloseWithError(0, "")
		return
	}
	for _, c := range s.streams {
		if c != nil {
			c.SetDeadline(time.Now())
			c.Close()
		}
	}
}

func (n *network) candidate(cs tls.ConnectionState, peer Pin, id [32]byte, client bool) *session {
	ctx, cancel := context.WithCancel(n.ctx)
	expires := cs.PeerCertificates[0].NotAfter
	if n.cert.Leaf.NotAfter.Before(expires) {
		expires = n.cert.Leaf.NotAfter
	}
	if peer.Guest != 0 && time.Unix(peer.Guest, 0).Before(expires) {
		expires = time.Unix(peer.Guest, 0)
	}
	return &session{owner: n, peer: peer, generation: id, expires: expires, resumed: cs.DidResume, client: client, ctx: ctx, cancel: cancel}
}

func (n *network) publish(s *session) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := s.validate(); err != nil {
		return err
	}
	if n.background.Load() {
		for id, other := range n.sessions {
			if id != s.peer.ID && other.ctx.Err() == nil {
				return errBusy
			}
		}
	}
	if old := n.sessions[s.peer.ID]; old != nil {
		if old.ctx.Err() == nil {
			// Only arbitrate overlapping connections. A later dial cannot evict a healthy owner.
			if time.Since(old.admitted) > setup || !s.precedes(old) {
				return errBusy
			}
			old.cancel()
		}
	} else if len(n.sessions) >= maxSessions {
		return errBusy
	}
	s.admitted = time.Now()
	s.idleTimer = time.AfterFunc(idle, s.cancel)
	n.sessions[s.peer.ID] = s
	n.workers.Go(func() {
		expiry := time.AfterFunc(time.Until(s.expires), s.cancel)
		var readers sync.WaitGroup
		for class := 0; class < s.laneCount()/2; class++ {
			readers.Go(func() { s.serve(class, s.streams[streamIndex(class, !s.client)]) })
		}
		<-s.ctx.Done()
		n.policy.retire(s)
		expiry.Stop()
		s.shutdown()
		readers.Wait()
		s.idleTimer.Stop()
		n.mu.Lock()
		if n.sessions[s.peer.ID] == s {
			delete(n.sessions, s.peer.ID)
		}
		n.mu.Unlock()
	})
	return nil
}
