package dsh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Chats on disk. dsh keeps each chat in <DSH_HOME>/sessions/<slug of the cwd it was created in>/<session id>/ with its
// log session.v<N>.jsonl.zstd (zstd frames of JSON lines: a {"type":"session",…} header, then events with dsh's own
// seq and time), and a projection of it (title, model, token use, todos…) in
// <DSH_HOME>/storages/session_projcache/sessions/<session id>.json. The bridge reads both directly (in Go, no Node
// start), so the chat list and history work while dsh is stopped.

// sessionIDRe: root chats are "session-<uuid>", subagent chats bare uuids; nothing with a path separator.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// dshHome is dsh's own data folder.
func (m *Manager) dshHome() string {
	if h := os.Getenv("DSH_HOME"); h != "" {
		return h
	}
	return filepath.Join(m.HomeDir, ".dsh")
}

func (m *Manager) projCacheFile(id string) string {
	return filepath.Join(m.dshHome(), "storages", "session_projcache", "sessions", id+".json")
}

// sessionDir is the folder of a chat saved on disk ("" when dsh has no such chat).
func (m *Manager) sessionDir(id string) string {
	if !sessionIDRe.MatchString(id) {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(m.dshHome(), "sessions", "*", id))
	for _, d := range matches {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d
		}
	}
	return ""
}

var logNameRe = regexp.MustCompile(`^session\.v(\d+)\.jsonl\.zstd$`)

// logFile is a chat folder's log, the newest format version when there are several ("" when there is none).
func logFile(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best, bestV := "", -1
	for _, e := range entries {
		if mm := logNameRe.FindStringSubmatch(e.Name()); mm != nil {
			if v, _ := strconv.Atoi(mm[1]); v > bestV {
				best, bestV = filepath.Join(dir, e.Name()), v
			}
		}
	}
	return best
}

// readLog calls fn with each line of a session log until fn returns false. A log dsh is writing can end in an
// unfinished zstd frame: the read then stops at the last complete line, without an error.
func readLog(path string, fn func(line []byte) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec, err := zstd.NewReader(bufio.NewReaderSize(f, 64<<10), zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxMemory(512<<20))
	if err != nil {
		return err
	}
	defer dec.Close()
	rd := bufio.NewReaderSize(dec, 256<<10)
	for {
		line, err := rd.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			long := append([]byte(nil), line...)
			for err == bufio.ErrBufferFull {
				line, err = rd.ReadSlice('\n')
				long = append(long, line...)
			}
			line = long
		}
		if err == nil {
			if line = bytes.TrimSpace(line); len(line) > 0 && !fn(line) {
				return nil
			}
			continue
		}
		// the last line without its newline counts only when it is complete JSON
		if line = bytes.TrimSpace(line); len(line) > 0 && json.Valid(line) {
			fn(line)
		}
		return nil
	}
}

// sessionHeader is a log's first line.
type sessionHeader struct {
	ID              string `json:"id"`
	CreatedAt       int64  `json:"createdAt"`
	Cwd             string `json:"cwd"`
	DelegationDepth int    `json:"delegationDepth"`
	Origin          string `json:"origin,omitempty"`
	ParentSession   string `json:"parentSession,omitempty"`
}

func readHeader(path string) (sessionHeader, error) {
	var h sessionHeader
	found := false
	err := readLog(path, func(line []byte) bool {
		found = json.Unmarshal(line, &h) == nil
		return false
	})
	if err == nil && !found {
		err = errors.New("empty session log")
	}
	return h, err
}

// --- chat list -----------------------------------------------------------------------------------

// SessionInfo is one chat in the list.
type SessionInfo struct {
	ID              string          `json:"id"`
	Title           string          `json:"title"`
	CustomTitle     bool            `json:"custom_title,omitempty"`
	Cwd             string          `json:"cwd"`
	CreatedAt       int64           `json:"created_at"`
	UpdatedAt       int64           `json:"updated_at"`
	Provider        string          `json:"provider,omitempty"`
	Model           string          `json:"model,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	Turns           int             `json:"turns"`
	Tokens          *tokenTotals    `json:"tokens,omitempty"`
	Context         *contextUse     `json:"context,omitempty"`
	Todos           json.RawMessage `json:"todos,omitempty"`
	PlanActive      bool            `json:"plan_active,omitempty"`
	Goal            json.RawMessage `json:"goal,omitempty"`
	ParentSession   string          `json:"parent_session,omitempty"`
	Origin          string          `json:"origin,omitempty"`
	Archived        bool            `json:"archived"`
	Running         bool            `json:"running"`
	Loaded          bool            `json:"loaded"`
}

type tokenTotals struct {
	UncachedInput int64 `json:"uncached_input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheWrite    int64 `json:"cache_write"`
}

