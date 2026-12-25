package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gemini-server/pkg/preview"
)

// The transcript is authoritative for saved messages. Keep only the latest
// prompt, recent complete rows and the block still being streamed. Neither
// this record nor its cursor depends on the replay window.
const (
	maxLiveTurns    = 32
	maxReplayChats  = 8
	maxReplayBytes  = 1 << 20
	maxReplayLines  = 2048
	maxPromptBytes  = 32 << 10
	maxRecentBytes  = 96 << 10
	maxPartialBytes = 32 << 10
	maxWaitingBytes = 128 << 10
	maxQueuedBytes  = 64 << 10
)

// Lock order is Session.mu then cache.mu. Keys are unique across spawns.
// Eviction never needs another session lock or changes its next sequence.
type liveCache struct {
	mu     sync.Mutex
	queued atomic.Int64
	turns  map[string]*liveTurn
	replay map[string]*replayWindow
}

type replayWindow struct {
	frames [][]byte
	bytes  int
	used   time.Time
}

func (c *liveCache) remember(key string, frame []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(frame) > maxReplayBytes {
		delete(c.replay, key) // never bridge a hole in the contiguous suffix
		return
	}
	w := c.replay[key]
	if w == nil {
		if c.replay == nil {
			c.replay = make(map[string]*replayWindow)
		}
		if len(c.replay) >= maxReplayChats {
			var oldest string
			for k, other := range c.replay {
				if oldest == "" || other.used.Before(c.replay[oldest].used) {
					oldest = k
				}
			}
			delete(c.replay, oldest)
		}
		w = &replayWindow{}
		c.replay[key] = w
	}
	w.used = time.Now()
	for len(w.frames) >= maxReplayLines || w.bytes+len(frame) > maxReplayBytes {
		w.bytes -= len(w.frames[0])
		w.frames[0] = nil
		w.frames = w.frames[1:]
	}
	w.frames = append(w.frames, frame)
	w.bytes += len(frame)
}

type liveTurn struct {
	Prompt   json.RawMessage   `json:"prompt,omitempty"`
	Recent   []json.RawMessage `json:"recent,omitempty"`
	Partial  *partialBlock     `json:"partial,omitempty"`
	Waiting  []json.RawMessage `json:"waiting,omitempty"`
	Result   json.RawMessage   `json:"result,omitempty"`
	State    string            `json:"state"`
	Queued   []queuedPrompt    `json:"queued,omitempty"`
	Message  string            `json:"message_id,omitempty"`
	Previous *liveTurn         `json:"previous,omitempty"`
	used     time.Time
	recent   int
}

type queuedPrompt struct {
	UUID string `json:"uuid"`
	line json.RawMessage
}

type partialBlock struct {
	Message string `json:"message_id"`
	Index   int    `json:"index"`
	Type    string `json:"type"`
	Text    string `json:"text"`
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Stopped bool   `json:"stopped,omitempty"`
	buf     []byte
}

func (c *liveCache) turn(key string) *liveTurn {
	t := c.turns[key]
	if t == nil {
		if c.turns == nil {
			c.turns = make(map[string]*liveTurn)
		}
		if len(c.turns) >= maxLiveTurns {
			var victim *liveTurn
			var oldest string
			for k, other := range c.turns {
				if victim == nil || (other.idle() && !victim.idle()) ||
					(other.idle() == victim.idle() && other.used.Before(victim.used)) {
					victim, oldest = other, k
				}
			}
			delete(c.turns, oldest)
		}
		t = &liveTurn{State: "running"}
		c.turns[key] = t
	}
	t.used = time.Now()
	return t
}

func (t *liveTurn) idle() bool { return t.State == "finished" && len(t.Queued) == 0 }

func (t *liveTurn) finish() {
	t.State = "finished"
	t.Waiting = nil
}

func (t *liveTurn) start(line []byte) {
	// A queued command can start before the preceding result reaches
	// disk. Carry one immutable predecessor across that boundary.
	var prev *liveTurn
	if len(t.Prompt) != 0 {
		old := t.snapshot()
		old.finish()
		old.Previous, old.Queued = nil, nil
		prev = old
	}
	*t = liveTurn{Prompt: bytes.Clone(line), State: "running", Queued: t.Queued,
		Previous: prev, used: time.Now()}
}

func (t *liveTurn) dequeue(id string) []byte {
	for i, q := range t.Queued {
		if q.UUID == id {
			t.Queued = slices.Delete(t.Queued, i, i+1)
			return q.line
		}
	}
	return nil
}

