package devicelink_test

import (
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gemini-server/pkg/buildinfo"
	"gemini-server/pkg/config"
	"gemini-server/pkg/handlers"
	"gemini-server/pkg/security"
	"gemini-server/pkg/ws"
)

// The optional JVM wrapper can borrow this real handler stack. No bridge
// main, binary resolution, CLI invocation, mutating route or user files.
func TestDesktopHTTPFixture(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, "projects")
	if err := os.MkdirAll(filepath.Join(root, "example"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{HomeDir: home, ProjectsBaseDir: root}
	h := handlers.NewHandler(cfg, nil)
	monitor := ws.NewHub(cfg)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", h.StatusHandler)
	mux.HandleFunc("/api/projects", h.ProjectsHandler)
	mux.HandleFunc("/ws", monitor.ServeWS)
	key := security.GenerateToken()
	server := httptest.NewServer(security.GuardResponse(key, security.AuthMiddleware(key, mux)))
	defer server.Close()
	defer monitor.Close()
	resp, err := server.Client().Get(server.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("missing credential accepted")
	}
	if os.Getenv("ANTIGEM_TEST_HTTP_PIPE") != "1" {
		return
	}
	buildinfo.Override = "fixture"
	// The test parent alone receives the disposable port and token.
	port := server.Listener.Addr().(*net.TCPAddr).Port
	if err := binary.Write(os.Stdout, binary.BigEndian, uint16(port)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(os.Stdout, key); err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, os.Stdin)
}
