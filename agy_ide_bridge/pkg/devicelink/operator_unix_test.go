//go:build !windows && !android

package devicelink

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOperatorIdentityAndConsole(t *testing.T) {
	dir := t.TempDir()
	if _, err := operatorKey(dir, "load"); err == nil {
		t.Fatal("silent provisioning")
	}
	var out bytes.Buffer
	o := Options{Profile: "profile", State: t.TempDir()}
	if err := runConsole(o, dir, strings.NewReader("create\nHost\nlist\ninvite\ncancel\nquit\n"), &out); err != nil || !strings.Contains(out.String(), "Private code") {
		t.Fatal("operator flow")
	}
	a, err := operatorKey(dir, "load")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = operatorKey(dir, "create"); err == nil {
		t.Fatal("replaced existing identity")
	}
	b, err := operatorKey(dir, "RESET")
	if err != nil || a.Equal(b) {
		t.Fatal("reset failed")
	}
	path := filepath.Join(dir, "installation.p256")
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = operatorKey(dir, "load"); err == nil {
		t.Fatal("accepted exposed key")
	}
}

func TestOperatorListenerLifetime(t *testing.T) {
	o, _, err := Parse(append(args(t), "--headless", "--headless-agents=none", "--link-identity", t.TempDir(), "--link-tcp"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{o.State, o.Identity} {
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	o.State, _ = filepath.EvalSymlinks(o.State)
	o.Identity, _ = filepath.EvalSymlinks(o.Identity)
	if _, err = operatorKey(o.Identity, "create"); err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r := &Runtime{ctx: ctx, cancel: cancel, opts: o, lock: lock}
	defer r.Close()
	if err = r.serveOperator(); err != nil {
		t.Fatal(err)
	}
	if s := r.Status(); !s.PeerReady || !s.Fallback || s.Address != o.Bind.String() {
		t.Fatal(s)
	}
	if _, err = acquire(Options{State: o.Identity, Profile: "identity"}); err == nil {
		t.Fatal("operator key unlocked")
	}
	if _, err = r.operatorListener("wrong"); err != errChanged {
		t.Fatal(err)
	}
	r.Close()
	if r.Status().Bound {
		t.Fatal("listener retained")
	}
}

func TestOperatorDiagnosticPolicy(t *testing.T) {
	o := Options{Mode: Headless, Identity: t.TempDir(), State: t.TempDir(), Profile: "test", Bind: endpoint(t)}
	for _, dir := range []*string{&o.Identity, &o.State} {
		canonical, err := filepath.EvalSymlinks(*dir)
		if err != nil || os.Chmod(canonical, 0700) != nil {
			t.Fatal("private operator directory")
		}
		*dir = canonical
	}
	key, err := operatorKey(o.Identity, "create")
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	e, err := openEnrollment(o, hex.EncodeToString(pub), "Operator")
	if err != nil {
		t.Fatal(err)
	}
	e.now = func() time.Time { return time.Unix(10000, 0) }
	h := &device{e, t, key, pub, 10000}
	c := synthetic(t, "Client")
	pairDevices(t, h, c, 0)
	client := endpointFor(t, c, "127.0.0.1:0", false)
	change := func(command string) {
		var out bytes.Buffer
		if err := runConsole(o, o.Identity, strings.NewReader("load\nOperator\n"+command+" "+c.id+"\npermissions\nquit\n"), &out); err != nil || !strings.Contains(out.String(), "OK") {
			t.Fatal("operator command", err)
		}
	}
	for i := 0; i < 3; i++ {
		if i == 1 {
			change("allow-status")
		}
		if i == 2 {
			change("deny-status")
		}
		ctx, cancel := context.WithCancel(t.Context())
		r := &Runtime{ctx: ctx, cancel: cancel, opts: o}
		n, err := r.operatorListener("")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		conn, err := client.dial(ctx, h.id, n.bind)
		if err != nil {
			r.Close()
			t.Fatal(err)
		}
		if _, err = n.permissionCommand(pairRequest{Action: "foreground"}); err != errDenied {
			r.Close()
			t.Fatal("headless UI")
		}
		_, _, err = conn.readStatus(ctx)
		r.Close()
		if i == 1 && err != nil || i != 1 && err != errDenied {
			t.Fatal("policy", i, err)
		}
		// Closing a host cannot guarantee delivery of a final UDP packet.
		// Assert immediate local teardown, then retire the client independently.
		if n.lookup(c.id) != nil || n.ctx.Err() == nil {
			t.Fatal("operator session survived local stop")
		}
		conn.cancel()
		waitFor(t, func() bool { return client.lookup(h.id) == nil })
	}
}