// A successful write is visible even before the CLI echoes it. Sequence the
// echo too, so writes between GET and WS attach cannot disappear. Mid-turn
// writes stay queued until the CLI starts or replays that command.
func (s *Session) promptLocked(id string, line []byte) {
	if id == "" || len(id) > 256 {
		return
	}
	line = s.mgr.historyWithMediaRefs(s.ID, line)
	if len(line) > maxPromptBytes {
		var p struct{ Message json.RawMessage }
		_ = json.Unmarshal(line, &p)
		line, _ = json.Marshal(map[string]any{"type": "user", "uuid": id,
			"message": map[string]string{"role": "user", "content": preview.Text(userText(p.Message))}})
	}
	c := &s.mgr.cache
	c.mu.Lock()
	t := c.turn(s.processID)
	queued := s.pendingTurns > 0 && !t.idle()
	if queued {
		size := len(line)
		for _, q := range t.Queued {
			size += len(q.line)
		}
		if len(t.Queued) < 128 {
			// Keep the id even if the echo must come from --replay-user-messages.
			q := queuedPrompt{UUID: id}
			if size <= maxQueuedBytes {
				q.line = bytes.Clone(line)
			}
			t.Queued = append(t.Queued, q)
		}
	} else {
		t.start(line)
	}
	c.mu.Unlock()
	if !queued {
		s.publishPromptLocked(line)
	}
}

