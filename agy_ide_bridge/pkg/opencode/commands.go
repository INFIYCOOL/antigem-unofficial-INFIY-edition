package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

type toolInputKey struct {
	message string
	call    string
}

// Called under m.mu on the global event stream, including while no chat is open.
func (m *Manager) commandEvent(chat, typ string, d map[string]interface{}) {
	if chat == "" {
		return
	}
	call := str(d, "id")
	switch typ {
	case "session.tool.input.started":
		// OpenCode sends the name before streaming arguments. Execution hasn't begun.
		name := str(d, "name")
		if call == "" || name == "" {
			return
		}
		if m.toolNames == nil {
			m.toolNames = make(map[string]map[toolInputKey]string)
		}
		if m.toolNames[chat] == nil {
			m.toolNames[chat] = make(map[toolInputKey]string)
		}
		m.toolNames[chat][toolInputKey{str(d, "assistantMessageID"), call}] = name
	case "session.tool.called":
		// The call carries the parsed input and may omit the name. Resolve it
		// here so both the process count and the attention feed see the same tool.
		names := m.toolNames[chat]
		key := toolInputKey{str(d, "assistantMessageID"), call}
		if str(d, "name") == "" && names[key] != "" {
			d["name"] = names[key]
		}
		delete(names, key)
		if len(names) == 0 {
			delete(m.toolNames, chat)
		}
		switch strings.ToLower(str(d, "name")) {
		case "shell", "bash", "pty", "terminal":
			input, _ := d["input"].(map[string]interface{})
			m.commands.Start(chat, call, str(input, "command", "cmd"))
		}
	case "permission.asked":
		src, _ := d["source"].(map[string]interface{})
		m.commands.Wait(chat, str(src, "id"), call)
	case "permission.replied":
		m.commands.Reply(chat, str(d, "requestID", "id"), str(d, "reply") != "reject")
	case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted", "session.idle":
		delete(m.toolNames, chat)
		m.commands.EndTurn(chat)
	}
}

func (m *Manager) commandResult(chat, typ, call, source, shell, status string) {
	// A very short shell can exit before its tool result reaches the stream.
	if shell != "" && slices.Contains(m.recentExits[:], shell) {
		m.commands.Result(chat, call)
		return
	}
	if typ == "session.tool.progress" {
		m.commands.BindShell(chat, call, shell)
		return
	}
	if typ == "session.synthetic" {
		if source == "shell" {
			m.commands.Finish(chat, "", shell)
		}
		return
	}
	if typ == "session.tool.success" && shell != "" && status == "running" {
		// The watcher can connect after the tool was called.
		m.commands.Start(chat, call, shell)
		m.commands.BindShell(chat, call, shell)
		m.commands.Detach(chat, call, shell)
	} else {
		m.commands.Result(chat, call)
	}
}

// Subscribe first so an exit racing this bounded read is still delivered.
// Older servers without /shell continue to use tool and synthetic events.
func (m *Manager) restoreShells(parent context.Context, address, password string, exited <-chan struct{}) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/api/shell", nil)
	if err != nil {
		return
	}
	req.SetBasicAuth("opencode", password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct {
			ID, Status, Command string
			Metadata            struct{ SessionID string }
			Time                struct{ Started int64 }
		}
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&list) != nil || list.Data == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.exited != exited {
		return
	}
	for _, shell := range list.Data {
		if shell.Status == "running" {
			m.commands.RestoreShell(shell.Metadata.SessionID, shell.ID, shell.Command, shell.Time.Started)
		}
	}
	m.commands.DropUnconfirmed()
}
