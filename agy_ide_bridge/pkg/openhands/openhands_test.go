package openhands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseLineKeepsTheCLIEvent(t *testing.T) {
	ev := ParseLine(`{"type":"action","action":"write","path":"app.py"}` + "\n")
	if ev.Type != "line" || ev.Event != "action" || ev.Action != "write" {
		t.Fatalf("got %+v", ev)
	}
	var data map[string]interface{}
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		t.Fatalf("data is not the printed object: %v", err)
	}
	if data["path"] != "app.py" {
		t.Fatalf("data lost a field: %+v", data)
	}
}

func TestParseLineFallsBackToText(t *testing.T) {
	for _, line := range []string{"Warning: model not set", `{"broken": }`, ""} {
		ev := ParseLine(line)
		if ev.Type != "text" {
			t.Fatalf("%q parsed as %+v", line, ev)
		}
	}
	if ev := ParseLine(`[1,2,3]`); ev.Type != "text" || ev.Text != "[1,2,3]" {
		t.Fatalf("an array is not a CLI event: %+v", ev)
	}
}

func TestConfigRoundTripKeepsTheKeyOutOfStatus(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	model, base, key := "anthropic/claude-sonnet-4", "https://example.test/v1", "sk-secret"
	if err := m.SaveConfig(&model, &base, &key, nil); err != nil {
		t.Fatal(err)
	}
	again := NewManager(home, home, "")
	if got := again.Config()["model"]; got != model {
		t.Fatalf("model did not persist: %v", got)
	}
	if got := again.Config()["has_key"]; got != true {
		t.Fatalf("key did not persist: %v", got)
	}
	st := again.Status()
	cfg, _ := st["config"].(map[string]interface{})
	if _, leaked := cfg["api_key"]; leaked || cfg["has_key"] != true {
		t.Fatalf("the key must not come back to the app: %+v", cfg)
	}
	// a field left out keeps its value; an empty key clears it
	empty := ""
	if err := again.SaveConfig(nil, nil, &empty, nil); err != nil {
		t.Fatal(err)
	}
	if again.Config()["model"] != model || again.Config()["has_key"] != false {
		t.Fatalf("saving one field changed the others: %+v", again.Config())
	}
}

// fakeCLI is a stand-in for the real CLI: it answers --version, and prints two JSON lines for a run.
func fakeCLI(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, "openhands")
	script := `#!/bin/sh
case "$1" in
  --version) echo "openhands 1.2.3"; exit 0 ;;
esac
echo '{"type":"action","action":"run","command":"ls"}'
sleep 0.05
echo '{"type":"observation","content":"a.txt"}'
echo "not json at all"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStartStreamsEveryLineAndEndsTheTurn(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "project")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewManager(home, work, fakeCLI(t, home))

	if !m.Status()["installed"].(bool) {
		t.Fatal("a binary the manager was pointed at must count as installed")
	}
	if v := m.Version(); v != "openhands 1.2.3" {
		t.Fatalf("version: %q", v)
	}

	events, cancel := m.Events()
	defer cancel()

	runID, err := m.Start("list the folder", work)
	if err != nil {
		t.Fatal(err)
	}
	if runID == "" {
		t.Fatal("no run id")
	}
	if _, err := m.Start("again", work); err == nil {
		t.Fatal("a second turn must not start while one runs")
	}

	got := map[string]int{}
	deadline := time.After(15 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-events:
			if ev.Type == "bridge_state" {
				if ev.State == "running" || ev.State == "hello" {
					continue
				}
				if ev.State != "done" {
					t.Fatalf("turn ended %q (%s)", ev.State, ev.Error)
				}
				done = true
				continue
			}
			got[ev.Type]++
		case <-deadline:
			t.Fatalf("the turn never ended; events: %+v", got)
		}
	}
	if got["line"] != 2 || got["text"] != 1 {
		t.Fatalf("events: %+v", got)
	}
	if m.RunID() != "" {
		t.Fatal("the turn still reports as running")
	}

	sessions := m.Sessions()
	if len(sessions) != 1 || sessions[0].ID != runID {
		t.Fatalf("sessions: %+v", sessions)
	}
	log, err := m.Log(runID)
	if err != nil {
		t.Fatal(err)
	}
	if lines := splitLines(string(log)); len(lines) != 3 {
		t.Fatalf("log kept %d lines: %s", len(lines), log)
	}
	if _, err := m.Log("../etc/passwd"); err == nil {
		t.Fatal("a path in the id must be refused")
	}
}

func TestStartRefusesWhatCannotWork(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	if _, err := m.Start("hello", home); err == nil {
		t.Fatal("no binary: a turn must not start")
	}
	m2 := NewManager(home, filepath.Join(home, "nope"), fakeCLI(t, home))
	if _, err := m2.Start("hello", filepath.Join(home, "nope")); err == nil {
		t.Fatal("a missing folder must be refused")
	}
	if _, err := m2.Start("   ", home); err == nil {
		t.Fatal("an empty task must be refused")
	}
}
