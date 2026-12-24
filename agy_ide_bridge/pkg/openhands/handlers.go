package openhands

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin:     func(r *http.Request) bool { return true },
	ReadBufferSize:  16 << 10,
	WriteBufferSize: 64 << 10,
}

const maxLogLines = 300

// installJob is one install run, as the settings page shows it.
type installJob struct {
	running bool
	ok      bool
	tool    string
	lines   []string
	err     string
}

func (j *installJob) snapshot() map[string]interface{} {
	if j == nil {
		return nil
	}
	lines := j.lines
	if len(lines) > maxLogLines {
		lines = lines[len(lines)-maxLogLines:]
	}
	return map[string]interface{}{"running": j.running, "ok": j.ok, "tool": j.tool, "log": lines, "error": j.err}
}

func (m *Manager) jobSnapshotLocked() map[string]interface{} { return m.job.snapshot() }

// ServeHTTP routes /api/openhands/.
//
//	GET  /api/openhands/status                 installed, version, python, installer, running turn, config
//	GET  /api/openhands/config                 model, base url, whether a key is set
//	POST /api/openhands/config {"model","base_url","api_key","extra_env"}   save the settings runs use
//	POST /api/openhands/install                install (or update) the CLI in the background
//	GET  /api/openhands/job                    the install's log so far
//	POST /api/openhands/run {"prompt","cwd"}   start a headless turn
//	POST /api/openhands/stop                   end it (and everything it started)
//	GET  /api/openhands/sessions               turns kept on disk, newest first
//	GET  /api/openhands/log?id=ID              every line a turn printed
//	GET  /api/openhands/events                 WebSocket: each line as it prints, plus bridge_state frames
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/openhands")
	switch {
	case path == "/status" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, m.Status())

	case path == "/config" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "config": m.Config()})

	case path == "/config" && r.Method == http.MethodPost:
		var req struct {
			Model    *string           `json:"model"`
			BaseURL  *string           `json:"base_url"`
			APIKey   *string           `json:"api_key"`
			ExtraEnv map[string]string `json:"extra_env"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "error": "bad request: " + err.Error()})
			return
		}
		if err := m.SaveConfig(req.Model, req.BaseURL, req.APIKey, req.ExtraEnv); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "config": m.Config()})

	case path == "/install" && r.Method == http.MethodPost:
		if err := m.Install(); err != nil {
			writeJSON(w, http.StatusConflict, map[string]interface{}{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})

	case path == "/job" && r.Method == http.MethodGet:
		m.mu.Lock()
		job := m.jobSnapshotLocked()
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "job": job})

	case path == "/run" && r.Method == http.MethodPost:
		var req struct {
			Prompt string `json:"prompt"`
			CWD    string `json:"cwd"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "error": "bad request: " + err.Error()})
			return
		}
		id, err := m.Start(req.Prompt, req.CWD)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]interface{}{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "run_id": id})

	case path == "/stop" && r.Method == http.MethodPost:
		m.Stop()
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})

	case path == "/sessions" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "sessions": m.Sessions()})

	case path == "/log" && r.Method == http.MethodGet:
		b, err := m.Log(r.URL.Query().Get("id"))
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]interface{}{"success": false, "error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write(b)

	case path == "/events":
		m.serveEvents(w, r)

	default:
		writeJSON(w, http.StatusNotFound, map[string]interface{}{"success": false, "error": "unknown openhands route: " + path})
	}
}

// serveEvents streams every printed line to the app until it goes away.
func (m *Manager) serveEvents(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	events, cancel := m.Events()
	defer cancel()

	// the page learns the current state first, so it does not wait for the next turn to show a running one
	_ = conn.WriteJSON(Event{Type: "bridge_state", State: "hello", RunID: m.RunID()})

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-closed:
			return
		case <-r.Context().Done():
			return
		case ev := <-events:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteJSON(ev); err != nil {
				return
			}
		case <-ping.C:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// Install downloads the CLI in the background (uv, then pipx, then pip) and records every line for the settings page.
func (m *Manager) Install() error {
	m.mu.Lock()
	if m.job != nil && m.job.running {
		m.mu.Unlock()
		return fmt.Errorf("an install is already running")
	}
	tool := m.Tool()
	if tool == "" {
		m.mu.Unlock()
		return fmt.Errorf("no Python or uv on this machine: install Python 3.12 first")
	}
	job := &installJob{running: true, tool: tool}
	m.job = job
	m.mu.Unlock()

	go func() {
		cmd := installCommand(tool, m.Python())
		cmd.Env = append(cmd.Env, "NO_COLOR=1", "TERM=dumb", "PIP_DISABLE_PIP_VERSION_CHECK=1")
		out, err := cmd.CombinedOutput()
		m.mu.Lock()
		job.running = false
		job.lines = splitLines(string(out))
		if err != nil {
			job.err = err.Error()
		} else {
			job.ok = m.BinPath() != ""
			if !job.ok {
				job.err = "the installer finished but no openhands binary was found"
			}
		}
		m.mu.Unlock()
	}()
	return nil
}

// installCommand is the installer for a tool, with the package the CLI ships in: PyPI's `openhands`
// ("OpenHands CLI"), not `openhands-ai` (the agent library, which ships no openhands binary).
func installCommand(tool, python string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	// the command owns the timeout: cancel is called by the process ending, or by the deadline
	go func() { <-ctx.Done(); cancel() }()
	switch tool {
	case "uv":
		return exec.CommandContext(ctx, "uv", "tool", "install", "--force", "openhands")
	case "pipx":
		return exec.CommandContext(ctx, "pipx", "install", "--force", "openhands")
	default:
		if python == "" {
			python = "python3"
		}
		return exec.CommandContext(ctx, python, "-m", "pip", "install", "--user", "--upgrade", "openhands")
	}
}

func splitLines(s string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// a compile-time check that the manager is the handler main.go registers
var _ http.Handler = (*Manager)(nil)
