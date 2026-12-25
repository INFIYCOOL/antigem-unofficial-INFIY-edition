package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"time"
)

// ListenProvider is used only by the bundled Android bridge. The socket lives inside the
// app's private no-backup directory. There is no HTTP route or read-back operation.
func (m *HubManager) ListenProvider(path string, required bool) (io.Closer, error) {
	m.mu.Lock()
	m.providerPending = required
	m.mu.Unlock()
	if runtime.GOOS != "android" || m.Disabled || m.Headless {
		return nil, errors.New("phone bridge required")
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			m.receiveProvider(conn)
		}
	}()
	return listener, nil
}

func (m *HubManager) receiveProvider(conn net.Conn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(40 * time.Second))
	var request struct {
		Mode string `json:"mode"`
		Key  string `json:"key"`
	}
	if json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&request) != nil {
		return
	}
	switch request.Mode {
	case "gemini":
		if request.Key == "" || strings.ContainsAny(request.Key, " \t\r\n\x00") {
			return
		}
	case "account":
		if request.Key != "" {
			return
		}
	default:
		return
	}
	err := m.restartWith(func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.geminiKey = request.Key
		m.providerPending = false
		return nil
	}, true)
	if err == nil {
		io.WriteString(conn, "ok\n")
	}
}
