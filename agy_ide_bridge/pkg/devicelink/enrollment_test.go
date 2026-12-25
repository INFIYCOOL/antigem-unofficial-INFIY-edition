package devicelink

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type device struct {
	*enrollment
	t       *testing.T
	private *ecdsa.PrivateKey
	public  []byte
	seconds int64
}

func synthetic(t *testing.T, name string) *device {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	e, err := openEnrollment(Options{State: t.TempDir(), Profile: "test"}, hex.EncodeToString(der), name)
	if err != nil {
		t.Fatal(err)
	}
	d := &device{e, t, key, der, 10000}
	e.now = func() time.Time { return time.Unix(d.seconds, 0) }
	return d
}
func (d *device) send(q pairRequest) pairResult {
	d.t.Helper()
	r, err := d.step(q)
	if err != nil {
		d.t.Fatal(q.Action, err)
	}
	if r.Sign != "" {
		sum := sha256.Sum256([]byte(r.Sign))
		sig, err := ecdsa.SignASN1(rand.Reader, d.private, sum[:])
		if err != nil {
			d.t.Fatal(err)
		}
		return d.send(pairRequest{Action: "signed", Signature: hex.EncodeToString(sig)})
	}
	return r
}
func (d *device) reject(q pairRequest) {
	d.t.Helper()
	if _, err := d.step(q); err == nil {
		d.t.Fatal("accepted", q.Action)
	}
}
func (d *device) confirm(r pairResult, action string) string {
	return d.send(pairRequest{Action: action, Decision: r.Decision, Peer: r.Remote}).Token
}
func pairDevices(t *testing.T, h, c *device, guest int64) {
	beforeHost, beforeClient := len(h.send(pairRequest{Action: "list"}).Peers), len(c.send(pairRequest{Action: "list"}).Peers)
	t.Helper()
	offer := h.send(pairRequest{Action: "invite", Guest: guest}).Token
	review := c.send(pairRequest{Action: "review", Token: offer})
	if review.Remote != h.id || review.Name != h.name || review.Direction != "requester" || review.Guest != guest {
		t.Fatal("bad requester review")
	}
	req := c.confirm(review, "accept")
	approval := h.send(pairRequest{Action: "review", Token: req})
	if approval.Remote != c.id || approval.Name != c.name || approval.Direction != "host" {
		t.Fatal("bad host review")
	}
	h.reject(pairRequest{Action: "approve", Decision: "stale", Peer: c.id})
	if len(h.send(pairRequest{Action: "list"}).Peers) != beforeHost {
		t.Fatal("trust before approval")
	}
	receipt := h.confirm(approval, "approve")
	if len(c.send(pairRequest{Action: "list"}).Peers) != beforeClient {
		t.Fatal("trust before receipt")
	}
	c.send(pairRequest{Action: "complete", Token: receipt})
	c.reject(pairRequest{Action: "complete", Token: receipt})
	h.reject(pairRequest{Action: "approve", Decision: approval.Decision, Peer: c.id})
	if _, err := h.pins.check(c.public, "", h.seconds); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pins.check(h.public, "", c.seconds); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollmentOfflineRevocationAndResume(t *testing.T) {
	h, c := synthetic(t, "Host"), synthetic(t, "Requester")
	pairDevices(t, h, c, 0)
	rev, _ := h.pins.check(c.public, "", h.seconds)
	edit := func(action string) { h.send(pairRequest{Action: action, Peer: c.id, Name: "Desk"}) }
	edit("rename")
	if peers := h.send(pairRequest{Action: "list"}).Peers; peers[0].Alias != "Desk" || peers[0].Revision != rev {
		t.Fatal("rename changed pin")
	}
	edit("pause")
	if _, err := h.pins.check(c.public, "", h.seconds); err == nil {
		t.Fatal("paused peer")
	}
	edit("resume")
	if _, err := h.pins.check(c.public, rev, h.seconds); err == nil {
		t.Fatal("stale resumption")
	}
	fresh, err := h.pins.check(c.public, "", h.seconds)
	if err != nil {
		t.Fatal(err)
	}
	edit("revoke")
	reopened := newPinStore(Options{State: filepath.Dir(h.pins.path), Profile: "test"}, h.id)
	for _, r := range []string{"", fresh} {
		if _, err = reopened.check(c.public, r, h.seconds); err == nil {
			t.Fatal("reopened revoked")
		}
	}
	h.reject(pairRequest{Action: "resume", Peer: c.id})
	edit("forget")
	if len(h.send(pairRequest{Action: "list"}).Peers) != 0 {
		t.Fatal("not forgotten")
	}
	if _, err = h.pins.check(c.public, fresh, h.seconds); err == nil {
		t.Fatal("forgotten resumption")
	}
}

func TestEnrollmentExpiredWrongCanceledAndReplayed(t *testing.T) {
	h, c := synthetic(t, "Host"), synthetic(t, "Requester")
	offer := h.send(pairRequest{Action: "invite"}).Token
	h.reject(pairRequest{Action: "invite"})
	for _, bad := range []string{"123456", offer[:len(offer)-3] + "!", offer + offer + offer} {
		c.reject(pairRequest{Action: "review", Token: bad})
	}
	r := c.send(pairRequest{Action: "review", Token: offer})
	req := c.confirm(r, "accept")
	h.send(pairRequest{Action: "cancel"})
	h.send(pairRequest{Action: "invite"})
	for range 3 {
		h.reject(pairRequest{Action: "review", Token: req})
	}
	if h.pending != nil {
		t.Fatal("attempt cap missed")
	}
	h.send(pairRequest{Action: "invite"})
	h.seconds += 120
	h.reject(pairRequest{Action: "review", Token: req})
	c.seconds += 120
	c.reject(pairRequest{Action: "complete", Token: offer})
	if len(h.send(pairRequest{Action: "list"}).Peers) != 0 {
		t.Fatal("unexpected pins")
	}
}

func TestEnrollmentReplacementExpiryAndDamagedStorage(t *testing.T) {
	h, c := synthetic(t, "Host"), synthetic(t, "Requester")
	pairDevices(t, h, c, h.seconds+50)
	replacement := synthetic(t, "Requester")
	offer := replacement.send(pairRequest{Action: "invite"}).Token
	if _, err := h.step(pairRequest{Action: "review", Token: offer}); err != errChanged {
		t.Fatal("unreported replacement", err)
	}
	if _, err := h.pins.check(replacement.public, "", h.seconds); err == nil {
		t.Fatal("same name trusted")
	}
	if _, err := h.pins.check(c.public, "", h.seconds+50); err != errExpired {
		t.Fatal("guest")
	}
	for _, store := range []pinStore{{h.pins.path, replacement.id, "test"}, {h.pins.path, h.id, "other"}} {
		if _, err := store.check(c.public, "", h.seconds); err == nil {
			t.Fatal("clone trusted")
		}
	}
	if err := os.WriteFile(h.pins.path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	h.reject(pairRequest{Action: "list"})
	h.reject(pairRequest{Action: "forget", Peer: c.id})
}

func TestEnrollmentDelayedAndWrongSigner(t *testing.T) {
	h, c := synthetic(t, "Host"), synthetic(t, "Requester")
	r, err := h.step(pairRequest{Action: "invite"})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(r.Sign))
	sig, _ := ecdsa.SignASN1(rand.Reader, c.private, sum[:])
	h.reject(pairRequest{Action: "signed", Signature: hex.EncodeToString(sig)})
	offer := h.send(pairRequest{Action: "invite"}).Token
	review := c.send(pairRequest{Action: "review", Token: offer})
	c.seconds += 121
	c.reject(pairRequest{Action: "accept", Decision: review.Decision, Peer: review.Remote})
}
