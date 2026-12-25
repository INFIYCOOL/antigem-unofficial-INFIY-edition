package devicelink

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type trafficKind byte

const (
	stop trafficKind = iota
	authorization
	heartbeat
	transition
	motion
	chatEvent
	terminalEvent
	transfer
	synchronize
)

// Each lane has one in-flight exchange. Slots are independent so filling a
// lower class can never consume an approval, stop or liveness reservation.
var trafficLimits = [...]struct{ lane, waiting int }{
	stop: {control, 2}, authorization: {control, 2}, heartbeat: {control, 1},
	transition: {input, 8}, motion: {input, 1},
	chatEvent: {chat, 4}, terminalEvent: {terminal, 4},
	transfer: {bulk, 2}, synchronize: {bulk, 1},
}

func (s *session) frameRate(lane int) int {
	if lane == control || s.minor == 0 {
		return 32
	}
	return 512
}

var errSuperseded = errors.New("motion_superseded")

type scheduler struct {
	queues    [classes]laneQueue
	slowUntil atomic.Int64
}

type ticket struct {
	kind  trafficKind
	ready chan error
}

type laneQueue struct {
	mu          sync.Mutex
	active      bool
	waiting     []*ticket
	priorityRun int
	next        time.Time // virtual send time, touched only by the active sender
}

// A waiter owns its bytes and runs the exchange itself. No worker per
// enqueue, unbounded backlog, or asynchronous lifetime for caller buffers.
func (q *laneQueue) enter(ctx, session context.Context, kind trafficKind, queue bool) error {
	q.mu.Lock()
	if !q.active {
		q.active = true
		q.mu.Unlock()
		return nil
	}
	if !queue {
		q.mu.Unlock()
		return errBusy
	}
	w := &ticket{kind, make(chan error, 1)}
	n := len(q.waiting)
	if kind == motion && n > 0 && q.waiting[n-1].kind == motion {
		// Absolute positions only. Never coalesce across a key/button transition.
		q.waiting[n-1].ready <- errSuperseded
		q.waiting[n-1] = w
	} else {
		count := 0
		for _, old := range q.waiting {
			if old.kind == kind {
				count++
			}
		}
		if count >= trafficLimits[kind].waiting {
			q.mu.Unlock()
			return errBusy
		}
		q.waiting = append(q.waiting, w)
	}
	q.mu.Unlock()
	select {
	case err := <-w.ready:
		return err
	case <-ctx.Done():
	case <-session.Done():
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.waiting, w); i >= 0 {
		q.waiting = slices.Delete(q.waiting, i, i+1)
	} else if <-w.ready == nil {
		// Cancellation raced the handoff. Pass the lane to the next waiter.
		q.advance()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return session.Err()
}

func (q *laneQueue) leave() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.advance()
}

func (q *laneQueue) advance() {
	if len(q.waiting) == 0 {
		q.priorityRun = 0
		q.active = false
		return
	}
	// Prefer stop over approvals and heartbeat, transfer over sync. Every
	// fourth handoff serves the oldest ticket. Input always remains FIFO.
	next := 0
	if q.priorityRun < 3 && trafficLimits[q.waiting[0].kind].lane != input {
		for i, w := range q.waiting {
			if w.kind < q.waiting[next].kind {
				next = i
			}
		}
	}
	if next == 0 {
		q.priorityRun = 0
	} else {
		q.priorityRun++
	}
	w := q.waiting[next]
	q.waiting = slices.Delete(q.waiting, next, next+1)
	w.ready <- nil
}

// Allow a burst of half the receiver ceiling and refill that much per second.
// Delay producers before the frame boundary instead of losing the lane
// when a fast local sender sustains the receiver's abuse limit.
func (q *laneQueue) pace(ctx, session context.Context, ceiling int, slow bool) error {
	now := time.Now()
	step := 2 * time.Second / time.Duration(ceiling)
	if q.next.Before(now) {
		q.next = now
	}
	delay := q.next.Add(step).Sub(now.Add(time.Second))
	if slow {
		delay = max(delay, 10*time.Millisecond)
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		case <-session.Done():
			return session.Err()
		}
	}
	q.next = q.next.Add(step)
	return nil
}

func (s *session) send(ctx context.Context, kind trafficKind, data []byte) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if ctx.Value(inboundWork{}) != nil {
		return nil, errDenied
	}
	if int(kind) >= len(trafficLimits) {
		return nil, errCapability
	}
	lane := trafficLimits[kind].lane
	if lane >= s.laneCount()/2 {
		return nil, errCapability
	}
	if len(data) == 0 || len(data) > s.limit(lane) {
		return nil, errFrame
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := time.Now()
	q := &s.traffic.queues[lane]
	if err := q.enter(ctx, s.ctx, kind, s.minor != 0); err != nil {
		return nil, err
	}
	defer q.leave()
	if err := q.pace(ctx, s.ctx, s.frameRate(lane), lane == bulk && s.traffic.slowUntil.Load() > start.UnixNano()); err != nil {
		return nil, err
	}
	if lane != control && s.owner.background.Load() {
		return nil, errBusy
	}
	reply, err := s.exchange(ctx, lane, data)
	if (lane == input || lane == control) && time.Since(start) > 15*time.Millisecond {
		s.traffic.slowUntil.Store(time.Now().Add(time.Second).UnixNano())
	}
	return reply, err
}
