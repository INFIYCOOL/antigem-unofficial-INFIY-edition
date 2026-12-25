package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

type promptSink struct{ fail bool }

func (p promptSink) Write(b []byte) (int, error) {
	if p.fail {
		return 0, errors.New("closed")
	}
	return len(b), nil
}
func (promptSink) Close() error { return nil }

func liveSession(t *testing.T) *Session {
	t.Helper()
	m := &Manager{HomeDir: t.TempDir()}
	s := m.Session("11111111-2222-3333-4444-888888888888")
	s.cmd, s.stdin = &exec.Cmd{}, promptSink{}
	return s
}

const firstPrompt = `{"type":"user","uuid":"u","message":{"role":"user","content":"hello"}}`

func sendLine(t *testing.T, s *Session, line string) {
	t.Helper()
	if err := s.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
}

func TestLivePromptRequiresSuccessfulWriteAndWaitsForQueuedStart(t *testing.T) {
	s := liveSession(t)
	s.stdin = promptSink{fail: true}
	if s.Write([]byte(firstPrompt)) == nil {
		t.Fatal("failed write accepted")
	}
	if st, _, _ := s.historySnapshot(); st.Busy || st.Turn != nil || st.NextSeq != 0 {
		t.Fatal("failed prompt became visible")
	}
	s.stdin = promptSink{}
	sendLine(t, s, firstPrompt)
	before, _, _ := s.historySnapshot()
	if !before.Busy || before.Turn.State != "running" || string(before.Turn.Prompt) != firstPrompt {
		t.Fatal("missing prompt before first token")
	}
	s.appendLine([]byte(lc("u", "started")), 0)
	second := `{"type":"user","uuid":"v","message":{"content":"next"}}`
	sendLine(t, s, second)
	s.appendLine([]byte(lc("v", "queued")), 0)
	queued, _, _ := s.historySnapshot()
	if string(queued.Turn.Prompt) != firstPrompt || len(queued.Turn.Queued) != 1 {
		t.Fatal("queued prompt replaced the active one")
	}
	s.appendLine([]byte(result), 0)
	s.appendLine([]byte(lc("u", "completed")), 0)
	s.appendLine([]byte(lc("v", "started")), 0)
	started, _, _ := s.historySnapshot()
	if string(started.Turn.Prompt) != second || len(started.Turn.Queued) != 0 || started.Turn.State != "running" {
		t.Fatal("queued prompt did not take over on start")
	}
}

func TestLiveTurnSurvivesReplayOverflowAndPermissionAnswer(t *testing.T) {
	s := liveSession(t)
	sendLine(t, s, firstPrompt)
	s.appendLine([]byte(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m"}}}`), 0)
	s.appendLine([]byte(`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"text"}}}`), 0)
	delta := []byte(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"世界1234567890"}}}`)
	s.appendLine(delta, 0)
	old, _, _ := s.historySnapshot()
	for i := 0; i < maxReplayLines+100; i++ {
		s.appendLine(delta, 0)
	}
	s.appendLine([]byte(`{"type":"control_request","request_id":"ask","request":{"subtype":"can_use_tool","tool_use_id":"t","tool_name":"Read","input":{"file_path":"file"}}}`), 0)
	st, _, _ := s.historySnapshot()
	p := st.Turn.Partial
	if st.BufferStart <= old.NextSeq || old.Turn.Partial.Text != "世界1234567890" || p.Message != "m" || p.Index != 1 ||
		len(p.Text) > maxPartialBytes || !utf8.ValidString(p.Text) || !strings.HasSuffix(p.Text, "世界1234567890") {
		t.Fatal("snapshot was mutated, lost, or not bounded")
	}
	if st.Turn.State != "waiting" || len(st.Turn.Waiting) != 1 {
		t.Fatal("missing approval")
	}
	sendLine(t, s, `{"type":"control_response","response":{"request_id":"ask"}}`)
	answered, _, _ := s.historySnapshot()
	if answered.Turn.State != "running" || len(answered.Turn.Waiting) != 0 || st.NextSeq+1 != answered.NextSeq {
		t.Fatal("answer not sequenced")
	}
}

func TestHistorySnapshotThenResultBeforeAttach(t *testing.T) {
	s := liveSession(t)
	dir := filepath.Join(s.mgr.ProjectsDir(), "project")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// This process started on an empty file and has already finished an older turn.
	page := `{"type":"user","uuid":"old","message":{"content":"earlier"}}
{"type":"assistant","uuid":"a","parentUuid":"old","message":{"content":[{"type":"text","text":"done"}]}}
`
	if err := os.WriteFile(filepath.Join(dir, s.ID+".jsonl"), []byte(page), 0600); err != nil {
		t.Fatal(err)
	}
	sendLine(t, s, firstPrompt)
	rec := httptest.NewRecorder()
	s.mgr.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/claude/sessions/"+s.ID+"/history?tail_bytes=500000&live_turn=1", nil))
	var response struct {
		State   SessionState
		Entries []json.RawMessage
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Entries) != 2 || response.State.Turn == nil {
		t.Fatalf("history lost current process: %v %s", err, rec.Body.String())
	}
	s.appendLine([]byte(`{"type":"result","result":"just finished"}`), 0)
	st, _, _ := s.historySnapshot()
	if st.Turn.State != "finished" || !bytes.Contains(st.Turn.Result, []byte("just finished")) {
		t.Fatal("lost result before transcript flush")
	}
	server := httptest.NewServer(s.mgr)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/claude/session?id=" + s.ID + "&since=" + strconv.FormatInt(response.State.NextSeq, 10)
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var attach struct{ State SessionState }
	var event struct {
		Seq  int64
		Data struct{ Result string }
	}
	if err := conn.ReadJSON(&attach); err != nil || attach.State.ProcessID != response.State.ProcessID {
		t.Fatalf("wrong process: %v", err)
	}
	if err := conn.ReadJSON(&event); err != nil || event.Seq != response.State.NextSeq || event.Data.Result != "just finished" {
		t.Fatalf("missing result: %v %+v", err, event)
	}
}

func TestLiveCacheBudgetsAndToolPreview(t *testing.T) {
	s := liveSession(t)
	sendLine(t, s, firstPrompt)
	large := `{"type":"user","uuid":"output","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]},"tool_use_result":{"lines":[` +
		strings.Repeat(`"line",`, 160000) + `"end"]}}`
	s.appendLine([]byte(large), 0)
	st, _, _ := s.historySnapshot()
	if len(st.Turn.Recent) != 1 || !bytes.Contains(st.Turn.Recent[0], []byte("antigem_full_size")) {
		t.Fatal("large structured result was not previewed")
	}
	c := &s.mgr.cache
	if c.replay[s.processID].bytes > 4096 {
		t.Fatal("full output retained by replay")
	}
	c.remember(s.processID, make([]byte, maxReplayBytes+1))
	if s.State().BufferStart != st.NextSeq {
		t.Fatal("oversized single frame was retained")
	}
	for i := 0; i < maxLiveTurns+4; i++ {
		key := string(rune('a' + i))
		c.remember(key, []byte("x"))
		c.turn(key).finish()
	}
	if len(c.turns) > maxLiveTurns || len(c.replay) > maxReplayChats || c.turns[s.processID] == nil {
		t.Fatal("cache limit or active turn priority violated")
	}
}
