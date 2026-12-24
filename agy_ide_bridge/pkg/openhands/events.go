package openhands

import (
	"encoding/json"
	"strings"
)

// Event is one thing the app receives: a line OpenHands printed, or a change of state.
type Event struct {
	Seq   int64  `json:"seq"`
	Type  string `json:"type"` // "line" for a JSON object the CLI printed, "text" for anything else, "bridge_state"
	Event string `json:"event,omitempty"`
	// Action is the action kind of an `action` event (write, run, browse…), which the app shows as a tool call.
	Action string          `json:"action,omitempty"`
	Text   string          `json:"text,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Stream string          `json:"stream,omitempty"`
	RunID  string          `json:"run_id,omitempty"`
	State  string          `json:"state,omitempty"`
	Prompt string          `json:"prompt,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// ParseLine turns one printed line into an Event: a JSON object (headless --json prints one per line) keeps its
// fields in Data, and its own "type" and "action" are lifted out so the app does not have to guess. Anything else is
// a text event — a warning from Python, a traceback, a library's log line.
func ParseLine(line string) Event {
	line = strings.TrimRight(line, "\r\n")
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		var obj map[string]interface{}
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			ev := Event{Type: "line", Data: json.RawMessage(trimmed)}
			ev.Event, _ = obj["type"].(string)
			ev.Action, _ = obj["action"].(string)
			return ev
		}
	}
	return Event{Type: "text", Text: trimmed}
}

// Events registers a subscriber; the returned channel receives every new event, and cancel must be called once done.
func (m *Manager) Events() (<-chan Event, func()) {
	ch := make(chan Event, 512)
	m.mu.Lock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = ch
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		if c, ok := m.subs[id]; ok {
			delete(m.subs, id)
			close(c)
		}
		m.mu.Unlock()
	}
}

// publish numbers an event and hands it to every subscriber. A subscriber that cannot keep up loses events (it is
// shown live, and the log on disk keeps every one of them).
func (m *Manager) publish(ev Event) {
	m.mu.Lock()
	seq := m.seq + 1
	m.seq = seq
	ev.Seq = seq
	targets := make([]chan Event, 0, len(m.subs))
	for _, c := range m.subs {
		targets = append(targets, c)
	}
	m.mu.Unlock()
	for _, c := range targets {
		select {
		case c <- ev:
		default:
		}
	}
}
