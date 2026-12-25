package devicelink

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"

	"gemini-server/pkg/buildinfo"
	"github.com/google/uuid"
)

// Bound can indicate a reservation alone. PeerReady requires an active TLS identity.
type Status struct {
	Address    string `json:"address,omitempty"`
	Fallback   bool   `json:"fallback,omitempty"`
	Version    string `json:"version"`
	Mode       Mode   `json:"mode"`
	Generation string `json:"generation,omitempty"`
	Ready      bool   `json:"ready"`
	Bound      bool   `json:"bound"`
	PeerReady  bool   `json:"peerReady"`
	Error      string `json:"error,omitempty"`
}

func Report(mode Mode) Status { return Status{Version: buildinfo.Version(), Mode: mode} }

type Runtime struct {
	services     serviceRegistry
	ctx          context.Context
	cancel       context.CancelFunc
	lock         *os.File
	identityLock *os.File
	operatorMu   sync.Mutex // serialize local trust edits with credential renewal
	owner        io.ReadWriteCloser
	opts         Options
	promote      chan struct{}
	workers      sync.WaitGroup
	once         sync.Once
	mu           sync.Mutex
	status       Status
	net          *network
	udp          net.PacketConn
}

// Start is called only for explicit managed launches. The app supplies one stable,
// installation-private state root across all execution environments.
func Start(parent context.Context, o Options) (*Runtime, error) {
	if !o.valid() || o.Report {
		return nil, errOptions
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.State, 0700); err != nil {
		return nil, errors.New("Link state unavailable")
	}
	lock, err := acquire(o)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	r := &Runtime{ctx: ctx, cancel: cancel, opts: o, lock: lock, promote: make(chan struct{}), status: Report(o.Mode)}
	r.status.Generation = uuid.NewString()
	r.services.install(o.Mode, nil, nil)
	r.status.Ready = o.Mode == LinkOnly
	if o.Mode == Headless {
		if o.Identity != "" {
			err = r.startOperator()
		} else {
			err = r.enable()
		}
	} else if o.IPC {
		r.owner, err = parentPipes()
	} else {
		r.owner, err = dialOwner(ctx, o)
	}
	if err != nil {
		r.Close()
		return nil, errors.New("Link endpoint unavailable")
	}
	r.workers.Go(func() {
		<-ctx.Done()
		if r.owner != nil {
			r.owner.Close()
		}
		r.disable()
	})
	if r.owner != nil {
		if o.IPC {
			r.workers.Go(r.serveIPC)
		} else {
			r.workers.Go(r.control)
		}
	}
	return r, nil
}

// Drain cancels work but retains the lease until the bridge finishes shutdown.
func (r *Runtime) Drain() { r.cancel() }

func (r *Runtime) Context() context.Context { return r.ctx }

func (r *Runtime) Done() <-chan struct{} { return r.ctx.Done() }

// AwaitFull blocks only the lightweight role. Promotion retains the lock, generation,
// private connection and any existing Link socket.
func (r *Runtime) AwaitFull() bool {
	if r.opts.Mode == LinkOnly {
		select {
		case <-r.ctx.Done():
			return false
		case <-r.promote:
		}
	}
	return r.ctx.Err() == nil
}

func (r *Runtime) BridgeReady() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Ready = r.ctx.Err() == nil
}

func (r *Runtime) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.status
	s.Bound = r.udp != nil
	if s.Bound {
		s.Address = r.udp.LocalAddr().String()
	}
	if r.net != nil {
		s.PeerReady = r.net.ready()
		s.Fallback = r.net.tcp != nil
	}
	if r.ctx.Err() != nil {
		s.Ready = false
	}
	return s
}

func (r *Runtime) enable() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.udp != nil {
		return nil
	}
	var lc net.ListenConfig
	socket, err := lc.ListenPacket(r.ctx, "udp", r.opts.Bind.String())
	if err != nil {
		return err
	}
	r.udp = socket
	return nil
}

func (r *Runtime) disable() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopNetwork()
}

func (r *Runtime) stopNetwork() {
	if r.net != nil {
		r.net.close()
		r.net = nil
	}
	if r.udp != nil {
		r.udp.Close()
		r.udp = nil
	}
}

// Lifecycle only. The owning parent gets no agent routes, file access or forwarding.
func (r *Runtime) control() {
	defer r.cancel()
	out := json.NewEncoder(r.owner)
	if out.Encode(r.Status()) != nil {
		return
	}
	in := bufio.NewScanner(r.owner)
	in.Buffer(make([]byte, 64), 64)
	for in.Scan() && r.ctx.Err() == nil {
		problem := ""
		switch in.Text() {
		case "status":
		case "enable":
			if r.enable() != nil {
				problem = "bind_failed"
			}
		case "disable":
			r.disable()
		case "promote":
			r.promoteFull()
		case "stop":
			return
		default:
			problem = "unsupported"
		}
		status := r.Status()
		status.Error = problem
		if out.Encode(status) != nil {
			return
		}
	}
}

func (r *Runtime) Close() {
	r.once.Do(func() {
		r.cancel()
		r.workers.Wait()
		r.disable()
		if r.identityLock != nil {
			r.identityLock.Close()
		}
		// Hold the kernel lock through all worker and listener teardown.
		r.lock.Close()
	})
}

func (r *Runtime) promoteFull() {
	r.mu.Lock()
	if r.status.Mode == LinkOnly {
		r.status.Mode = Full
		r.status.Ready = false
		close(r.promote)
	}
	r.mu.Unlock()
}
