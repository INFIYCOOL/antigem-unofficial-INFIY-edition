//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gemini-server/pkg/devicelink"
	"github.com/google/uuid"
)

// Exercise the real branch in the test process. No bridge subprocess or agent is launched.
func TestLightweightStopsBeforeFullInitialization(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BIND", "0.0.0.0")
	state, err := os.MkdirTemp("/tmp", "link-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(state)
	id := uuid.NewString()
	owner, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(state, id+".sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	owner.SetDeadline(time.Now().Add(5 * time.Second))
	options, args, err := devicelink.Parse([]string{"--link-only", "--link-state", state, "--link-profile", id, "--link-bind", "127.0.0.1:43210"}, os.Getenv("BIND"), "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- run(options, args) }()
	c, err := owner.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	var status devicelink.Status
	if err = json.NewDecoder(c).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if status.Mode != devicelink.LinkOnly || status.Bound || !status.Ready {
		t.Fatal(status)
	}
	fmt.Fprintln(c, "stop")
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lightweight owner did not exit")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("unexpected token, logs or agent state", err)
	}
}
