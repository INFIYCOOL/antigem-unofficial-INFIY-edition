package devicelink

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Offline exchange. Only public SPKI and a signature cross the platform
// boundary. Fixed JWS protected header, no algorithm or key URL negotiation.
const protected = `{"alg":"ES256","typ":"antigem-link-pair-v1"}`
const windowSeconds = 120

var rawURL = base64.RawURLEncoding.Strict()
var errPair = errors.New("invalid_enrollment")
var errExpired = errors.New("expired")
var errStorage = errors.New("trust_unavailable")
var errChanged = errors.New("identity_changed")

func fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func nonce() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func validLabel(name string) bool {
	if len(name) < 1 || len(name) > 64 || !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func parsePublic(text string) (*ecdsa.PublicKey, string, error) {
	if len(text) != 182 {
		return nil, "", errPair
	}
	der, err := hex.DecodeString(text)
	if err != nil || hex.EncodeToString(der) != text {
		return nil, "", errPair
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsed.(*ecdsa.PublicKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil, "", errPair
	}
	return key, fingerprint(der), nil
}

type assertion struct {
	Role     string
	Name     string
	Key      string
	Nonce    string
	Until    int64
	Guest    int64
	Previous string
}

func (a assertion) input() string {
	body, _ := json.Marshal(a)
	return rawURL.EncodeToString([]byte(protected)) + "." + rawURL.EncodeToString(body)
}
func (a assertion) live(now int64) bool {
	return now < a.Until && a.Until <= now+windowSeconds && (a.Guest == 0 || (a.Guest > now && a.Guest <= now+86400))
}

func verify(token, role, previous string, now int64) (assertion, error) {
	var a assertion
	if len(token) > 1536 {
		return a, errPair
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return a, errPair
	}
	body, err := rawURL.DecodeString(parts[1])
	if err != nil || json.Unmarshal(body, &a) != nil || a.input() != parts[0]+"."+parts[1] ||
		a.Role != role || a.Previous != previous || !validLabel(a.Name) || len(a.Nonce) != 64 {
		return a, errPair
	}
	if _, err = hex.DecodeString(a.Nonce); err != nil {
		return a, errPair
	}
	key, _, err := parsePublic(a.Key)
	if err != nil {
		return a, errPair
	}
	sig, err := rawURL.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(a.input()))
	if err != nil || len(sig) != 64 || rawURL.EncodeToString(sig) != parts[2] ||
		!ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return a, errPair
	}
	if !a.live(now) {
		return a, errExpired
	}
	return a, nil
}

// Accept DER from Android Keystore, desktop JCA or the local operator signer.
// Only complete the exact pending assertion. No general-purpose signing API.
func (a assertion) signed(der []byte) (string, error) {
	var sig struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &sig)
	if err != nil || len(rest) != 0 || sig.R == nil || sig.S == nil || sig.R.Sign() <= 0 || sig.S.Sign() <= 0 ||
		sig.R.BitLen() > 256 || sig.S.BitLen() > 256 {
		return "", errPair
	}
	var raw [64]byte
	sig.R.FillBytes(raw[:32])
	sig.S.FillBytes(raw[32:])
	return a.input() + "." + rawURL.EncodeToString(raw[:]), nil
}

type pairRequest struct {
	Method                                              method
	Slot                                                byte
	Resource                                            string
	Address, Generation, Revision, Choice               string
	Until                                               int64
	Fallback                                            bool
	Action, Name, Key, Token, Peer, Signature, Decision string
	Guest                                               int64
}
type pairResult struct {
	Services                                                     []serviceOption   `json:",omitempty"`
	Sessions                                                     *[]connectionInfo `json:",omitempty"`
	Profile, Reason                                              string            `json:",omitempty"`
	Grants                                                       []permission      `json:",omitempty"`
	Audit                                                        []event           `json:",omitempty"`
	Review                                                       *permission       `json:",omitempty"`
	Age                                                          uint64            `json:",omitempty"`
	Address, Transport, Generation                               string            `json:",omitempty"`
	Fallback, Resumed                                            bool              `json:",omitempty"`
	Error, Local, Remote, Name, Direction, Decision, Sign, Token string            `json:",omitempty"`
	Until, Guest                                                 int64             `json:",omitempty"`
	Peers                                                        []Pin             `json:",omitempty"`
}

// Each UI generation/console owns one exchange. Decisions are bound to
// the exact review, and each signature is checked again after any OS prompt.
type enrollment struct {
	key, id, name string
	pins          pinStore
	now           func() time.Time
	pending       *exchange
}
type exchange struct {
	local                               assertion
	remote                              assertion
	remoteID, phase, previous, decision string
	attempts                            int
}

