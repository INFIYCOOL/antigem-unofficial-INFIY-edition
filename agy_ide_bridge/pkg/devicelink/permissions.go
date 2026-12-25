package devicelink

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"
)

type operation string

const (
	deviceMetadata    operation = "device.metadata"
	agentStatus       operation = "agent.status"
	projectList       operation = "project.list"
	projectWatch      operation = "project.watch"
	linkStatus        operation = "link.status"
	fileReceive       operation = "file.receive"
	fileList          operation = "file.list"
	fileRead          operation = "file.read"
	fileWrite         operation = "file.write"
	chatRead          operation = "chat.read"
	chatWrite         operation = "chat.write"
	chatApprove       operation = "chat.approve"
	terminalOpen      operation = "terminal.open"
	notificationRead  operation = "notification.read"
	notificationReply operation = "notification.reply"
	inputControl      operation = "input.control"
	screenView        operation = "screen.view"
	cameraCapture     operation = "camera.capture"
	micCapture        operation = "microphone.capture"
)

type capability struct {
	version                     byte
	scope, reason, prerequisite string
	sensitive                   bool
}

// Declaring scope does not enable a handler. Only a host adapter can bind a
// concrete resource and its live ownership and OS permission check.
var capabilities = map[operation]capability{
	deviceMetadata:    {1, "device", "Read bridge version, operating system and runtime role", "none", false},
	agentStatus:       {1, "agent", "Check whether this agent is running", "local manager", false},
	projectList:       {1, "root", "List project names in this root", "directory access", false},
	projectWatch:      {1, "root", "Subscribe to project names in this root", "directory access", false},
	linkStatus:        {1, "connection", "Read connection age and TLS resume status", "none", false},
	fileReceive:       {1, "inbox", "Receive a file in this inbox", "inbox write access", false},
	fileList:          {1, "root", "List this folder", "folder access", false},
	fileRead:          {1, "file", "Read this file", "file read access", false},
	fileWrite:         {1, "root", "Create a file in this folder", "folder write access", false},
	chatRead:          {1, "conversation", "Read this conversation", "account access", false},
	chatWrite:         {1, "conversation", "Prompt this agent with its current tool access", "agent sandbox", true},
	chatApprove:       {1, "decision", "Decide this tool request", "agent policy", true},
	terminalOpen:      {1, "workspace", "Open a terminal in this workspace", "shell access", true},
	notificationRead:  {1, "application", "Read notifications from this app", "notification access", true},
	notificationReply: {1, "notification", "Reply to this notification", "live reply action", true},
	inputControl:      {1, "display", "Control keyboard and pointer", "foreground input access", true},
	screenView:        {1, "surface", "View this screen", "screen capture consent", true},
	cameraCapture:     {1, "camera", "Use this camera", "camera consent", true},
	micCapture:        {1, "microphone", "Use this microphone", "microphone consent", true},
}

var errDenied = errors.New("permission_denied")

type actor struct {
	Kind, ID string
}

var deviceActor = actor{"device", "peer"}

type target struct {
	Operation operation
	Version   byte
	Actor     actor
	Resource  string
}

// Never decode a target from a peer frame. Actor IDs and resource handles
// come from the local handler. Display names and paths are not handles.
type binding struct {
	target
	current func() bool
}

func (b binding) valid() bool {
	c, known := capabilities[b.Operation]
	if !known || b.Version != c.version || b.current == nil || !b.current() {
		return false
	}
	if b.Operation == linkStatus {
		return b.Actor == deviceActor && b.Resource == "connection"
	}
	if !opaque(b.Resource) {
		return false
	}
	switch b.Operation {
	case deviceMetadata, agentStatus, projectList, projectWatch:
		return b.Actor == deviceActor
	}
	switch b.Actor.Kind {
	case "human":
		return b.Actor.ID == "local"
	case "tool", "rule":
		return opaque(b.Actor.ID)
	}
	return false
}

func statusBinding() binding {
	return binding{target{linkStatus, 1, deviceActor, "connection"}, func() bool { return true }}
}

