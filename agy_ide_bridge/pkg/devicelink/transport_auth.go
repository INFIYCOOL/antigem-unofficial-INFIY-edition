package devicelink

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"math/big"
	"strconv"
	"time"
)

const alpn = "antigem-link/1"
const delegation = "AntiGem-Link-TLS-v1."

var errVersion = errors.New("unsupported_version")
var errCapability = errors.New("unsupported_capability")
var errBusy = errors.New("session_busy")
var errNetwork = errors.New("transport_unavailable")

// The installation key signs only this fixed-purpose, time-limited delegation.
// TLS CertificateVerify proves possession of the in-memory key on each full handshake.
type proposal struct {
	key   *ecdsa.PrivateKey
	until int64
}

func propose() (*proposal, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, errStorage
	}
	return &proposal{k, time.Now().Add(time.Hour).Unix()}, nil
}
func claim(spki []byte, until int64) string {
	return delegation + strconv.FormatInt(until, 10) + "." + fingerprint(spki)
}
func (p *proposal) message() string {
	der, _ := x509.MarshalPKIXPublicKey(&p.key.PublicKey)
	return claim(der, p.until)
}

// UUID OID for the Link v1 delegation. Value = installation SPKI || DER signature.
var bindingOID = asn1.ObjectIdentifier{2, 25, 197854912, 30144, 4901, 9281, 34005}

func (p *proposal) certificate(store pinStore, public, signature []byte) (tls.Certificate, error) {
	var empty tls.Certificate
	if p == nil || len(public) != 91 || len(signature) > 72 {
		return empty, errChanged
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(p.until), NotBefore: time.Unix(p.until-3660, 0), NotAfter: time.Unix(p.until, 0),
		KeyUsage:        x509.KeyUsageDigitalSignature,
		ExtraExtensions: []pkix.Extension{{Id: bindingOID, Value: append(public[:len(public):len(public)], signature...)}}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &p.key.PublicKey, p.key)
	if err != nil {
		return empty, errStorage
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return empty, errStorage
	}
	id, err := identityOf(leaf)
	if err != nil || id != store.local {
		return empty, errChanged
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: p.key, Leaf: leaf}, nil
}

func identityOf(c *x509.Certificate) (string, error) {
	now := time.Now()
	if now.Before(c.NotBefore) || !now.Before(c.NotAfter) || c.NotAfter.After(now.Add(61*time.Minute)) {
		return "", errExpired
	}
	if len(c.Raw) > 1024 || len(c.RawSubjectPublicKeyInfo) != 91 {
		return "", errChanged
	}
	for _, ext := range c.Extensions {
		if !ext.Id.Equal(bindingOID) || len(ext.Value) <= 91 {
			continue
		}
		key, id, err := parsePublic(hex.EncodeToString(ext.Value[:91]))
		hash := sha256.Sum256([]byte(claim(c.RawSubjectPublicKeyInfo, c.NotAfter.Unix())))
		if err == nil && ecdsa.VerifyASN1(key, hash[:], ext.Value[91:]) {
			return id, nil
		}
	}
	return "", errChanged
}

func (p pinStore) active(id, revision string) (Pin, error) {
	return p.activeAt(id, revision, time.Now().Unix())

}

func (n *network) authenticate(cs tls.ConnectionState, expected Pin) (Pin, error) {
	if cs.NegotiatedProtocol != alpn || cs.Version != tls.VersionTLS13 {
		return Pin{}, errVersion
	}
	if len(cs.PeerCertificates) != 1 {
		return Pin{}, errChanged
	}
	if !time.Now().Before(n.cert.Leaf.NotAfter) {
		return Pin{}, errExpired
	}
	id, err := identityOf(cs.PeerCertificates[0])
	if err != nil {
		return Pin{}, err
	}
	if expected.ID != "" && expected.ID != id {
		return Pin{}, errChanged
	}
	return n.pins.active(id, expected.Revision)
}

func (n *network) baseTLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{alpn}, Certificates: []tls.Certificate{n.cert}}
}

// Scope the in-memory ticket cache to the selected pin revision and transport.
// A route change cannot make a cached identity stand in for another peer.
type peerCache struct {
	tls.ClientSessionCache
	prefix string
}

func (c peerCache) Put(_ string, s *tls.ClientSessionState) { c.ClientSessionCache.Put(c.prefix, s) }
func (c peerCache) Get(_ string) (*tls.ClientSessionState, bool) {
	return c.ClientSessionCache.Get(c.prefix)
}

func (n *network) clientTLS(peer Pin, path string, checked func(error)) *tls.Config {
	c := n.baseTLS()
	c.ServerName = "link.invalid"
	c.ClientSessionCache = peerCache{n.cache, path + peer.ID + peer.Revision}
	// No DNS or public PKI authority. VerifyConnection runs even on resumption.
	c.InsecureSkipVerify = true
	c.VerifyConnection = func(cs tls.ConnectionState) error {
		_, err := n.authenticate(cs, peer)
		checked(err)
		return err
	}
	return c
}

type handshakePin struct{}

func (n *network) serverTLS() *tls.Config {
	c := n.baseTLS()
	c.ClientAuth = tls.RequireAnyClientCert
	c.GetConfigForClient = func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		binding, ok := info.Context().Value(handshakePin{}).(*Pin)
		if !ok {
			return nil, errChanged
		}
		cfg := c.Clone()
		cfg.GetConfigForClient = nil
		var verified Pin
		var resume string
		cfg.UnwrapSession = func(identity []byte, cs tls.ConnectionState) (*tls.SessionState, error) {
			state, err := c.DecryptTicket(identity, cs)
			if err != nil || state == nil {
				return nil, err
			}
			for _, extra := range state.Extra {
				if len(extra) == 132 && string(extra[:4]) == "DL04" {
					resume = string(extra[4:])
					break
				}
			}
			if resume == "" || state.EarlyData {
				return nil, errChanged
			}
			// TLS/TCP can issue a replacement ticket before VerifyConnection on resume.
			verified, err = n.pins.active(resume[:64], resume[64:])
			if err != nil {
				return nil, err
			}
			return state, nil
		}
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			peer, err := n.authenticate(cs, Pin{})
			if err != nil {
				return err
			}
			if cs.DidResume && resume != peer.ID+peer.Revision {
				return errChanged
			}
			*binding = peer
			verified = peer
			return nil
		}
		cfg.WrapSession = func(cs tls.ConnectionState, state *tls.SessionState) ([]byte, error) {
			if verified.ID == "" {
				return nil, errChanged
			}
			state.EarlyData = false
			state.Extra = append(state.Extra, []byte("DL04"+verified.ID+verified.Revision))
			return c.EncryptTicket(cs, state)
		}
		return cfg, nil
	}
	return c
}
