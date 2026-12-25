package opencode

import "testing"

func TestForegroundShellWithNameOnInputStart(t *testing.T) {
	var m Manager
	final := map[string]string{}
	emit := func(typ, fields string) {
		m.attnEvent([]byte(`{"type":"`+typ+`","data":{"sessionID":"sleep-test","assistantMessageID":"msg1","id":"c",`+fields+`}}`), final, nil)
	}
	emit("session.tool.input.started", `"name":"shell"`)
	emit("session.tool.input.ended", `"text":"{\"command\":\"sleep 20\"}"`)
	if rows := m.commands.Snapshot("sleep-test"); len(rows) != 0 {
		t.Fatalf("argument streaming started an execution timer: %+v", rows)
	}
	emit("session.tool.called", `"input":{"command":"sleep 20"},"executed":false`)
	rows := m.commands.Snapshot("sleep-test")
	if len(rows) != 1 || rows[0].Label != "sleep 20" || rows[0].Task != "" || rows[0].Started <= 0 {
		t.Fatalf("missing foreground command: %+v", rows)
	}
	emit("session.tool.success", `"metadata":{"exit":0}`)
	if rows := m.commands.Snapshot("sleep-test"); len(rows) != 0 {
		t.Fatalf("finished shell still visible: %+v", rows)
	}
}

func TestToolNameBelongsToOneMessageAndSession(t *testing.T) {
	var m Manager
	start := map[string]interface{}{"assistantMessageID": "m", "id": "c", "name": "bash"}
	call := func(chat, message string) {
		m.commandEvent(chat, "session.tool.called", map[string]interface{}{
			"assistantMessageID": message, "id": "c", "input": map[string]interface{}{"command": "sleep 20"},
		})
	}
	m.commandEvent("a", "session.tool.input.started", start)
	call("b", "m")
	call("a", "other")
	if len(m.commands.Snapshot("a")) != 0 || len(m.commands.Snapshot("b")) != 0 {
		t.Fatal("an unrelated call inherited the shell name")
	}
	m.commandEvent("a", "session.execution.interrupted", nil)
	call("a", "m")
	if len(m.commands.Snapshot("a")) != 0 {
		t.Fatal("interrupted input leaked into the next turn")
	}
}

func TestShellOutlivesToolAndTurn(t *testing.T) {
	var m Manager
	emit := func(typ, data string) {
		m.attnEvent([]byte(`{"type":"`+typ+`","data":{"sessionID":"op-test",`+data+`}}`), map[string]string{}, nil)
	}
	emit("session.tool.called", `"name":"shell","id":"c","input":{"command":"sleep 30"}`)
	emit("session.tool.success", `"id":"c","metadata":{"shellID":"sh_7","status":"running"}`)
	emit("session.idle", `"id":"idle"`)
	if rows := m.commands.Snapshot("op-test"); len(rows) != 1 || rows[0].Task != "sh_7" || rows[0].Label != "sleep 30" {
		t.Fatal(rows)
	}
	emit("session.synthetic", `"metadata":{"source":"shell","shellID":"sh_7","state":"completed"}`)
	if rows := m.commands.Snapshot("op-test"); len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestNativeShellLifecycle(t *testing.T) {
	var m Manager
	emit := func(event string) {
		m.attnEvent([]byte(event), map[string]string{}, nil)
	}
	emit(`{"type":"session.tool.called","data":{"sessionID":"a","name":"shell","id":"one","input":{"command":"sleep 20"}}}`)
	emit(`{"type":"session.tool.progress","data":{"sessionID":"a","id":"one","metadata":{"shellID":"sh_1"}}}`)
	if rows := m.commands.Snapshot("a"); len(rows) != 1 || rows[0].Shell != "sh_1" || rows[0].Task != "" {
		t.Fatal(rows)
	}
	success := `{"type":"session.tool.success","data":{"sessionID":"a","id":"one","metadata":{"shellID":"sh_1","status":"running"}}}`
	emit(success)
	emit(`{"type":"session.execution.succeeded","data":{"sessionID":"a"}}`)
	m.commands.Disconnect(false)
	m.commands.RestoreShell("a", "sh_1", "sleep 20", 1000)
	m.commands.RestoreShell("b", "sh_2", "sleep 20", 1000)
	m.commands.DropUnconfirmed()
	if rows := m.commands.Snapshot("a"); len(rows) != 1 || rows[0].Uncertain || rows[0].Call != "one" {
		t.Fatal(rows)
	}
	emit(`{"type":"shell.exited","data":{"id":"sh_1","exit":0,"status":"exited"}}`)
	emit(success)
	if len(m.commands.Snapshot("a")) != 0 || len(m.commands.Snapshot("b")) != 1 {
		t.Fatal("late tool result or cross-session exit")
	}
	emit(`{"type":"session.inbox.enqueued","data":{"sessionID":"b","item":{"type":"synthetic","payload":{"metadata":{"source":"shell","shellID":"sh_2","state":"completed"}}}}}`)
	if rows := m.commands.Snapshot("b"); len(rows) != 0 {
		t.Fatal(rows)
	}
}