func openEnrollment(o Options, key, name string) (*enrollment, error) {
	_, id, err := parsePublic(key)
	if err != nil || !validLabel(name) {
		return nil, errPair
	}
	store := newPinStore(o, id)
	if _, err = store.read(); err != nil {
		return nil, err
	}
	return &enrollment{key: key, id: id, name: name, pins: store, now: time.Now}, nil
}

func (e *enrollment) step(q pairRequest) (pairResult, error) {
	result := pairResult{Local: e.id}
	now := e.now().Unix()
	x := e.pending
	if q.Action == "cancel" {
		e.pending = nil
		return result, nil
	}
	switch q.Action {
	case "list", "rename", "pause", "resume", "revoke", "forget":
		if q.Action != "list" {
			e.pending = nil
		}
		return e.pins.manage(q, now)
	}
	if x != nil && !x.local.live(now) {
		e.pending = nil
		return result, errExpired
	}
	if x == nil {
		if q.Action != "invite" && q.Action != "review" {
			return result, errPair
		}
		x = &exchange{local: assertion{Name: e.name, Key: e.key, Nonce: nonce(), Until: now + windowSeconds, Guest: q.Guest}}
		if !x.local.live(now) {
			return result, errExpired
		}
		e.pending = x
	}
	switch q.Action {
	case "invite":
		if x.phase != "" {
			return result, errPair
		}
		x.local.Role = "offer"
		x.phase = "sign"
		result.Sign = x.local.input()
	case "review", "complete":
		var role string
		switch x.phase {
		case "":
			role = "offer"
		case "offered":
			role = "request"
		case "requested":
			role = "approval"
		default:
			return result, errPair
		}
		if (q.Action == "complete") != (role == "approval") {
			return result, errPair
		}
		a, err := verify(q.Token, role, x.previous, now)
		if err != nil || a.Key == e.key || (role != "offer" && (a.Guest != x.local.Guest || a.Until != x.local.Until)) {
			x.attempts++
			if x.phase == "" || x.attempts >= 3 {
				e.pending = nil
			}
			if err == errExpired {
				return result, err
			}
			return result, errPair
		}
		if role == "approval" {
			e.pending = nil
			if a.Key != x.remote.Key || a.Name != x.remote.Name {
				return result, errChanged
			}
			return result, e.pins.pin(x.remote, now)
		}
		x.remote = a
		_, x.remoteID, _ = parsePublic(a.Key)
		records, err := e.pins.read()
		if err != nil {
			e.pending = nil
			return result, err
		}
		if _, exists := records.Peers[x.remoteID]; exists {
			e.pending = nil
			return result, errors.New("already_known")
		}
		// Names never authenticate a replacement. Surface a possible mismatch
		// before either operator signs and leave the original pin untouched.
		for _, known := range records.Peers {
			if known.Alias == a.Name && known.State != "revoked" && (known.Guest == 0 || known.Guest > now) {
				e.pending = nil
				return result, errChanged
			}
		}
		x.local.Guest, x.local.Until = a.Guest, a.Until
		x.local.Previous = fingerprint([]byte(q.Token))
		x.decision = nonce()
		x.phase = "review"
		result.Remote, result.Name, result.Decision = x.remoteID, a.Name, x.decision
		result.Direction = "requester"
		if role == "request" {
			result.Direction = "host"
		}
	case "accept", "approve":
		if x.phase != "review" || q.Decision != x.decision || q.Peer != x.remoteID ||
			(q.Action == "approve") != (x.remote.Role == "request") {
			return result, errPair
		}
		x.phase = "sign"
		x.local.Role = "request"
		if q.Action == "approve" {
			x.local.Role = "approval"
		}
		x.local.Nonce = nonce()
		result.Sign = x.local.input()
	case "signed":
		if x.phase != "sign" {
			return result, errPair
		}
		e.pending = nil
		der, err := hex.DecodeString(q.Signature)
		if err != nil {
			return result, errPair
		}
		token, err := x.local.signed(der)
		if err != nil {
			return result, err
		}
		if _, err = verify(token, x.local.Role, x.local.Previous, now); err != nil {
			return result, err
		}
		switch x.local.Role {
		case "offer":
			x.phase = "offered"
			e.pending = x
		case "request":
			x.phase = "requested"
			e.pending = x
		case "approval":
			if err = e.pins.pin(x.remote, now); err != nil {
				return result, err
			}
		}
		x.previous = fingerprint([]byte(token))
		result.Token = token
	default:
		return result, errPair
	}
	result.Until, result.Guest = x.local.Until, x.local.Guest
	return result, nil
}
