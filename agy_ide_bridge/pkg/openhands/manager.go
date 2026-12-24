// Package openhands runs OpenHands (pip package openhands) turns on this machine.
//
// The `openhands` CLI is a terminal UI with no headless one-shot mode, so a turn runs the OpenHands SDK
// (`openhands.sdk`, shipped with openhands-ai) through the driver in driver.py: it prints one JSON object per line (an
// action, an observation, a message) and takes the model and its key from LLM_MODEL / LLM_API_KEY / LLM_BASE_URL,
// so a run needs no file in the user's home. This package owns that run: the install, the settings, the process tree
// and a log of every line it printed (see handlers.go for the routes).
package openhands

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gemini-server/pkg/procgroup"
)

// driverPy is the turn driver: written under root() and run by the interpreter the CLI itself uses.
//
//go:embed driver.py
var driverPy string

// Config is what the app saved for OpenHands: the model its runs use and, from the settings page, the key.
type Config struct {
	Model    string            `json:"model"`
	BaseURL  string            `json:"base_url"`
	APIKey   string            `json:"api_key"`
	ExtraEnv map[string]string `json:"extra_env,omitempty"`
}

// Manager runs one OpenHands turn at a time and serves /api/openhands/.
type Manager struct {
	home      string
	workspace string
	customBin string

	// DriverPath overrides the embedded driver (a test points it at a stand-in script); empty means the real one.
	DriverPath string

	mu      sync.Mutex
	cfg     Config
	job     *installJob
	run     *Run
	subs    map[int64]chan Event
	nextSub int64
	seq     int64
}

// NewManager builds the manager. customBin is --openhands-bin=…; when empty the binary is looked for on the PATH and
// in the places the installers put it.
func NewManager(home, workspace, customBin string) *Manager {
	m := &Manager{home: home, workspace: workspace, customBin: customBin, subs: map[int64]chan Event{}}
	m.cfg, _ = m.loadConfig()
	return m
}

func (m *Manager) root() string       { return filepath.Join(m.home, ".antigem", "openhands") }
func (m *Manager) configPath() string { return filepath.Join(m.root(), "config.json") }
func (m *Manager) runsDir() string    { return filepath.Join(m.root(), "runs") }

func (m *Manager) loadConfig() (Config, error) {
	var c Config
	b, err := os.ReadFile(m.configPath())
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

// Config returns the saved settings with the key taken out: what the app may show.
func (m *Manager) Config() map[string]interface{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return map[string]interface{}{
		"model":     m.cfg.Model,
		"base_url":  m.cfg.BaseURL,
		"has_key":   m.cfg.APIKey != "",
		"extra_env": m.cfg.ExtraEnv,
	}
}

// SaveConfig stores the settings the app sent (a field left out keeps its value; an empty key clears it).
func (m *Manager) SaveConfig(model, baseURL, apiKey *string, extraEnv map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if model != nil {
		m.cfg.Model = strings.TrimSpace(*model)
	}
	if baseURL != nil {
		m.cfg.BaseURL = strings.TrimSpace(*baseURL)
	}
	if apiKey != nil {
		m.cfg.APIKey = strings.TrimSpace(*apiKey)
	}
	if extraEnv != nil {
		m.cfg.ExtraEnv = extraEnv
	}
	if err := os.MkdirAll(m.root(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	// the key lives in this file, so only the user that wrote it may read it
	return os.WriteFile(m.configPath(), b, 0o600)
}

// BinPath is the openhands executable, or "" when it is not installed.
func (m *Manager) BinPath() string {
	if m.customBin != "" {
		if _, err := os.Stat(m.customBin); err == nil {
			return m.customBin
		}
	}
	for _, c := range []string{
		filepath.Join(m.home, ".local", "bin", "openhands"),
		filepath.Join(m.root(), "venv", "bin", "openhands"),
	} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("openhands"); err == nil {
		return p
	}
	return ""
}

// Version is the installed CLI's version: `openhands --version` when the binary answers it, else the `openhands`
// package's version as the interpreter the CLI uses sees it (the CLI imports a lot, so this may be slow on a phone).
func (m *Manager) Version() string {
	bin := m.BinPath()
	if bin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, bin, "--version").Output(); err == nil {
		if v := strings.TrimSpace(string(out)); v != "" {
			return v
		}
	}
	if py := m.Interpreter(); py != "" {
		query := `import importlib.metadata as m; print(m.version("openhands"))`
		if out, err := exec.CommandContext(ctx, py, "-c", query).Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				return "openhands " + v
			}
		}
	}
	return ""
}

