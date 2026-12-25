package devicelink

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
)

func opaque(id string) bool {
	if len(id) != 64 {
		return false
	}
	b, err := hex.DecodeString(id)
	return err == nil && hex.EncodeToString(b) == id
}

// The only durable authority in v1 is an explicit device-level diagnostic
// read. Never deserialize arbitrary operations, handlers or live leases.
type statusRule struct{ ID, Peer, Revision string }
type policyFile struct {
	Version        int
	Local, Profile string
	Operator       bool
	Rules          []statusRule
}

func (p *hostPolicy) path() string {
	if p.operator {
		return p.pins.path + ".operator"
	}
	return p.pins.path + ".permissions"
}

func loadPolicy(pins pinStore, operator bool) (*hostPolicy, error) {
	p := &hostPolicy{pins: pins, operator: operator, grants: make(map[string]*grant), disabled: make(map[operation]bool)}
	info, err := os.Lstat(p.path())
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return nil, errStorage
	}
	f, err := os.Open(p.path())
	if err != nil {
		return nil, errStorage
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	var d policyFile
	if err != nil || len(b) > 8192 || json.Unmarshal(b, &d) != nil || d.Version != 1 || d.Local != pins.local ||
		d.Profile != pins.profile || d.Operator != operator || len(d.Rules) > 16 {
		return nil, errStorage
	}
	canonical, _ := json.Marshal(d)
	if !bytes.Equal(b, canonical) {
		return nil, errStorage
	}
	roster, err := pins.read()
	if err != nil {
		return nil, err
	}
	last := ""
	for _, r := range d.Rules {
		if !opaque(r.ID) || !opaque(r.Peer) || !opaque(r.Revision) || r.Peer <= last || p.grants[r.ID] != nil {
			return nil, errStorage
		}
		last = r.Peer
		pin := roster.Peers[r.Peer]
		if pin.State == "active" && pin.Guest == 0 && pin.Revision == r.Revision {
			p.addRule(r)
		}
	}
	return p, nil
}

func (p *hostPolicy) addRule(r statusRule) {
	b := statusBinding()
	p.grants[r.ID] = &grant{permission: permission{r.ID, r.Peer, r.Revision, "persistent", b.target, 0}, binding: b}
}

func (p *hostPolicy) save() error {
	d := policyFile{Version: 1, Local: p.pins.local, Profile: p.pins.profile, Operator: p.operator}
	for _, g := range p.grants {
		if g.session == nil {
			if g.target != statusBinding().target || g.Choice != "persistent" || g.Until != 0 {
				return errStorage
			}
			d.Rules = append(d.Rules, statusRule{g.ID, g.Peer, g.Revision})
		}
	}
	sort.Slice(d.Rules, func(i, j int) bool { return d.Rules[i].Peer < d.Rules[j].Peer })
	b, err := json.Marshal(d)
	if err != nil || len(b) > 8192 || len(d.Rules) > 16 {
		return errStorage
	}
	return replacePrivate(p.path(), b)
}

func (p *hostPolicy) setOperatorStatus(peer string, allow bool) error {
	if !p.operator || !opaque(peer) {
		return errDenied
	}
	if !allow {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, g := range p.grants {
			if g.Peer == peer && g.Operation == linkStatus {
				p.remove(g, "revoked")
			}
		}
		return p.save()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pin, err := p.pins.active(peer, "")
	if err != nil || pin.Guest != 0 {
		return errDenied
	}
	for _, g := range p.grants {
		if g.Peer == peer && g.Operation == linkStatus {
			return errBusy
		}
	}
	if len(p.grants) >= 16 {
		return errBusy
	}
	id := nonce()
	p.addRule(statusRule{id, peer, pin.Revision})
	if err := p.save(); err != nil {
		delete(p.grants, id)
		return err
	}
	p.record(linkStatus, "approved")
	return nil
}