type permission struct {
	ID, Peer, Revision, Choice string
	target
	Until int64
}

type event struct {
	At        int64
	Operation operation
	Outcome   string
}

type review struct {
	shared bool
	permission
	session *session
	binding binding
}

type grant struct {
	handle [32]byte
	watch  *projectSubscription
	shared bool
	permission
	session *session // nil only for a persisted policy, rechecked on every open
	binding binding
	timer   *time.Timer
	work    *lease
}

type hostPolicy struct {
	mu                sync.Mutex
	pins              pinStore
	operator, visible bool
	epoch             uint64
	disabled          map[operation]bool
	grants            map[string]*grant
	pending           *review
	audit             []event
	held              map[*lease]struct{}
	receipts          map[receiptKey]receipt
}

func (p *hostPolicy) record(op operation, outcome string) {
	if len(p.audit) == 32 {
		p.audit = p.audit[1:]
	}
	p.audit = append(p.audit, event{time.Now().Unix(), op, outcome})
}

func (p *hostPolicy) connected(s *session) bool {
	return s != nil && s.owner.policy == p && s.owner.pins == p.pins && s.owner.lookup(s.peer.ID) == s && s.validate() == nil
}

func (p *hostPolicy) review(s *session, b binding) (permission, error) {
	return p.reviewAccess(s, b, false)
}

// Only a local handler can opt in, independently for each observer.
func (p *hostPolicy) reviewAccess(s *session, b binding, shared bool) (permission, error) {
	if shared && !observable(b.Operation) {
		return permission{}, errDenied
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.operator || !p.visible || p.disabled[b.Operation] || !p.connected(s) || !b.valid() {
		return permission{}, errDenied
	}
	r := permission{ID: nonce(), Peer: s.peer.ID, Revision: s.peer.Revision, target: b.target,
		Until: min(time.Now().Unix()+60, s.expires.Unix())}
	p.pending = &review{shared, r, s, b}
	return r, nil
}

func (p *hostPolicy) decide(id, choice string, until int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.pending
	if r == nil || r.ID != id {
		return errDenied
	}
	p.pending = nil
	if choice == "deny" {
		p.record(r.Operation, "denied")
		return nil
	}
	return p.issueLocked(r, choice, until)
}

func (p *hostPolicy) issueLocked(r *review, choice string, until int64) error {
	now := time.Now().Unix()
	if now >= r.Until || (!p.visible && !p.operator) || p.disabled[r.Operation] || !p.connected(r.session) || !r.binding.valid() {
		return errDenied
	}
	if (capabilities[r.Operation].sensitive || r.Actor.Kind == "tool" || r.Actor.Kind == "rule") && choice != "once" {
		return errDenied
	}
	if len(p.grants) >= 16 {
		return errBusy
	}
	for _, g := range p.grants {
		if g.Peer == r.Peer && g.target == r.target {
			return errBusy
		}
	}
	g := &grant{permission: r.permission, session: r.session, binding: r.binding, shared: r.shared}
	rand.Read(g.handle[:])
	g.ID, g.Choice, g.Until = nonce(), choice, r.session.expires.Unix()
	switch choice {
	case "once":
		if r.Operation == projectWatch {
			return errDenied
		}
		g.Until = min(now+60, g.Until)
	case "session":
	case "timed":
		if until <= now || until > now+86400 {
			return errDenied
		}
		g.Until = min(until, g.Until)
	case "persistent":
		if r.Operation != linkStatus || r.session.peer.Guest != 0 {
			return errDenied
		}
		g.Until, g.session = 0, nil
	default:
		return errDenied
	}
	p.grants[g.ID] = g
	if g.session == nil {
		if err := p.save(); err != nil {
			delete(p.grants, g.ID)
			return err
		}
	} else {
		g.timer = time.AfterFunc(time.Until(time.Unix(g.Until, 0)), func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.grants[g.ID] == g {
				p.remove(g, "expired")
			}
		})
	}
	p.record(g.Operation, "approved")
	return nil
}

