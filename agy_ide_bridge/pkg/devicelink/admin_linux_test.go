//go:build linux && !android

package devicelink

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func serviceOptions(t *testing.T) Options {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("operator requires an unprivileged UID")
	}
	base, err := os.MkdirTemp("/tmp", "dl08-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	o := Options{Mode: Headless, Managed: true, Identity: filepath.Join(base, "keys"), State: filepath.Join(base, "state"), Profile: uuid.NewString(), Bind: endpoint(t), Agents: map[string]bool{}, Fallback: true}
	for _, dir := range []string{o.Identity, o.State} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := operatorKey(o.Identity, "create"); err != nil {
		t.Fatal(err)
	}
	return o
}

func serviceRuntime(t *testing.T, o Options) *Runtime {
	t.Helper()
	r, err := Start(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if err := r.ServeAdmin(func(w io.Writer) { fmt.Fprintln(w, "operator inspection") }); err != nil {
		t.Fatal(err)
	}
	r.BridgeReady()
	return r
}

type localConsole struct {
	net.Conn
	in *bufio.Scanner
	t  *testing.T
}

func operatorTTY(t *testing.T, o Options) *localConsole {
	t.Helper()
	c, err := net.DialTimeout("unix", adminPath(o.State, o.Profile), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(8 * time.Second))
	if !sameOperator(c.(*net.UnixConn)) {
		t.Fatal("owner")
	}
	a := &localConsole{c, bufio.NewScanner(c), t}
	a.line("operator inspection")
	a.line("Local device name:")
	a.send("Server")
	a.line("sessions,")
	a.line("Local Server")
	a.line("invite")
	a.line("allow-status")
	return a
}

func (a *localConsole) send(command string) {
	a.t.Helper()
	if _, err := fmt.Fprintln(a, command); err != nil {
		a.t.Fatal(err)
	}
}

func (a *localConsole) line(prefix string) string {
	a.t.Helper()
	if !a.in.Scan() || !strings.HasPrefix(a.in.Text(), prefix) {
		a.t.Fatal("missing operator response", prefix, a.in.Err())
	}
	return a.in.Text()
}

func (a *localConsole) enroll(d *device) string {
	a.t.Helper()
	d.now = time.Now
	a.send("invite")
	a.line("Private code")
	review := d.send(pairRequest{Action: "review", Token: a.line("ey")})
	a.send("review " + d.confirm(review, "accept"))
	a.line("Local")
	a.line("Remote")
	a.line("Requester")
	a.send("approve " + d.id)
	a.line("Private code")
	d.send(pairRequest{Action: "complete", Token: a.line("ey")})
	return review.Remote
}

func TestLiveOperatorEnrollmentRevocationAndRecovery(t *testing.T) {
	o := serviceOptions(t)
	r := serviceRuntime(t, o)
	n := r.currentNetwork()
	a := operatorTTY(t, o)
	d1, d2 := synthetic(t, "First"), synthetic(t, "Second")
	host := a.enroll(d1)
	first := endpointFor(t, d1, "127.0.0.1:0", true)
	second := endpointFor(t, d2, "127.0.0.1:0", true)
	c, err := first.dial(t.Context(), host, o.Bind)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.readStatus(t.Context()); err != errDenied {
		t.Fatal("implicit grant", err)
	}
	// A client can know the server key without being approved at the server.
	p, _ := d1.pins.read()
	p.Local = d2.id
	if err = d2.pins.save(p); err != nil {
		t.Fatal(err)
	}
	if _, err = second.dial(t.Context(), host, o.Bind); err == nil {
		t.Fatal("uninvited peer")
	}
	d2.send(pairRequest{Action: "forget", Peer: host})
	a.enroll(d2)
	other, err := second.dial(t.Context(), host, o.Bind)
	if err != nil {
		t.Fatal(err)
	}
	a.send("sessions")
	a.line("Active sessions 2")
	a.line("")
	a.line("")
	a.send("allow-status " + d1.id)
	a.line("OK")
	if _, _, err = c.readStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err = other.readStatus(t.Context()); err != errDenied {
		t.Fatal("cross-peer grant")
	}
	a.send("deny-status " + d1.id)
	a.line("OK")
	if _, _, err = c.readStatus(t.Context()); err != errDenied {
		t.Fatal("live grant retained")
	}
	a.send("allow-status " + d1.id)
	a.line("OK")
	a.send("revoke " + d1.id)
	a.line("OK")
	a.line("")
	a.line("")
	waitFor(t, func() bool { return n.lookup(d1.id) == nil })
	probe(t, other, control)
	c.cancel()
	waitFor(t, func() bool { return first.lookup(host) == nil })
	if _, err = first.dial(t.Context(), host, o.Bind); err == nil {
		t.Fatal("revoked resume")
	}
	a.send("offline")
	a.line("Link offline")
	if r.Status().Bound || !r.Status().Ready || n.lookup(d2.id) != nil {
		t.Fatal("offline lifetime")
	}
	r.Close()
	if bad, err := Start(t.Context(), o); err == nil {
		bad.Close()
		t.Fatal("supervisor bypassed hold")
	}
	var out bytes.Buffer
	if err := runConsole(o, o.Identity, strings.NewReader("load\nServer\npermissions\nenable-link\nquit\n"), &out); err != nil || !strings.Contains(out.String(), "grants 0") {
		t.Fatal("offline recovery", err)
	}
	r = serviceRuntime(t, o)
	if r.currentNetwork().pins.local != host {
		t.Fatal("identity changed")
	}
	if _, err := first.dial(t.Context(), host, o.Bind); err == nil {
		t.Fatal("revoked after restart")
	}
	other.cancel()
	waitFor(t, func() bool { return second.lookup(host) == nil })
	if _, err := second.dial(t.Context(), host, o.Bind); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if _, err := operatorKey(o.Identity, "RESET"); err != nil {
		t.Fatal(err)
	}
	r = serviceRuntime(t, o)
	roster, err := r.currentNetwork().pins.read()
	if err != nil || len(roster.Peers) != 0 || roster.Local == host {
		t.Fatal("rotation retained trust")
	}
}

func TestOperatorStorageFailureDrainsListener(t *testing.T) {
	o := serviceOptions(t)
	r := serviceRuntime(t, o)
	a := operatorTTY(t, o)
	d := synthetic(t, "First")
	a.enroll(d)
	a.send("allow-status " + d.id)
	a.line("OK")
	// Replacing the policy now fails. The in-memory denial alone cannot
	// authorize a successful acknowledgement or a subsequent restart.
	path := r.currentNetwork().policy.path()
	if os.Rename(path, path+".prior") != nil || os.Mkdir(path, 0700) != nil {
		t.Fatal("fixture")
	}
	a.send("deny-status " + d.id)
	a.line("Command unconfirmed")
	if r.Status().Bound {
		t.Fatal("listener survived storage failure")
	}
	if _, err := os.Stat(holdPath(o)); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorListenerFailureAndStalledConsole(t *testing.T) {
	o := serviceOptions(t)
	r := serviceRuntime(t, o)
	operatorTTY(t, o)
	r.currentNetwork().tcp.Close()
	select {
	case <-r.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("silent listener loss")
	}
	r.Close()
	if _, err := os.Lstat(adminPath(o.State, o.Profile)); !os.IsNotExist(err) {
		t.Fatal("stale socket")
	}
}

// Drop QUIC on the client while leaving the real headless listeners intact.
type silentPackets struct{ net.PacketConn }

func (silentPackets) WriteTo(b []byte, _ net.Addr) (int, error) { return len(b), nil }

func TestOperatorFallbackWithSilentUDP(t *testing.T) {
	o := serviceOptions(t)
	serviceRuntime(t, o)
	a := operatorTTY(t, o)
	client := synthetic(t, "Requester")
	host := a.enroll(client)
	cert := endpointFor(t, client, "127.0.0.1:0", false).cert
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	n, err := listen(t.Context(), silentPackets{socket}, cert, client.pins, true, false, new(serviceRegistry))
	if err != nil {
		t.Fatal(err)
	}
	defer n.close()
	s, err := n.dial(t.Context(), host, o.Bind)
	if err != nil || s.path() != "tls-tcp" || s.minor != 1 {
		t.Fatal("fallback", err)
	}
	if _, _, err = s.readStatus(t.Context()); err != errDenied {
		t.Fatal("implicit diagnostic")
	}
	a.send("allow-status " + client.id)
	a.line("OK")
	if _, _, err = s.readStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorRejectsExposedOrLinkedStorage(t *testing.T) {
	o := serviceOptions(t)
	r := serviceRuntime(t, o)
	a := operatorTTY(t, o)
	a.enroll(synthetic(t, "Client"))
	path := r.currentNetwork().pins.path
	r.Close()
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if bad, err := Start(t.Context(), o); err == nil {
		bad.Close()
		t.Fatal("readable roster")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(o.Identity, "installation.p256"), filepath.Join(o.State, "copy")); err != nil {
		t.Fatal(err)
	}
	if bad, err := Start(t.Context(), o); err == nil {
		bad.Close()
		t.Fatal("linked operator key")
	}
}

func TestLiveServiceScopes(t *testing.T) {
	o := serviceOptions(t)
	o.Server.Roots = []WorkspaceRoot{{Path: projectFixture(t)}}
	r := serviceRuntime(t, o)
	r.RegisterServices(nil, nil)
	a := operatorTTY(t, o)
	d := synthetic(t, "Reader")
	host := a.enroll(d)
	c, err := endpointFor(t, d, "127.0.0.1:0", false).dial(t.Context(), host, o.Bind)
	if err != nil {
		t.Fatal(err)
	}
	q := newRead(projects, 1)
	callService(t, c, q, denied)
	a.send("services")
	a.line("Local services 3")
	a.line("device.metadata 0")
	a.line("project.list 1")
	a.line("project.watch 1")
	a.send("allow-service " + d.id + " project.list 1")
	a.line("OK")
	a.send("allow-status " + d.id)
	a.line("OK")
	a.send("deny-status " + d.id)
	a.line("OK")
	if rows := callService(t, c, resolveService(t, c, q), ok); len(rows) != 37 {
		t.Fatal("list")
	}
	callService(t, c, newRead(subscribeProjects, 1), denied)
	a.send("deny-service " + d.id + " project.list 1")
	a.line("OK")
	callService(t, c, q, denied)
}
