package devicelink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"gemini-server/pkg/buildinfo"
	"github.com/google/uuid"
)

type client struct {
	t *testing.T
	net.Conn
	key     []byte
	header  []byte
	runtime *Runtime
}

func newClient(t *testing.T) *client {
	t.Helper()
	o, _, err := Parse(append(args(t), "--link-only", "--link-ipc"), "", "")
	if err != nil || !o.IPC {
		t.Fatal("options", err)
	}
	o.Profile = uuid.UUID(bytes.Repeat([]byte{2}, 16)).String()
	parent, child := net.Pipe()
	parent.SetDeadline(time.Now().Add(4 * time.Second))
	ctx, cancel := context.WithCancel(t.Context())
	r := &Runtime{ctx: ctx, cancel: cancel, opts: o, owner: child, promote: make(chan struct{}), status: Status{Mode: LinkOnly, Ready: true, Generation: uuid.UUID(bytes.Repeat([]byte{1}, 16)).String()}}
	r.workers.Go(func() { defer child.Close(); r.serveIPC() })
	t.Cleanup(func() { parent.Close(); cancel(); r.workers.Wait(); r.disable() })
	boot := make([]byte, 72)
	for i := 0; i < 64; i++ {
		boot[i] = byte(i)
	}
	boot[71] = 7
	if _, err := parent.Write(boot); err != nil {
		t.Fatal(err)
	}
	c := &client{t, parent, boot[:32], nil, r}
	c.header = c.event(ok)[:headerSize]
	return c
}

func (c *client) event(code byte) []byte {
	c.t.Helper()
	var n uint32
	if binary.Read(c, binary.BigEndian, &n) != nil || (n != 85 && n != 117) {
		c.t.Fatal("bad event size")
	}
	buf := make([]byte, n+32)
	if _, err := io.ReadFull(c, buf); err != nil {
		c.t.Fatal(err)
	}
	if !bytes.Equal(tag(c.key, 1, buf[:n]), buf[n:]) || buf[83] != code {
		c.t.Fatal("unexpected response", buf[83])
	}
	return buf[:n]
}

func (c *client) send(cap, op byte, data []byte) {
	c.t.Helper()
	h := c.header
	binary.BigEndian.PutUint64(h[3:], binary.BigEndian.Uint64(h[3:])+1)
	h[1], h[2] = cap, op
	body := append(h[:headerSize:headerSize], data...)
	frame := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	frame = append(frame, body...)
	if _, err := c.Write(append(frame, tag(c.key, 0, body)...)); err != nil {
		c.t.Fatal(err)
	}
}

func TestIPCSharedV1(t *testing.T) {
	c := newClient(t)
	fixture, err := os.ReadFile("../../../app/src/test/resources/devicelink/link-v1.hex")
	if err != nil {
		t.Fatal(err)
	}
	frames := bytes.Fields(fixture)
	match := func(body []byte, i int) {
		got := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
		got = append(got, body...)
		got = append(got, tag(c.key, 1, body)...)
		if hex.EncodeToString(got) != string(frames[i]) {
			t.Fatal("fixture mismatch", i)
		}
	}
	match(append(c.header, 0, 1), 0)
	request, err := hex.DecodeString(string(frames[1]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Write(request); err != nil {
		t.Fatal(err)
	}
	match(c.event(ok), 2)
}

func TestIPCRejectBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
		code  byte
	}{
		{"version", 0, incompatible}, {"generation", 11, stale}, {"replay", 10, stale}, {"owner", 27, wrongOwner}, {"epoch", 66, stale}, {"profile", 67, wrongOwner},
		{"mac", -1, 0}, {"oversize", -2, 0}, {"truncated", -3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t)
			switch tc.index {
			case -3:
				c.Write([]byte{0, 0, 0, 83, 1})
				c.Close()
			case -2:
				c.Write([]byte{0xff, 0xff, 0xff, 0xff})
			case -1:
				c.key[0] ^= 1
				c.send(lifecycle, 2, nil)
			default:
				c.header[tc.index] ^= 1
				c.send(lifecycle, 2, nil)
				c.event(tc.code)
			}
			select {
			case <-c.runtime.Done():
			case <-time.After(time.Second):
				t.Fatal("invalid session retained")
			}
			if c.runtime.Status().Bound {
				t.Fatal("command executed")
			}
		})
	}
}

func TestIPCCapabilityAndCancellation(t *testing.T) {
	c := newClient(t)
	c.send(99, 2, nil)
	c.event(unsupported)
	c.send(lifecycle, 2, []byte{1})
	c.event(invalid)
	c.send(provider, 2, nil)
	c.event(denied)
	c.send(provider, 1, nil)
	c.event(ok)
	c.send(provider, 2, nil)
	c.event(ok)
	c.send(provider, 3, []byte("discard"))
	c.event(ok)
	c.send(provider, 5, nil)
	if c.event(ok)[84] != 17 {
		t.Fatal("consent retained")
	}
	c.send(provider, 3, []byte{1})
	c.event(denied)
	c.send(provider, 2, nil)
	c.event(ok)
	data := bytes.Repeat([]byte{0xff}, chunkLimit)
	c.send(provider, 3, data)
	c.event(ok)
	c.send(provider, 4, nil)
	digest := sha256.Sum256(data)
	if !bytes.Equal(c.event(ok)[85:], digest[:]) {
		t.Fatal("stream mismatch")
	}
	c.send(lifecycle, 2, nil)
	c.event(ok)
	c.send(lifecycle, 4, nil)
	c.event(ok)
	if !c.runtime.AwaitFull() || !c.runtime.Status().Bound {
		t.Fatal("promotion lost listener")
	}
	c.send(lifecycle, 3, nil)
	c.event(ok)
	c.send(lifecycle, 5, nil)
	c.event(ok)
	<-c.runtime.Done()
}

func TestIPCNoFallback(t *testing.T) {
	for _, flags := range [][]string{{"--link-managed"}, {"--headless", "--headless-agents=none"}, {"--link-only", "--link-ipc"}} {
		if _, _, err := Parse(append(append(args(t), "--link-ipc"), flags...), "", ""); err == nil {
			t.Fatal(flags)
		}
	}
}

// Exercise the OS descriptors and the real lifecycle without running main or launching an app.
func TestIPCInheritedPipes(t *testing.T) {
	if state := os.Getenv("DL02_TEST_STATE"); state != "" {
		opts, _, err := Parse([]string{"--link-only", "--link-ipc", "--link-profile", "02020202-0202-0202-0202-020202020202", "--link-state", state, "--link-bind", endpoint(t).String()}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		root := os.Getenv("DL09_TEST_ROOT")
		if root != "" {
			buildinfo.Override = "fixture"
		}
		r, err := Start(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if root != "" {
			r.services.install(Full, []WorkspaceRoot{{Path: root}}, map[Agent]func() bool{Codex: func() bool { return true }})
		}
		<-r.Done()
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIPCInheritedPipes$")
	cmd.Env = append(os.Environ(), "DL02_TEST_STATE="+t.TempDir()+"/owner")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	boot := make([]byte, 72)
	for i := range boot {
		boot[i] = byte(i)
	}
	if _, err = in.Write(boot); err != nil {
		t.Fatal(err)
	}
	hello := make([]byte, 4+85+32)
	if _, err = io.ReadFull(out, hello); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(hello[89:], tag(boot[:32], 1, hello[4:89])) || !bytes.Equal(hello[31:71], boot[32:]) {
		t.Fatal("invalid handshake")
	}
	in.Close()
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