// Interpreter is the Python the CLI installed into: the one its shebang names (uv tool, pipx and pip --user each
// get their own), else the python3 on the PATH.
func (m *Manager) Interpreter() string {
	bin := m.BinPath()
	if bin != "" {
		if f, err := os.Open(bin); err == nil {
			line, _ := bufio.NewReader(f).ReadString('\n')
			f.Close()
			if strings.HasPrefix(line, "#!") {
				fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, "#!")))
				if len(fields) > 0 {
					cand := fields[0]
					if filepath.Base(cand) == "env" && len(fields) > 1 {
						cand = fields[1]
					}
					if st, err := os.Stat(cand); err == nil && !st.IsDir() {
						return cand
					}
				}
			}
		}
	}
	return m.Python()
}

// driver returns the script a turn runs: the override, else the embedded one written under root().
func (m *Manager) driver() (string, error) {
	if m.DriverPath != "" {
		return m.DriverPath, nil
	}
	path := filepath.Join(m.root(), "driver.py")
	if b, err := os.ReadFile(path); err == nil && string(b) == driverPy {
		return path, nil
	}
	if err := os.MkdirAll(m.root(), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(driverPy), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// Python is the interpreter an install would use.
func (m *Manager) Python() string {
	for _, name := range []string{"python3", "python"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// Tool names the installer that would be used: uv, pipx, pip, or "" when there is no Python at all.
func (m *Manager) Tool() string {
	if _, err := exec.LookPath("uv"); err == nil {
		return "uv"
	}
	if _, err := exec.LookPath("pipx"); err == nil {
		return "pipx"
	}
	if m.Python() != "" {
		return "pip"
	}
	return ""
}

// Status is what the app shows: installed, which version, and whether a turn runs.
func (m *Manager) Status() map[string]interface{} {
	bin := m.BinPath()
	version := ""
	if bin != "" {
		version = m.Version()
	}
	m.mu.Lock()
	runID, running := "", m.run != nil && m.run.running
	if running {
		runID = m.run.id
	}
	job := m.jobSnapshotLocked()
	m.mu.Unlock()
	return map[string]interface{}{
		"success":     true,
		"installed":   bin != "",
		"binary":      bin,
		"version":     version,
		"python":      m.Python(),
		"tool":        m.Tool(),
		"running":     running,
		"run_id":      runID,
		"config":      m.Config(),
		"install_job": job,
	}
}

// Run is one headless turn.
type Run struct {
	id      string
	pid     int
	running bool
	log     *os.File
}

// RunID is the id of the running turn ("" when none runs).
func (m *Manager) RunID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run == nil || !m.run.running {
		return ""
	}
	return m.run.id
}

// Start begins a headless turn: OpenHands works in cwd on prompt, and every line it prints goes to the subscribers of
// Events() and into runs/<id>.jsonl.
//
// A run approves every action of the agent (nobody sits in front of the machine to confirm them), so the working
// folder is the project the user opened, never the phone at large.
func (m *Manager) Start(prompt, cwd string) (string, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "", errors.New("the task is empty")
	}
	bin := m.BinPath()
	if bin == "" {
		return "", errors.New("OpenHands is not installed yet")
	}
	if m.RunID() != "" {
		return "", errors.New("a turn is already running")
	}
	if cwd == "" {
		cwd = m.workspace
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", errors.New("the working folder does not exist")
	}

	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()

	id := time.Now().Format("20060102-150405")
	if err := os.MkdirAll(m.runsDir(), 0o755); err != nil {
		return "", err
	}
	log, err := os.OpenFile(filepath.Join(m.runsDir(), id+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", err
	}

	interpreter := m.Interpreter()
	if interpreter == "" {
		log.Close()
		return "", errors.New("no Python found: install the OpenHands CLI first")
	}
	driver, err := m.driver()
	if err != nil {
		log.Close()
		return "", err
	}
	args := []string{driver, "-t", prompt, "--cwd", cwd}
	cmd := exec.Command(interpreter, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "TERM=dumb", "OPENHANDS_SUPPRESS_BANNER=1")
	if cfg.Model != "" {
		cmd.Env = append(cmd.Env, "LLM_MODEL="+cfg.Model)
	}
	if cfg.APIKey != "" {
		cmd.Env = append(cmd.Env, "LLM_API_KEY="+cfg.APIKey)
	}
	if cfg.BaseURL != "" {
		cmd.Env = append(cmd.Env, "LLM_BASE_URL="+cfg.BaseURL)
	}
	for k, v := range cfg.ExtraEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	procgroup.Setup(cmd)
	procgroup.HideConsole(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Close()
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		log.Close()
		return "", err
	}
	if err := cmd.Start(); err != nil {
		log.Close()
		return "", err
	}

	run := &Run{id: id, pid: cmd.Process.Pid, running: true, log: log}
	m.mu.Lock()
	m.run = run
	m.mu.Unlock()

	m.publish(Event{Type: "bridge_state", State: "running", RunID: id, Prompt: prompt})

	var wg sync.WaitGroup
	pump := func(source *bufio.Reader, stream string) {
		defer wg.Done()
		for {
			line, readErr := source.ReadString('\n')
			if line != "" {
				m.record(line, stream, id, log)
			}
			if readErr != nil {
				return
			}
		}
	}
	wg.Add(2)
	go pump(bufio.NewReaderSize(stdout, 1<<16), "stdout")
	go pump(bufio.NewReaderSize(stderr, 1<<16), "stderr")
	go func() {
		wg.Wait()
		waitErr := cmd.Wait()
		log.Close()
		m.mu.Lock()
		if m.run == run {
			run.running = false
		}
		m.mu.Unlock()
		state, message := "done", ""
		if waitErr != nil {
			state = "failed"
			message = waitErr.Error()
		}
		m.publish(Event{Type: "bridge_state", State: state, RunID: id, Error: message})
	}()
	return id, nil
}

// record sends one printed line to the app and to the log.
func (m *Manager) record(line, stream, runID string, log *os.File) {
	line = strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(line) == "" {
		return
	}
	ev := ParseLine(line)
	ev.Stream = stream
	ev.RunID = runID
	if b, err := json.Marshal(ev); err == nil {
		_, _ = log.Write(append(b, '\n'))
	}
	m.publish(ev)
}

// Stop ends the running turn and everything it started.
func (m *Manager) Stop() {
	m.mu.Lock()
	run := m.run
	m.mu.Unlock()
	if run == nil || !run.running {
		return
	}
	procgroup.Terminate(run.pid, false)
	time.AfterFunc(time.Second, func() { procgroup.Terminate(run.pid, true) })
}

// Session is one saved turn, as the app lists it.
type Session struct {
	ID      string `json:"id"`
	Bytes   int64  `json:"bytes"`
	ModTime string `json:"modified"`
}

// Sessions lists the turns on disk, newest first (it works while no turn runs).
func (m *Manager) Sessions() []Session {
	entries, err := os.ReadDir(m.runsDir())
	if err != nil {
		return nil
	}
	out := make([]Session, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Session{ID: strings.TrimSuffix(e.Name(), ".jsonl"), Bytes: info.Size(), ModTime: info.ModTime().Format(time.RFC3339)})
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Log returns the lines a saved turn printed.
func (m *Manager) Log(id string) ([]byte, error) {
	if id == "" || strings.ContainsAny(id, "/\\") {
		return nil, errors.New("bad session id")
	}
	return os.ReadFile(filepath.Join(m.runsDir(), id+".jsonl"))
}