type contextUse struct {
	Tokens int64 `json:"tokens"`
	Window int64 `json:"window"`
}

// projection is the part of dsh's projection cache the list shows.
type projection struct {
	Record struct {
		Rows struct {
			Title struct {
				Val string `json:"val"`
			} `json:"title"`
			ModelSelection struct {
				Val struct {
					LastUsed *modelSelection `json:"lastUsed"`
					Pending  *modelSelection `json:"pending"`
				} `json:"val"`
			} `json:"modelSelection"`
			TokenUsage struct {
				Val *struct {
					Totals struct {
						UncachedInputTokens int64 `json:"uncachedInputTokens"`
						OutputTokens        int64 `json:"outputTokens"`
						CacheReadTokens     int64 `json:"cacheReadTokens"`
						CacheWriteTokens    int64 `json:"cacheWriteTokens"`
					} `json:"totals"`
				} `json:"val"`
			} `json:"tokenUsage"`
			ContextPressure struct {
				Val *struct {
					PressureTokens int64 `json:"pressureTokens"`
					ContextWindow  int64 `json:"contextWindow"`
				} `json:"val"`
			} `json:"contextPressure"`
			Todos struct {
				Val json.RawMessage `json:"val"`
			} `json:"todos"`
			Plan struct {
				Val struct {
					Active bool `json:"active"`
				} `json:"val"`
			} `json:"plan"`
			Goal struct {
				Val struct {
					Current json.RawMessage `json:"current"`
				} `json:"val"`
			} `json:"goal"`
			WorkingDirectory struct {
				Val string `json:"val"`
			} `json:"workingDirectory"`
			TurnBoundary struct {
				Val struct {
					LastTurn int `json:"lastTurn"`
				} `json:"val"`
			} `json:"turnBoundary"`
		} `json:"rows"`
	} `json:"record"`
}

func (m *Manager) readProjection(id string) *projection {
	b, err := os.ReadFile(m.projCacheFile(id))
	if err != nil {
		return nil
	}
	var pc projection
	if json.Unmarshal(b, &pc) != nil {
		return nil
	}
	return &pc
}

// modelSelection is a chat's model as dsh records it.
type modelSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

func (pc *projection) model() *modelSelection {
	v := pc.Record.Rows.ModelSelection.Val
	for _, sel := range []*modelSelection{v.Pending, v.LastUsed} {
		if sel != nil && sel.Provider != "" && sel.Model != "" {
			return sel
		}
	}
	return nil
}

// savedModel is the model a saved chat last chose (nil when unknown). session/resume puts a chat back on dsh's
// default model, so the bridge selects this one again after resuming.
func (m *Manager) savedModel(id string) *modelSelection {
	if !sessionIDRe.MatchString(id) {
		return nil
	}
	if pc := m.readProjection(id); pc != nil {
		return pc.model()
	}
	return nil
}

// listCache keeps each chat's list entry until its log or projection changes (the list is read often).
type listCache struct {
	mu      sync.Mutex
	entries map[string]listCacheEntry
}

type listCacheEntry struct {
	logMod, pcMod time.Time
	logSize       int64
	info          SessionInfo
}

