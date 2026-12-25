//go:build linux && !android

package headless

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gemini-server/pkg/devicelink"
	"gemini-server/pkg/security"
	"github.com/google/uuid"
)

func fixture(t *testing.T) []string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("unprivileged service")
	}
	home, err := os.MkdirTemp("/tmp", "vps-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("TZ", "UTC")
	t.Setenv("TZ_OFFSET", "")
	t.Setenv("WORKSPACE_DIR", "/unselected")
	for _, d := range []string{"state", "identity", "work", "readonly"} {
		if err = os.Mkdir(filepath.Join(home, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil || os.WriteFile(filepath.Join(home, "identity", "installation.p256"), der, 0600) != nil {
		t.Fatal("key")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	u, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	if l.Addr().String() == u.LocalAddr().String() {
		return fixture(t)
	}
	return []string{"--headless", "--link-profile", uuid.NewString(), "--link-state", home + "/state", "--link-identity", home + "/identity", "--link-bind", u.LocalAddr().String(), "--port", strings.Split(l.Addr().String(), ":")[1], "--headless-agents=none"}
}

func TestWorkspaceAndConfiguration(t *testing.T) {
	args := fixture(t)
	home := os.Getenv("HOME")
	if err := os.Symlink(home+"/work", home+"/alias"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home+"/readonly", 0500); err != nil {
		t.Fatal(err)
	}
	roots := []string{"--headless-root=ro:" + home + "/readonly", "--headless-root=rw:" + home + "/work"}
	parse := func(flags ...string) (devicelink.Options, error) {
		o, _, err := devicelink.Parse(append(args, flags...), "", "")
		return o, err
	}
	o, err := parse(roots...)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := settings(o)
	if err != nil || cfg.WorkspaceDir != home+"/work" || o.Server.Roots[0].Write {
		t.Fatal("roots", err)
	}
	for _, bad := range [][]string{
		{"--headless-root=rw:relative"}, {"--headless-root=bad:/tmp"}, {"--dir", home + "/work", roots[0]},
		{"--tz=UTC", "--tz-offset=0"}, {"--port=88"}, {"--bin=/usr/bin/agy"}, {"--bind=0.0.0.0"},
		{"--show-token"}, {"--headless-version=a", "--headless-version=b"},
	} {
		if _, err := parse(bad...); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	for _, path := range []string{home, home + "/alias", home + "/state", home + "/identity", home + "/missing", home + "/readonly", "/"} {
		o, err := parse("--headless-root=rw:" + path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := settings(o); err == nil {
			t.Error("unsafe root", path)
		}
	}
	o, err = parse(roots[1], roots[1])
	if err != nil {
		t.Fatal(err)
	}
	if _, err = settings(o); err == nil {
		t.Error("overlapping roots")
	}
	o, err = parse()
	if err != nil {
		t.Fatal(err)
	}
	o.Agents["agy"] = true
	if _, err = settings(o); err == nil {
		t.Error("implicit workspace")
	}
	for _, v := range []devicelink.ServerOptions{{Offset: "999999"}, {Zone: "unknown/path"}, {Offset: "bad"}} {
		if _, err := location(v); err == nil {
			t.Error("invalid timezone")
		}
	}
	t.Setenv("HOME", "")
	if _, err = settings(o); err == nil {
		t.Error("missing home")
	}
}

// Test process only. No packaged program, agent executable or service manager.
func TestSupervisedService(t *testing.T) {
	if raw := os.Getenv("DL08_TEST_ARGS"); raw != "" {
		var args []string
		if json.Unmarshal([]byte(raw), &args) != nil {
			os.Exit(90)
		}
		o, _, err := devicelink.Parse(args, "", "")
		if err != nil {
			os.Exit(91)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		code := Run(ctx, o)
		stop()
		os.Exit(code)
	}
	args := fixture(t)
	home := os.Getenv("HOME")
	o, _, err := devicelink.Parse(args, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	start := func(argv []string) (*exec.Cmd, report) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSupervisedService$")
		b, _ := json.Marshal(argv)
		cmd.Env = append(os.Environ(), "DL08_TEST_ARGS="+string(b))
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		})
		line, err := bufio.NewReader(stdout).ReadBytes('\n')
		var r report
		if err != nil || json.Unmarshal(line, &r) != nil || r.Address != "" || bytes.Contains(line, []byte(home)) {
			t.Fatal("invalid service report", err)
		}
		return cmd, r
	}
	incompatible, r := start(append(args, "--headless-version=wrong"))
	if incompatible.Wait() == nil || incompatible.ProcessState.ExitCode() != 2 || r.Health != "incompatible" || r.Ready {
		t.Fatal("version gate")
	}
	if _, err := os.Stat(home + "/.antigem_bridge"); !os.IsNotExist(err) {
		t.Fatal("incompatible startup touched credentials")
	}
	child, r := start(args)
	if r.Health != "healthy" || !r.Ready || !r.PeerReady || r.Protocol != "1.0-1.1" || len(r.Agents) > 0 {
		t.Fatal("listener readiness")
	}
	token, err := security.ServiceToken()
	if err != nil {
		t.Fatal(err)
	}
	request := func(path string, auth bool, want int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+o.Server.Port+path+"?q=private-query", strings.NewReader("private-body"))
		if err != nil {
			t.Fatal(err)
		}
		if auth {
			req.Header.Set(security.BuildFramedHeader(token), "1")
		}
		client := http.Client{Timeout: 2 * time.Second}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || bytes.Contains(b, []byte(home)) || bytes.Contains(b, []byte(token)) {
			t.Fatalf("private endpoint %s status %d", path, res.StatusCode)
		}
	}
	request("/api/health", false, 200)
	request("/api/status", false, 401)
	request("/api/status", true, 200)
	for _, p := range []string{"/api/term/list", "/api/debug/report", "/api/shutdown", "/api/projects", "/api/codex/status", "/api/agy/web", "/api/link/admin"} {
		request(p, true, 404)
	}
	if child.Process.Kill() != nil || child.Wait() == nil {
		t.Fatal("test child crash")
	}
	args[len(args)-1] = "--headless-agents=agy,codex"
	missing, after := start(append(args, "--dir", home+"/work", "--bin", home+"/absent", "--codex-bin", home+"/absent", "--link-tcp"))
	if after.Health != "agent_missing" || after.Agents["agy"] != "missing" || after.Agents["codex"] != "missing" || !after.PeerReady || !after.Fallback || after.Generation == r.Generation {
		t.Fatal("recovery with missing agents")
	}
	if os.WriteFile(home+"/absent", []byte("test"), 0700) != nil {
		t.Fatal("fixture")
	}
	request("/api/status", true, 200)
	request("/api/codex/status", true, 404)
	if missing.Process.Signal(syscall.SIGTERM) != nil || missing.Wait() != nil {
		t.Fatal("signal drain")
	}
	if stderr.Len() != 0 {
		t.Fatal("unexpected log output")
	}
	if _, err := os.Stat(home + "/logs"); !os.IsNotExist(err) {
		t.Fatal("legacy runlog")
	}
	if _, err := os.Stat(filepath.Join(o.State, o.Profile+".admin")); !os.IsNotExist(err) {
		t.Fatal("admin endpoint retained")
	}
	if got, err := security.ServiceToken(); err != nil || got != token {
		t.Fatal("local token replaced")
	}
}

func TestOccupiedHubDegradesWithoutAdoption(t *testing.T) {
	args := fixture(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args[len(args)-1] = "--headless-agents=agy"
	o, _, err := devicelink.Parse(append(args, "--bin", exe, "--dir", os.Getenv("HOME")+"/work", "--hub-port", strings.Split(listener.Addr().String(), ":")[1]), "", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := settings(o)
	if err != nil {
		t.Fatal(err)
	}
	r, err := devicelink.Start(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.BridgeReady()
	s := &service{link: r, opts: o, bins: make(map[string]string)}
	s.routes(cfg, security.GenerateToken())
	defer s.hub.Stop()
	if err := s.hub.Start(); err == nil || s.hub.IsRunning() || s.status().Health != "degraded" || !s.status().PeerReady {
		t.Fatal("occupied hub adopted or Link lost")
	}
}
