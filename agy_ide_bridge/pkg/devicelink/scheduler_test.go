package devicelink

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func depth(q *laneQueue) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.waiting)
}

func TestQueueReservations(t *testing.T) {
	ctx := t.Context()
	var q laneQueue
	if err := q.enter(ctx, ctx, transfer, true); err != nil {
		t.Fatal(err)
	}
	queue := func(ctx context.Context, kind trafficKind, count int) <-chan error {
		out := make(chan error, 1)
		go func() { out <- q.enter(ctx, t.Context(), kind, true) }()
		waitFor(t, func() bool { return depth(&q) == count })
		return out
	}
	handOff := func(out <-chan error) {
		t.Helper()
		q.leave()
		select {
		case err := <-out:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("starved")
		}
	}
	sync := queue(ctx, synchronize, 1)
	first := queue(ctx, transfer, 2)
	second := queue(ctx, transfer, 3)
	if err := q.enter(ctx, ctx, transfer, true); err != errBusy {
		t.Fatal("unbounded producer")
	}
	handOff(first)
	third := queue(ctx, transfer, 3)
	handOff(second)
	fourth := queue(ctx, transfer, 3)
	handOff(third)
	handOff(sync)
	handOff(fourth)
	q.leave()
	if err := q.enter(ctx, ctx, motion, true); err != nil {
		t.Fatal(err)
	}
	obsolete := queue(ctx, motion, 1)
	latest := queue(ctx, motion, 1)
	if <-obsolete != errSuperseded {
		t.Fatal("stale position")
	}
	click := queue(ctx, transition, 2)
	if err := q.enter(ctx, ctx, motion, true); err != errBusy {
		t.Fatal("crossed transition")
	}
	handOff(latest)
	handOff(click)
	q.leave()
	if err := q.enter(ctx, ctx, heartbeat, true); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithCancel(ctx)
	pending := queue(wait, authorization, 1)
	live := queue(ctx, heartbeat, 2)
	urgent := queue(ctx, stop, 3)
	cancel()
	if !errors.Is(<-pending, context.Canceled) || depth(&q) != 2 {
		t.Fatal("queued cancellation")
	}
	handOff(urgent)
	handOff(live)
	q.leave()
}

func TestTrafficCompatibility(t *testing.T) {
	id := [32]byte{1}
	for _, path := range []byte{pathTCP, pathQUIC} {
		for i := byte(0); i < maxLanes; i++ {
			if err := trafficHello(path, i, id, 1).check(path); err != nil {
				t.Fatal(err)
			}
			if err := trafficHello(path, i, id, 0).check(path); (err == nil) != (i < lanes) {
				t.Fatal("legacy", i)
			}
		}
	}
	var legacy session
	if _, err := legacy.send(t.Context(), chatEvent, []byte{1}); err != errCapability {
		t.Fatal("sent on old peer")
	}
}

// Exercise the production framing and scheduler with inert, unregistered
// payloads. A refusal acknowledges frame receipt, never a service effect.
func TestMixedTraffic(t *testing.T) {
	for _, tcp := range []bool{false, true} {
		path := "quic"
		if tcp {
			path = "tls-tcp"
		}
		t.Run(path, func(t *testing.T) {
			all := linkedGroup(t, 2, tcp)
			const samples = 512
			type result struct {
				peer    int
				kind    trafficKind
				times   []time.Duration
				elapsed time.Duration
				err     error
			}
			start := make(chan struct{})
			done := make(chan result, 8)
			for peer, s := range all {
				if s.path() != path || s.minor != 1 {
					t.Fatal("negotiation")
				}
				for kind, size := range map[trafficKind]int{transfer: chunkLimit, motion: 24, chatEvent: 512, terminalEvent: 128} {
					go func() {
						r := result{peer: peer, kind: kind}
						b := make([]byte, size)
						<-start
						began := time.Now()
						for range samples {
							now := time.Now()
							if _, err := s.send(t.Context(), kind, b); err != errCapability {
								r.err = err
								break
							}
							r.times = append(r.times, time.Since(now))
						}
						r.elapsed = time.Since(began)
						done <- r
					}()
				}
			}
			close(start)
			for _, s := range all {
				probe(t, s, control)
			}
			for range 8 {
				r := <-done
				if r.err != nil || len(r.times) != samples {
					t.Fatalf("peer %d kind %d: %d frames, %v", r.peer, r.kind, len(r.times), r.err)
				}
				slices.Sort(r.times)
				if r.kind == motion || r.kind == chatEvent {
					t.Logf("peer %d kind %d RTT p50/p95/p99 %v/%v/%v", r.peer, r.kind, r.times[255], r.times[486], r.times[506])
				}
				if r.kind == transfer {
					t.Logf("peer %d transfer %.2f MiB/s", r.peer, 16/r.elapsed.Seconds())
				}
			}
			for i, s := range all {
				// The other end is waiting for the rest of a 32 KiB frame.
				// A short write cannot produce a reply on that lane.
				if _, err := s.streams[bulk].Write([]byte{0, 0, 128, 0}); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				finished := make(chan error, 4)
				go func() { _, err := s.send(ctx, transfer, []byte{1}); finished <- err }()
				q := &s.traffic.queues[bulk]
				waitFor(t, func() bool { q.mu.Lock(); defer q.mu.Unlock(); return q.active })
				for _, kind := range []trafficKind{transfer, transfer, synchronize} {
					go func() { _, err := s.send(ctx, kind, []byte{1}); finished <- err }()
				}
				waitFor(t, func() bool { return depth(q) == 3 })
				if _, err := s.send(ctx, transfer, []byte{1}); err != errBusy {
					t.Fatal("bulk limit")
				}
				now := time.Now()
				controlCtx, stopControl := context.WithTimeout(t.Context(), time.Second)
				if _, err := s.send(controlCtx, stop, []byte{1}); err != nil {
					t.Fatal("blocked control", err)
				}
				stopControl()
				controlRTT := time.Since(now)
				for _, kind := range []trafficKind{transition, chatEvent, terminalEvent} {
					if _, err := s.send(t.Context(), kind, []byte{1}); err != nil {
						t.Fatal(err)
					}
				}
				now = time.Now()
				cancel()
				for range 4 {
					select {
					case err := <-finished:
						if !errors.Is(err, context.Canceled) {
							t.Fatal(err)
						}
					case <-time.After(time.Second):
						t.Fatal("local cancellation stalled")
					}
				}
				t.Logf("peer %d saturated bulk depth 3 control RTT %v local cancel %v", i, controlRTT, time.Since(now))
				probe(t, s, control)
				s.cancel()
			}
		})
	}
}