// ListSessions lists every chat on disk, newest first; it does not need dsh running.
func (m *Manager) ListSessions() ([]SessionInfo, error) {
	dirs, err := filepath.Glob(filepath.Join(m.dshHome(), "sessions", "*", "*"))
	if err != nil {
		return nil, err
	}
	meta := m.meta.load()
	dshArchived := m.dshArchived()
	statuses := m.sessionStatuses()
	p := m.liveProc()

	m.lists.mu.Lock()
	defer m.lists.mu.Unlock()
	if m.lists.entries == nil {
		m.lists.entries = map[string]listCacheEntry{}
	}
	seen := map[string]bool{}
	out := make([]SessionInfo, 0, len(dirs))
	for _, dir := range dirs {
		id := filepath.Base(dir)
		if !sessionIDRe.MatchString(id) || seen[id] {
			continue
		}
		log := logFile(dir)
		if log == "" {
			continue
		}
		lfi, err := os.Stat(log)
		if err != nil {
			continue
		}
		var pcMod time.Time
		if fi, err := os.Stat(m.projCacheFile(id)); err == nil {
			pcMod = fi.ModTime()
		}
		e, ok := m.lists.entries[id]
		if !ok || !e.logMod.Equal(lfi.ModTime()) || e.logSize != lfi.Size() || !e.pcMod.Equal(pcMod) {
			info, err := m.sessionInfo(id, log, lfi)
			if err != nil {
				continue
			}
			e = listCacheEntry{logMod: lfi.ModTime(), logSize: lfi.Size(), pcMod: pcMod, info: info}
			m.lists.entries[id] = e
		}
		seen[id] = true
		info := e.info
		if t := meta.Titles[id]; t != "" {
			info.Title, info.CustomTitle = t, true
		}
		if a, set := meta.Archived[id]; set {
			info.Archived = a
		} else {
			info.Archived = dshArchived[id]
		}
		info.Running = statuses[id] == "running"
		info.Loaded = p != nil && p.isLoaded(id)
		out = append(out, info)
	}
	for id := range m.lists.entries {
		if !seen[id] {
			delete(m.lists.entries, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out, nil
}

// sessionInfo reads one chat's list entry (its log's first line and its projection).
func (m *Manager) sessionInfo(id, log string, lfi os.FileInfo) (SessionInfo, error) {
	h, err := readHeader(log)
	if err != nil {
		return SessionInfo{}, err
	}
	info := SessionInfo{ID: id, Cwd: h.Cwd, CreatedAt: h.CreatedAt, UpdatedAt: lfi.ModTime().UnixMilli(),
		ParentSession: h.ParentSession, Origin: h.Origin}
	if pc := m.readProjection(id); pc != nil {
		rows := pc.Record.Rows
		info.Title = rows.Title.Val
		if wd := rows.WorkingDirectory.Val; wd != "" {
			info.Cwd = wd
		}
		if sel := pc.model(); sel != nil {
			info.Provider, info.Model, info.ReasoningEffort = sel.Provider, sel.Model, sel.ReasoningEffort
		}
		info.Turns = rows.TurnBoundary.Val.LastTurn
		if t := rows.TokenUsage.Val; t != nil {
			info.Tokens = &tokenTotals{t.Totals.UncachedInputTokens, t.Totals.OutputTokens, t.Totals.CacheReadTokens, t.Totals.CacheWriteTokens}
		}
		if c := rows.ContextPressure.Val; c != nil && c.ContextWindow > 0 {
			info.Context = &contextUse{Tokens: c.PressureTokens, Window: c.ContextWindow}
		}
		if v := rows.Todos.Val; len(v) > 0 && string(v) != "null" {
			info.Todos = v
		}
		info.PlanActive = rows.Plan.Val.Active
		if g := rows.Goal.Val.Current; len(g) > 0 && string(g) != "null" {
			info.Goal = g
		}
	}
	return info, nil
}

// dshArchived is dsh's own archive set (chats archived in dsh's web app or terminal).
func (m *Manager) dshArchived() map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(m.dshHome(), "storages", "workspace.json"))
	if err != nil {
		return out
	}
	var ws struct {
		Global struct {
			ArchivedSessionIDs []string `json:"archivedSessionIds"`
		} `json:"global"`
	}
	if json.Unmarshal(b, &ws) == nil {
		for _, id := range ws.Global.ArchivedSessionIDs {
			out[id] = true
		}
	}
	return out
}

// --- transcript ----------------------------------------------------------------------------------

// transcriptDropped are log events the app never shows: the system prompt, request headers with every tool schema,
// developer messages. (request/context stays: it carries the context window.)
var transcriptDropped = map[string]bool{"request/header": true, "system/message": true, "developer/message": true}

// hiddenUserKinds are user/message sources that are context for the model only (large, never shown).
var hiddenUserKinds = map[string]bool{"runtime-context": true, "skill-catalog": true, "time-context": true}

// Transcript is a chat's events (or a page of them) as the app reads them.
type Transcript struct {
	Session  string            `json:"session"`
	Header   json.RawMessage   `json:"header,omitempty"`
	Events   []json.RawMessage `json:"events"`
	HasMore  bool              `json:"has_more"` // more events in the requested paging direction
	FirstSeq int64             `json:"first_seq"`
	LastSeq  int64             `json:"last_seq"`
	Turns    int               `json:"turns"` // turns scanned in the log
}

type logEvent struct {
	seq       int64
	turnStart bool
	raw       []byte
}

// ReadTranscript reads a chat's log once and returns, without what the app never shows:
//   - tail > 0: the last tail turns (before beforeSeq when it is ≥ 0), for opening long chats page by page; with
//     maxBytes > 0 fewer when they would be bigger than that (the newest of them always comes);
//   - afterSeq ≥ 0: the events after afterSeq (catching up after a reconnect), up to maxBytes when positive;
//   - otherwise every event.
func (m *Manager) ReadTranscript(ctx context.Context, id string, tail, maxBytes int, beforeSeq, afterSeq int64) (*Transcript, error) {
	return m.readTranscript(ctx, id, tail, maxBytes, beforeSeq, afterSeq, false)
}

func (m *Manager) readTranscript(ctx context.Context, id string, tail, maxBytes int, beforeSeq, afterSeq int64, memory bool) (*Transcript, error) {
	dir := m.sessionDir(id)
	if dir == "" {
		return nil, errors.New("this chat does not exist in dsh")
	}
	log := logFile(dir)
	if log == "" {
		return nil, errors.New("this chat has no log")
	}
	t := &Transcript{Session: id, Events: []json.RawMessage{}, FirstSeq: -1, LastSeq: -1}
	// Keep only the rolling page. Reuse evicted event buffers instead of
	// allocating another copy of the entire decompressed log.
	var events, spare []logEvent
	var size, starts int
	paged := tail > 0 && afterSeq < 0
	var tooBig bool
	first := true
	err := readLog(log, func(line []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		if first {
			first = false
			t.Header = append(json.RawMessage(nil), line...)
			return true
		}
		var head struct {
			Type string `json:"type"`
			Seq  *int64 `json:"seq"`
			Data struct {
				Source struct {
					Kind string `json:"kind"`
				} `json:"source"`
			} `json:"data"`
		}
		if json.Unmarshal(line, &head) != nil || head.Seq == nil || transcriptDropped[head.Type] {
			return true
		}
		if head.Type == "turn/start" {
			t.Turns++
		}
		seq := *head.Seq
		if afterSeq >= 0 && seq <= afterSeq || beforeSeq >= 0 && seq >= beforeSeq {
			return true
		}
		if head.Type == "user/message" && hiddenUserKinds[head.Data.Source.Kind] {
			return true
		}
		if memory {
			switch head.Type {
			case "turn/start", "turn/end", "user/message", "assistant/message", "compaction/summary":
			default:
				return true
			}
		}
		start := head.Type == "turn/start"
		if tooBig {
			if !start {
				return true
			}
			// The oversized turn is older than this page. A request
			// ending at that turn must still fail, never silently skip it.
			t.HasMore = true
			starts, size, events, tooBig = 0, 0, nil, false
		}
		if start {
			starts++
		}
		if head.Type == "assistant/message" || head.Type == "assistant/attempt" {
			line = stripEventStream(line)
		}
		// A reconnect reads forward. Stop before the next event so the
		// client can resume from the last sequence in this page.
		if afterSeq >= 0 && maxBytes > 0 && len(events) > 0 && size+len(line) > maxBytes {
			t.HasMore = true
			return false
		}
		size += len(line)
		for paged && starts > 1 && (starts > tail || (maxBytes > 0 && size > maxBytes)) {
			// Drop the oldest complete turn, including any preamble.
			seen := false
			for len(events) > 0 {
				e := events[0]
				if e.turnStart {
					if seen {
						break
					}
					seen = true
				}
				size -= len(e.raw)
				if cap(e.raw) <= 256<<10 && len(spare) < 128 {
					spare = append(spare, e)
				}
				events[0] = logEvent{}
				events = events[1:]
			}
			starts--
			t.HasMore = true
			tooBig = false
		}
		// Never send a partial exchange as complete. A single oversized
		// memory turn may exceed the soft page size but has a hard ceiling.
		if memory && size > 8<<20 {
			tooBig = true
			return true
		}
		var raw []byte
		if n := len(spare); n > 0 {
			raw = spare[n-1].raw[:0]
			spare[n-1] = logEvent{}
			spare = spare[:n-1]
		}
		events = append(events, logEvent{seq: seq, turnStart: start, raw: append(raw, line...)})
		return true
	})
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if tooBig {
		return nil, errors.New("DSH memory turn exceeds 8 MiB")
	}
	for _, e := range events {
		t.Events = append(t.Events, e.raw)
	}
	if len(events) > 0 {
		t.FirstSeq, t.LastSeq = events[0].seq, events[len(events)-1].seq
	}
	return t, nil
}

// stripEventStream drops data.stream (the raw timed model stream, often larger than the message) from a log event.
func stripEventStream(raw []byte) []byte {
	if !bytes.Contains(raw, []byte(`"stream"`)) {
		return raw
	}
	var ev map[string]json.RawMessage
	if json.Unmarshal(raw, &ev) != nil {
		return raw
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(ev["data"], &data) != nil {
		return raw
	}
	if _, ok := data["stream"]; !ok {
		return raw
	}
	delete(data, "stream")
	ev["data"], _ = json.Marshal(data)
	out, err := json.Marshal(ev)
	if err != nil {
		return raw
	}
	return out
}

// --- attachments ---------------------------------------------------------------------------------

// attachmentFile is where dsh keeps a sent picture (a user message names it "sha256:<hex>"); "" when it is missing.
func (m *Manager) attachmentFile(sha string) string {
	sha = strings.TrimPrefix(strings.ToLower(sha), "sha256:")
	if !sha256Re.MatchString(sha) {
		return ""
	}
	p := filepath.Join(m.dshHome(), "attachments", "v1", "objects", sha[:2], sha)
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return p
}

// --- titles, archive, delete ---------------------------------------------------------------------

// chatMeta is what the app sets on dsh chats: its own titles and archive flags (false = unarchived in the app,
// over dsh's own archive set).
type chatMeta struct {
	Titles   map[string]string `json:"titles,omitempty"`
	Archived map[string]bool   `json:"archived,omitempty"`
}

type metaStore struct {
	mu   sync.Mutex
	path string
}

func (s *metaStore) load() chatMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *metaStore) loadLocked() chatMeta {
	var c chatMeta
	if b, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if c.Titles == nil {
		c.Titles = map[string]string{}
	}
	if c.Archived == nil {
		c.Archived = map[string]bool{}
	}
	return c
}

func (s *metaStore) update(fn func(*chatMeta)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.loadLocked()
	fn(&c)
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, b, 0o644)
}