// All stops are local. Cancellation wakes blocked handlers even when the
// remote lane is stalled. A handler must release its resources on Done.
func (p *hostPolicy) remove(g *grant, outcome string) {
	delete(p.grants, g.ID)
	g.watch = nil
	if g.timer != nil {
		g.timer.Stop()
	}
	if g.work != nil {
		g.work.cancel()
	}
	p.record(g.Operation, outcome)
}

func (p *hostPolicy) revoke(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.grants[id]
	if g == nil {
		return errDenied
	}
	p.remove(g, "revoked")
	if g.session == nil {
		return p.save()
	}
	return nil
}

func (p *hostPolicy) disable(op operation) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := capabilities[op]; !ok {
		return errDenied
	}
	p.disabled[op] = true
	if p.pending != nil && p.pending.Operation == op {
		p.pending = nil
	}
	for _, g := range p.grants {
		if g.Operation == op {
			p.remove(g, "disabled")
		}
	}
	if op == linkStatus {
		return p.save()
	}
	return nil
}

func (p *hostPolicy) foreground(visible bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.operator {
		return
	}
	p.visible = visible
	p.epoch++
	if visible {
		return
	}
	p.pending = nil
	for _, g := range p.grants {
		if g.session != nil {
			p.remove(g, "stopped")
		} else if g.work != nil {
			g.work.cancel()
		}
	}
}

func (p *hostPolicy) retire(s *session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending != nil && p.pending.session == s {
		p.pending = nil
	}
	for _, g := range p.grants {
		if g.session == s {
			p.remove(g, "disconnected")
		} else if g.work != nil && g.work.session == s {
			g.work.cancel()
		}
	}
}

func (p *hostPolicy) invalidate(peer string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending != nil && p.pending.Peer == peer {
		p.pending = nil
	}
	persist := false
	for _, g := range p.grants {
		if g.Peer == peer {
			persist = persist || g.session == nil
			p.remove(g, "revoked")
		}
	}
	if persist {
		return p.save()
	}
	return nil
}

func (p *hostPolicy) allowed(g *grant, s *session, t target) bool {
	return s != nil && g != nil && g.target == t && !p.disabled[t.Operation] && (p.visible || p.operator) &&
		g.Peer == s.peer.ID && g.Revision == s.peer.Revision &&
		(g.session == s || g.session == nil && s.peer.Guest == 0 && g.Choice == "persistent") &&
		(g.Until == 0 || time.Now().Unix() < g.Until) && p.connected(s) && g.binding.valid()
}

type lease struct {
	context.Context
	cancel  context.CancelFunc
	session *session
	grant   *grant
}

func (p *hostPolicy) openLocked(s *session, t target) (*lease, error) {
	for _, g := range p.grants {
		if g.work != nil || !p.allowed(g, s, t) {
			continue
		}
		if p.contended(g) {
			return nil, errBusy
		}
		ctx, cancel := context.WithCancel(context.WithValue(s.ctx, inboundWork{}, true))
		l := &lease{ctx, cancel, s, g}
		if p.held == nil {
			p.held = make(map[*lease]struct{})
		}
		p.held[l] = struct{}{}
		g.work = l
		p.record(g.Operation, "opened")
		return l, nil
	}
	if _, ok := capabilities[t.Operation]; ok {
		p.record(t.Operation, "denied")
	}
	return nil, errDenied
}

// Serialize the last authority check and a short local effect with revoke.
// No waiting for a network, OS prompt or user under the policy lock.
func (l *lease) apply(effect func() error) error {
	p, g := l.session.owner.policy, l.grant
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.Err() != nil || g.work != l || p.grants[g.ID] != g || !p.allowed(g, l.session, g.target) {
		l.cancel()
		return errDenied
	}
	return effect()
}

func (l *lease) close() {
	p, g := l.session.owner.policy, l.grant
	p.mu.Lock()
	defer p.mu.Unlock()
	l.cancel()
	delete(p.held, l)
	if g.work != l {
		return
	}
	g.work = nil
	if p.grants[g.ID] != g {
		return
	}
	if g.Choice == "once" {
		p.remove(g, "consumed")
	} else {
		p.record(g.Operation, "closed")
	}
}
