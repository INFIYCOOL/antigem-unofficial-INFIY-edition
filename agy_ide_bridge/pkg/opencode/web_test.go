package opencode

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"gemini-server/pkg/security"
)

func TestWebLinkRequiresBridgeAuthAndUsesManagedServer(t *testing.T) {
	const token = "abcdefghijkl"
	const password = "test-managed-password"
	const code = "abcdefghijklmnopqrstuv"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/info":
			if r.Header.Get("Authorization") != "" {
				t.Error("expected an anonymous check")
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/api/pair":
			user, pass, ok := r.BasicAuth()
			if r.Method != http.MethodPost || !ok || user != "opencode" || pass != password {
				t.Error("expected the managed server's credentials")
			}
			io.WriteString(w, `{"code":"`+code+`","expires_in":300,"other":"ignored"}`)
		default:
			t.Error("unexpected OpenCode request")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	m := &Manager{cmd: &exec.Cmd{}, exited: make(chan struct{}), address: server.Listener.Addr().String(), password: password}
	handler := security.AuthMiddleware(token, m)
	req := httptest.NewRequest(http.MethodPost, "/api/opencode/web?origin=http://example.invalid", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), code) {
		t.Fatal("expected the bridge to reject anonymous pairing")
	}
	req.Header.Set(security.BuildFramedHeader(token), "true")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(body, code) || !strings.Contains(body, server.URL) ||
		strings.Contains(body, password) || strings.Contains(body, "ignored") || strings.Contains(body, "example.invalid") {
		t.Fatalf("unexpected sign-in response: %d %s", rec.Code, body)
	}
}

func TestBrowserPairFailsClosed(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/info" {
					t.Error("pairing attempted without confirming authentication")
				}
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(status)
			}))
			defer server.Close()
			if _, ok := browserPair(t.Context(), server.URL, "password"); ok {
				t.Fatal("unexpected sign-in link")
			}
		})
	}
}

func TestBrowserLinkExcludedFromStatusLogs(t *testing.T) {
	m := &Manager{}
	m.addLog("server listening")
	m.addLog("Password: test")
	m.addLog("GET /auth/connect/example")
	if logs := m.recentLogs(20); len(logs) != 1 || logs[0] != "server listening" {
		t.Fatal("sensitive server log retained")
	}
}