// DeleteSession deletes a chat and its subagent chats from disk (a running turn is stopped first).
func (m *Manager) DeleteSession(ctx context.Context, id string) error {
	dir := m.sessionDir(id)
	if dir == "" {
		return errors.New("this chat does not exist in dsh")
	}
	ids := []string{id}
	if list, err := m.ListSessions(); err == nil {
		// children, and theirs
		for i := 0; i < len(ids); i++ {
			for _, s := range list {
				if s.ParentSession == ids[i] {
					ids = append(ids, s.ID)
				}
			}
		}
	}
	statuses := m.sessionStatuses()
	p := m.liveProc()
	for _, sid := range ids {
		if statuses[sid] == "running" {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, _ = m.control(cctx, "cancel", map[string]string{"sessionId": sid})
			cancel()
		}
	}
	for _, sid := range ids {
		if d := m.sessionDir(sid); d != "" {
			if err := os.RemoveAll(d); err != nil {
				return err
			}
		}
		_ = os.Remove(m.projCacheFile(sid))
		if p != nil {
			p.loadedMu.Lock()
			delete(p.loaded, sid)
			p.loadedMu.Unlock()
		}
	}
	m.forgetApprovals(ids)
	return m.meta.update(func(c *chatMeta) {
		for _, sid := range ids {
			delete(c.Titles, sid)
			delete(c.Archived, sid)
		}
	})
}
