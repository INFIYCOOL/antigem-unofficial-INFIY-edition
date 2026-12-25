package devicelink

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// Public keys only. No addresses, credentials, tickets or operational grants.
// A fresh revision invalidates all earlier resume decisions, including after
// forget and re-enrollment of the same public key.
type Pin struct {
	ID, Key, Alias, State, Revision string
	Guest                           int64
}
type roster struct {
	Version        int
	Local, Profile string
	Peers          map[string]Pin
}
type pinStore struct{ path, local, profile string }

func newPinStore(o Options, id string) pinStore {
	return pinStore{filepath.Join(o.State, o.Profile+"."+id+".peers"), id, o.Profile}
}
func (p pinStore) read() (roster, error) {
	empty := roster{1, p.local, p.profile, make(map[string]Pin)}
	info, err := os.Lstat(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 {
		return roster{}, errStorage
	}
	f, err := os.Open(p.path)
	if err != nil {
		return roster{}, errStorage
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 16385))
	var r roster
	if err != nil || len(data) > 16384 || json.Unmarshal(data, &r) != nil || r.Version != 1 ||
		r.Local != p.local || r.Profile != p.profile || r.Peers == nil || len(r.Peers) > 24 {
		return roster{}, errStorage
	}
	canonical, _ := json.Marshal(r)
	if !bytes.Equal(canonical, data) {
		return roster{}, errStorage
	}
	for id, peer := range r.Peers {
		_, fp, err := parsePublic(peer.Key)
		if err != nil || id != fp || peer.ID != id || id == p.local || !validLabel(peer.Alias) || len(peer.Revision) != 64 ||
			peer.Guest < 0 || (peer.State != "active" && peer.State != "paused" && peer.State != "revoked") {
			return roster{}, errStorage
		}
	}
	return r, nil
}

func (p pinStore) save(r roster) error {
	data, err := json.Marshal(r)
	if err != nil || len(data) > 16384 || len(r.Peers) > 24 {
		return errStorage
	}
	return replacePrivate(p.path, data)
}

func replacePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".pins-")
	if err != nil {
		return errStorage
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || os.Rename(f.Name(), path) != nil || syncDirectory(dir) != nil {
		return errStorage
	}
	return nil
}
func (p pinStore) pin(a assertion, now int64) error {
	_, id, err := parsePublic(a.Key)
	if err != nil || id == p.local || !a.live(now) {
		return errPair
	}
	r, err := p.read()
	if err != nil {
		return err
	}
	if _, exists := r.Peers[id]; exists {
		return errors.New("already_known")
	}
	r.Peers[id] = Pin{id, a.Key, a.Name, "active", nonce(), a.Guest}
	return p.save(r)
}

func (p pinStore) manage(q pairRequest, now int64) (pairResult, error) {
	out := pairResult{Local: p.local}
	r, err := p.read()
	if err != nil {
		return out, err
	}
	if q.Action != "list" {
		peer, ok := r.Peers[q.Peer]
		if !ok {
			return out, errPair
		}
		switch q.Action {
		case "rename":
			if !validLabel(q.Name) {
				return out, errPair
			}
			peer.Alias = q.Name
		case "pause", "resume":
			if peer.State == "revoked" || (peer.Guest != 0 && now >= peer.Guest) {
				return out, errExpired
			}
			peer.State = "paused"
			if q.Action == "resume" {
				peer.State = "active"
			}
			peer.Revision = nonce()
		case "revoke":
			peer.State = "revoked"
			peer.Revision = nonce()
		case "forget":
			delete(r.Peers, q.Peer)
		default:
			return out, errPair
		}
		if q.Action != "forget" {
			r.Peers[q.Peer] = peer
		}
		if err = p.save(r); err != nil {
			return out, err
		}
	}
	for _, peer := range r.Peers {
		if peer.Guest != 0 && now >= peer.Guest && peer.State != "revoked" {
			peer.State = "expired"
		}
		out.Peers = append(out.Peers, peer)
	}
	sort.Slice(out.Peers, func(i, j int) bool { return out.Peers[i].ID < out.Peers[j].ID })
	return out, nil
}

// The caller supplies the authenticated installation SPKI on fresh and resumed sessions.
// A successful check establishes identity only, never permission to act.
func (p pinStore) check(spki []byte, revision string, now int64) (string, error) {
	peer, err := p.activeAt(fingerprint(spki), revision, now)
	return peer.Revision, err
}

func (p pinStore) activeAt(id, revision string, now int64) (Pin, error) {
	r, err := p.read()
	if err != nil {
		return Pin{}, err
	}
	peer, ok := r.Peers[id]
	if !ok || peer.State != "active" || (revision != "" && revision != peer.Revision) {
		return Pin{}, errChanged
	}
	if peer.Guest != 0 && now >= peer.Guest {
		return Pin{}, errExpired
	}
	return peer, nil
}
