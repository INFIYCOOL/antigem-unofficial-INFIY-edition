package devicelink

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func endpoint(t *testing.T) netip.AddrPort {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	return socket.LocalAddr().(*net.UDPAddr).AddrPort()
}

func args(t *testing.T) []string {
	t.Helper()
	return []string{"--link-state", filepath.Join(t.TempDir(), "link"), "--link-profile", uuid.NewString(), "--link-bind", endpoint(t).String()}
}

func TestLegacyFlagsAndModeReport(t *testing.T) {
	flags := []string{"-f", "--no-hub", "--bind", "0.0.0.0", "--token=example"}
	o, remaining, err := Parse(flags, "", "")
	if err != nil || o.Managed || o.Report || o.Mode != Full || !reflect.DeepEqual(flags, remaining) {
		t.Fatal("legacy command changed")
	}
	o, _, err = Parse([]string{"--mode-json"}, "", "")
	if err != nil || !o.Report || Report(o.Mode).Version == "" || Report(o.Mode).Ready {
		t.Fatal("bad version/mode")
	}
}

func TestInvalidCombinationsAreSideEffectFree(t *testing.T) {
	base := args(t)
	for _, flags := range [][]string{
		{}, {"--headless"}, {"--headless", "--headless-agents=unknown"}, {"--headless", "--headless-agents=none", "--no-hub"},
		{"--link-only", "--headless"}, {"--link-only", "--no-hub"}, {"--link-only", "--link-profile", "../other"},
		{"--link-only", "--link-only"}, {"--link-managed", "--show-token"}, {"--link-managed", "--unpatch"},
		{"--link-managed", "--port=0"}, {"--link-managed", "--bind=::"}, {"--link-managed", "--bind", "example.invalid"},
		{"--link-only", "--link-bind=0.0.0.0:4000"}, {"--link-managed", "--token", "test"},
	} {
		if _, _, err := Parse(append(base, flags...), "", ""); err == nil {
			t.Errorf("accepted %v", flags)
		}
	}
	if _, _, err := Parse(append(base, "--link-managed"), "0.0.0.0", ""); err == nil {
		t.Error("inherited wildcard")
	}
	for i, value := range map[int]string{1: "relative", 3: "not-a-profile", 5: "0.0.0.0:4444"} {
		bad := append([]string{}, base...)
		bad[i] = value
		if _, _, err := Parse(append(bad, "--link-only"), "", ""); err == nil {
			t.Errorf("accepted %s", value)
		}
	}
	if _, err := os.Stat(base[1]); !os.IsNotExist(err) {
		t.Error("validation created state")
	}
}

func TestHeadlessRequiresExplicitAgentsAndPrivateBridge(t *testing.T) {
	o, rest, err := Parse(append(args(t), "--headless", "--headless-agents=codex,dsh", "--bind", "::1", "--port=4321"), "0.0.0.0", "")
	if err != nil || o.Mode != Headless || !o.Agents["codex"] || !o.Agents["dsh"] || o.Agents["agy"] || len(rest) != 3 {
		t.Fatal("wrong headless config", err)
	}
}

func TestHeadlessLeaseCancellationAndRebind(t *testing.T) {
	o, _, err := Parse(append(args(t), "--headless", "--headless-agents=none"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.BridgeReady()
	s := r.Status()
	if !s.Bound || !s.Ready || s.PeerReady || s.Generation == "" {
		t.Fatal(s)
	}
	second := o
	second.Bind = endpoint(t)
	if other, err := Start(ctx, second); err == nil {
		other.Close()
		t.Fatal("competing owner")
	}
	second.Profile = uuid.NewString()
	other, err := Start(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	cancel()
	select {
	case <-r.Done():
	case <-time.After(time.Second):
		t.Fatal("cancellation")
	}
	r.Close()
	if r.Status().Ready || r.Status().Bound {
		t.Fatal("listener still active")
	}
	next, err := Start(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if next.Status().Generation == s.Generation {
		t.Fatal("generation reused")
	}
}

func TestFailedBindReleasesOwnership(t *testing.T) {
	o, _, err := Parse(append(args(t), "--headless", "--headless-agents=none"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := net.ListenPacket("udp", o.Bind.String())
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	if r, err := Start(t.Context(), o); err == nil {
		r.Close()
		t.Fatal("busy endpoint accepted")
	}
	blocker.Close()
	r, err := Start(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}
