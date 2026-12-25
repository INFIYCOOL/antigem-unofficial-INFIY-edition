//go:build !windows

package devicelink

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func localOwner(t *testing.T, role string) (*Runtime, net.Conn) {
	t.Helper()
	o, _, err := Parse(append(args(t), role), "", "")
	if err != nil {
		t.Fatal(err)
	}
	// Short path for Darwin's sockaddr_un.
	o.State, err = os.MkdirTemp("/tmp", "dl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(o.State) })
	l, err := net.Listen("unix", filepath.Join(o.State, o.Profile+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	r, err := Start(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return r, c
}

func TestLightweightPromotionKeepsGenerationAndListener(t *testing.T) {
	r, c := localOwner(t, "--link-only")
	decoder := json.NewDecoder(c)
	command := func(text string) Status {
		t.Helper()
		if text != "" {
			if _, err := fmt.Fprintln(c, text); err != nil {
				t.Fatal(err)
			}
		}
		var s Status
		if err := decoder.Decode(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := command("")
	if first.Mode != LinkOnly || !first.Ready || first.Bound || first.PeerReady {
		t.Fatal(first)
	}
	if s := command("enable"); !s.Bound || s.PeerReady {
		t.Fatal(s)
	}
	if s := command("promote"); s.Mode != Full || s.Ready || !s.Bound || s.Generation != first.Generation {
		t.Fatal(s)
	}
	if !r.AwaitFull() {
		t.Fatal("promotion lost")
	}
	r.BridgeReady()
	if s := command("promote"); !s.Ready || !s.Bound || s.Generation != first.Generation {
		t.Fatal(s)
	}
	if s := command("disable"); s.Bound {
		t.Fatal(s)
	}
	fmt.Fprintln(c, "stop")
	select {
	case <-r.Done():
	case <-time.After(time.Second):
		t.Fatal("stop ignored")
	}
}

func TestManagedFullStartsOffAndOwnerLossCancels(t *testing.T) {
	r, c := localOwner(t, "--link-managed")
	if !r.AwaitFull() || r.Status().Bound {
		t.Fatal("unexpected activation")
	}
	r.BridgeReady()
	in := json.NewDecoder(c)
	var s Status
	if err := in.Decode(&s); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"unknown", "enable"} {
		fmt.Fprintln(c, command)
		var state Status
		if err := in.Decode(&state); err != nil {
			t.Fatal(err)
		}
		if state.Bound != (command == "enable") || (state.Error != "") != (command == "unknown") {
			t.Fatal(state)
		}
	}
	c.Close()
	select {
	case <-r.Done():
	case <-time.After(time.Second):
		t.Fatal("orphaned control")
	}
	r.Close()
	if r.Status().Bound {
		t.Fatal("socket leaked")
	}
}

func TestRejectSharedDirectoryAndMissingOwner(t *testing.T) {
	o, _, err := Parse(append(args(t), "--link-only"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(o.State, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(o.State, 0755); err != nil {
		t.Fatal(err)
	}
	if lock, err := acquire(o); err == nil {
		lock.Close()
		t.Fatal("shared directory")
	}
	if err = os.Chmod(o.State, 0700); err != nil {
		t.Fatal(err)
	}
	if r, err := Start(t.Context(), o); err == nil {
		r.Close()
		t.Fatal("missing owner")
	}
}