// Clients apply this as a user row by UUID. It is not a delivery
// acknowledgement from the CLI (important for immediate queue delivery).
func (s *Session) publishPromptLocked(line []byte) {
	var prompt struct {
		UUID    string          `json:"uuid"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &prompt) != nil {
		return
	}
	event, _ := json.Marshal(map[string]any{"type": "antigem_prompt", "uuid": prompt.UUID, "message": prompt.Message})
	s.publishLocked(event, event)
}

type liveHeader struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid"`
	Parent      string `json:"parent_tool_use_id"`
	Sidechain   bool   `json:"isSidechain"`
	State       string `json:"state"`
	CommandUUID string `json:"command_uuid"`
	RequestID   string `json:"request_id"`
}

// Called under the session lock, after updating the CLI command counters.
// Returns a newly started queued prompt to publish before its lifecycle event.
func (s *Session) updateLiveLocked(h liveHeader, line []byte) []byte {
	if h.Parent != "" || h.Sidechain {
		return nil
	}
	c := &s.mgr.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.turns[s.processID]
	if t == nil {
		if s.pendingTurns == 0 && h.Type != "control_request" {
			return nil
		}
		t = c.turn(s.processID)
	}
	t.used = time.Now()
	switch h.Type {
	case "command_lifecycle":
		switch h.State {
		case "started":
			if p := t.dequeue(h.CommandUUID); p != nil {
				t.start(p)
				return p
			}
		case "cancelled", "completed":
			t.dequeue(h.CommandUUID)
			if s.pendingTurns == 0 {
				t.finish()
			}
		}
	case "user":
		if p := t.dequeue(h.UUID); p != nil {
			t.start(p)
		} else if bytes.Contains(line, []byte(`"tool_result"`)) {
			t.addRow(line)
		}
	case "assistant":
		if len(line) <= maxRecentBytes {
			t.addRow(line)
			t.Partial = nil
		} else if t.Partial == nil {
			// Some providers send only the final block, without deltas.
			// Retain its text until the canonical row is readable.
			var a struct {
				Message struct {
					ID      string
					Content []struct{ Type, Text string }
				}
			}
			if json.Unmarshal(line, &a) == nil && len(a.Message.ID) <= 256 {
				for i, b := range a.Message.Content {
					if b.Type == "text" {
						t.Partial = &partialBlock{Message: a.Message.ID, Index: i, Type: "text", Stopped: true}
						t.Partial.appendText(b.Text)
					}
				}
			}
		}
	case "stream_event":
		t.stream(line)
	case "control_request":
		var r struct{ Request struct{ Subtype string } }
		if json.Unmarshal(line, &r) == nil && r.Request.Subtype == "can_use_tool" {
			size := len(line)
			for _, req := range t.Waiting {
				size += len(req)
			}
			// Never offer an approval with truncated or substituted input.
			if size <= maxWaitingBytes && len(t.Waiting) < 32 {
				t.Waiting = append(t.Waiting, bytes.Clone(line))
				t.State = "waiting"
			}
		}
	case "control_cancel_request":
		for i, req := range t.Waiting {
			var old liveHeader
			if json.Unmarshal(req, &old) == nil && old.RequestID == h.RequestID {
				t.Waiting = slices.Delete(t.Waiting, i, i+1)
				break
			}
		}
		if len(t.Waiting) == 0 && t.State == "waiting" {
			t.State = "running"
		}
	case "result":
		t.finish()
		if len(line) <= maxPromptBytes {
			t.Result = bytes.Clone(line)
		} else {
			var r struct {
				Result string
				Error  bool `json:"is_error"`
			}
			_ = json.Unmarshal(line, &r)
			t.Result, _ = json.Marshal(map[string]any{"type": "result", "is_error": r.Error, "result": preview.Text(r.Result)})
		}
	}
	return nil
}

func (t *liveTurn) addRow(line []byte) {
	if len(line) > maxRecentBytes {
		return
	}
	for len(t.Recent) >= 96 || t.recent+len(line) > maxRecentBytes {
		t.recent -= len(t.Recent[0])
		t.Recent[0] = nil
		t.Recent = t.Recent[1:]
	}
	t.Recent = append(t.Recent, bytes.Clone(line))
	t.recent += len(line)
}

func (t *liveTurn) stream(line []byte) {
	var data struct {
		Event struct {
			Type    string
			Index   int
			Message struct{ ID string }
			Block   struct{ Type, Text, ID, Name string } `json:"content_block"`
			Delta   struct{ Type, Text, Thinking string }
		}
	}
	if json.Unmarshal(line, &data) != nil {
		return
	}
	e := data.Event
	switch e.Type {
	case "message_start":
		if len(e.Message.ID) <= 256 {
			t.Message = e.Message.ID
		}
		t.Partial = nil
		if t.State == "finished" {
			t.State, t.Result = "running", nil
		}
	case "content_block_start":
		if len(e.Block.ID)+len(e.Block.Name)+len(e.Block.Type) > 1024 {
			return
		}
		t.Partial = &partialBlock{Message: t.Message, Index: e.Index, Type: e.Block.Type, ID: e.Block.ID, Name: e.Block.Name}
		t.Partial.appendText(e.Block.Text)
	case "content_block_delta":
		if p := t.Partial; p != nil && p.Index == e.Index {
			switch e.Delta.Type {
			case "text_delta":
				p.appendText(e.Delta.Text)
			case "thinking_delta":
				p.appendText(e.Delta.Thinking)
			}
		}
	case "content_block_stop":
		if p := t.Partial; p != nil && p.Index == e.Index {
			p.Stopped = true
		}
	}
}

func (p *partialBlock) appendText(delta string) {
	// Compact in chunks rather than copying the whole accumulated reply for
	// every token. Never hold on to a large input string's backing storage.
	if len(p.buf)+len(delta) <= maxPartialBytes {
		p.buf = append(p.buf, delta...)
		return
	}
	keep := maxPartialBytes * 3 / 4
	if len(delta) >= keep {
		delta = delta[len(delta)-keep:]
		for len(delta) > 0 && !utf8.RuneStart(delta[0]) {
			delta = delta[1:]
		}
		p.buf = append(p.buf[:0], "… "...)
	} else {
		start := len(p.buf) + len(delta) - keep
		for start < len(p.buf) && !utf8.RuneStart(p.buf[start]) {
			start++
		}
		p.buf = append([]byte("… "), p.buf[start:]...)
	}
	p.buf = append(p.buf, delta...)
}

// Raw rows are immutable. Copy the slices and current block before releasing
// the locks: subsequent deltas and evictions cannot mutate the HTTP response.
func (t *liveTurn) snapshot() *liveTurn {
	snap := *t
	snap.Recent = slices.Clone(t.Recent)
	snap.Waiting = slices.Clone(t.Waiting)
	snap.Queued = slices.Clone(t.Queued)
	if t.Partial != nil {
		block := *t.Partial
		block.Text = string(block.buf)
		block.buf = nil
		snap.Partial = &block
	}
	return &snap
}

func (s *Session) historySnapshot() (SessionState, int64, *string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	size := int64(-1)
	if path := s.mgr.FindTranscript(s.ID); path != "" {
		if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
			size = fi.Size()
		}
	}
	var cut *string
	at, rewound := s.mgr.rewindPoint(s.ID)
	if rewound {
		cut = &at
	} else if size <= s.historyOffset {
		cut = s.historyCut
	}
	c := &s.mgr.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	st := s.stateWithCacheLocked()
	if t := c.turns[s.processID]; t != nil && !rewound {
		st.Turn = t.snapshot()
	}
	return st, size, cut
}
