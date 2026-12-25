//go:build !windows && !android

package devicelink

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func operatorFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && owned(info) && info.Mode().Perm() == 0600 && info.Sys().(*syscall.Stat_t).Nlink == 1
}

func operatorKey(dir, action string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(dir, "installation.p256")
	info, err := os.Lstat(path)
	if err == nil && !operatorFile(info) {
		return nil, errStorage
	}
	if action == "load" {
		if err != nil || info.Size() > 512 {
			return nil, errStorage
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, errStorage
		}
		defer clear(b)
		key, err := x509.ParseECPrivateKey(b)
		if err != nil || key.Curve != elliptic.P256() {
			return nil, errStorage
		}
		return key, nil
	}
	if !(action == "create" && errors.Is(err, os.ErrNotExist) || action == "RESET" && err == nil) {
		return nil, errStorage
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, errStorage
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, errStorage
	}
	defer clear(der)
	f, err := os.CreateTemp(dir, ".identity-")
	if err != nil {
		return nil, errStorage
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(der); err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil || os.Rename(f.Name(), path) != nil || syncDirectory(dir) != nil {
		return nil, errStorage
	}
	return key, nil
}

func runConsole(o Options, dir string, input io.Reader, out io.Writer) error {
	in := bufio.NewScanner(input)
	in.Buffer(make([]byte, 2048), 2048)
	fmt.Fprintln(out, "Use a private terminal without recording. Enter load, create or RESET. RESET replaces this installation identity and requires new pairings.")
	if !in.Scan() {
		return nil
	}
	key, err := operatorKey(dir, in.Text())
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Use enable-link only after verifying offline trust and policy to clear a service hold.")
	return operatorCommands(o, key, in, out, nil)
}

func operatorCommands(o Options, key *ecdsa.PrivateKey, in *bufio.Scanner, out io.Writer, live *Runtime) error {
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Local device name:")
	if !in.Scan() {
		return nil
	}
	e, err := openEnrollment(o, hex.EncodeToString(pub), in.Text())
	if err != nil {
		return err
	}
	if live != nil {
		n := live.currentNetwork()
		if n == nil || n.pins != e.pins {
			return errChanged
		}
		fmt.Fprintln(out, "sessions, offline (drains Link and holds it across restarts), services, allow-service PEER OP SLOT, deny-service PEER OP SLOT (current connection only)")
	}
	fmt.Fprintln(out, "Local", e.name, e.id)
	fmt.Fprintln(out, "invite [guest expiry Unix seconds], review CODE, accept ID, approve ID, complete CODE, cancel, list, rename ID NAME, pause/resume/revoke/forget ID, quit")
	fmt.Fprintln(out, "allow-status ID, deny-status ID, permissions. Allow persists access to connection age and TLS resume status only for this profile and peer.")
	var review pairResult
	for in.Scan() {
		action, arg, _ := strings.Cut(in.Text(), " ")
		q := pairRequest{Action: action}
		switch action {
		case "enable-link":
			if live != nil || arg != "" {
				fmt.Fprintln(out, errDenied)
				continue
			}
			if _, err := loadPolicy(e.pins, true); err != nil || clearHold(o) != nil {
				return errStorage
			}
			fmt.Fprintln(out, "OK")
			continue
		case "allow-service", "deny-service":
			parts := strings.Fields(arg)
			if live == nil || len(parts) != 3 {
				fmt.Fprintln(out, errDenied)
				continue
			}
			slot, parseErr := strconv.ParseUint(parts[2], 10, 8)
			if parseErr != nil {
				fmt.Fprintln(out, errDenied)
				continue
			}
			q.Peer, q.Name, q.Slot = parts[0], parts[1], byte(slot)
		case "offline", "sessions", "services":
			if live == nil {
				fmt.Fprintln(out, errDenied)
				continue
			}
		case "allow-status", "deny-status":
			q.Peer = arg
		case "permissions":
		case "quit":
			return nil
		case "invite":
			if arg != "" {
				q.Guest, err = strconv.ParseInt(arg, 10, 64)
				if err != nil || q.Guest <= 0 {
					fmt.Fprintln(out, "Invalid expiry")
					continue
				}
			}
		case "review", "complete":
			q.Token = arg
		case "accept", "approve":
			q.Peer = arg
			q.Decision = review.Decision
		case "rename":
			q.Peer, q.Name, _ = strings.Cut(arg, " ")
		case "pause", "resume", "revoke", "forget":
			q.Peer = arg
		case "list", "cancel":
		default:
			fmt.Fprintln(out, "Unknown action")
			continue
		}
		r, err := live.operatorAction(o, key, e, q)
		if err != nil {
			if errors.Is(err, errStorage) || errors.Is(err, errOffline) {
				return err
			}
			fmt.Fprintln(out, err)
			continue
		}
		if action == "offline" {
			fmt.Fprintln(out, "Link offline. Local services remain active.")
			return nil
		}
		if action == "services" {
			fmt.Fprintln(out, "Local services", len(r.Services))
			for _, v := range r.Services {
				fmt.Fprintf(out, "%s %d %q %s\n", v.Operation, v.Slot, v.Label, v.Resource)
			}
			continue
		}
		if action == "permissions" {
			fmt.Fprintln(out, "Current grants", len(r.Grants))
			for _, g := range r.Grants {
				fmt.Fprintln(out, g.Peer, g.Operation, g.Resource, g.Choice)
			}
			for _, ev := range r.Audit {
				fmt.Fprintln(out, ev.At, ev.Operation, ev.Outcome)
			}
			continue
		}
		if r.Sessions != nil {
			fmt.Fprintln(out, "Active sessions", len(*r.Sessions))
			for _, s := range *r.Sessions {
				fmt.Fprintln(out, s.Peer, s.Transport, s.Role, "expires", s.Until)
			}
			continue
		}
		if r.Decision != "" {
			review = r
			fmt.Fprintf(out, "Local %q %s (%s)\nRemote %q %s\nRequester to host. No permissions. Guest expiry %d (0 means permanent). Compare both fingerprints before confirming.\n", e.name, e.id, r.Direction, r.Name, r.Remote, r.Guest)
		} else if r.Token != "" {
			fmt.Fprintln(out, "Private code, expires at Unix time", r.Until)
			fmt.Fprintln(out, r.Token)
		} else {
			fmt.Fprintln(out, "OK")
			for _, p := range r.Peers {
				fmt.Fprintf(out, "%q %s %s expiry %d\n", p.Alias, p.ID, p.State, p.Guest)
			}
		}
	}
	return in.Err()
}

func holdPath(o Options) string { return filepath.Join(o.State, o.Profile+".hold") }

func clearHold(o Options) error {
	info, err := os.Lstat(holdPath(o))
	if err == nil && !operatorFile(info) {
		return errStorage
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errStorage
	}
	err = os.Remove(holdPath(o))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errStorage
	}
	return syncDirectory(o.State)
}

// A nil receiver is the offline console, already holding both kernel leases.
// Never hold a mutex across terminal input or output.
func (r *Runtime) operatorAction(o Options, key *ecdsa.PrivateKey, e *enrollment, q pairRequest) (res pairResult, err error) {
	var n *network
	if r != nil {
		r.operatorMu.Lock()
		defer r.operatorMu.Unlock()
		n = r.currentNetwork()
		if n == nil || n.pins != e.pins || !n.ready() {
			return res, errOffline
		}
		defer func() {
			if errors.Is(err, errStorage) {
				r.disable()
				_ = replacePrivate(holdPath(o), []byte("offline"))
			}
		}()
	}
	invalidate := q.Action == "pause" || q.Action == "resume" || q.Action == "revoke" || q.Action == "forget"
	// Make interrupted revocation fail closed across a supervisor restart.
	if n != nil && (invalidate || q.Action == "deny-status") {
		if !opaque(q.Peer) {
			return res, errDenied
		}
		if err = replacePrivate(holdPath(o), []byte("pending")); err != nil {
			return res, err
		}
		defer func() {
			if !errors.Is(err, errStorage) && clearHold(o) != nil {
				err = errStorage
			}
		}()
	}
	switch q.Action {
	case "offline":
		if n == nil {
			return res, errDenied
		}
		r.disable()
		return res, replacePrivate(holdPath(o), []byte("offline"))
	case "services":
		if n == nil {
			return res, errDenied
		}
		res.Services = n.services.options()
		return res, nil
	case "allow-service", "deny-service":
		if n == nil {
			return res, errDenied
		}
		return res, n.operatorService(q.Peer, operation(q.Name), q.Slot, q.Action == "allow-service")
	case "sessions":
		if n == nil {
			return res, errDenied
		}
		rows := n.connections()
		res.Sessions = &rows
		return res, nil
	case "allow-status", "deny-status", "permissions":
		var p *hostPolicy
		if n != nil {
			p = n.policy
		} else if p, err = loadPolicy(e.pins, true); err != nil {
			return res, err
		}
		if q.Action != "permissions" {
			return res, p.setOperatorStatus(q.Peer, q.Action == "allow-status")
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, g := range p.grants {
			res.Grants = append(res.Grants, g.permission)
		}
		res.Audit = append([]event(nil), p.audit...)
		return res, nil
	}
	res, err = e.step(q)
	if err == nil && invalidate && n != nil {
		if c := n.lookup(q.Peer); c != nil {
			c.cancel()
		}
		err = n.policy.invalidate(q.Peer)
	}
	if err == nil && res.Sign != "" {
		digest := sha256.Sum256([]byte(res.Sign))
		sig, signErr := ecdsa.SignASN1(rand.Reader, key, digest[:])
		if signErr != nil {
			return res, errStorage
		}
		return e.step(pairRequest{Action: "signed", Signature: hex.EncodeToString(sig)})
	}
	return res, err
}

func privateDir(dir string) bool {
	info, err := os.Lstat(dir)
	canonical, e := filepath.EvalSymlinks(dir)
	return err == nil && e == nil && canonical == dir && filepath.IsAbs(dir) && info.IsDir() &&
		owned(info) && info.Mode().Perm() == 0700
}

func privateRoots(args []string) bool {
	if !privateDir(args[0]) || !privateDir(args[1]) {
		return false
	}
	if strings.HasPrefix(args[0]+"/", args[1]+"/") || strings.HasPrefix(args[1]+"/", args[0]+"/") {
		return false
	}

	return true
}
func (r *Runtime) serveOperator() error {
	dir := r.opts.Identity
	if !privateRoots([]string{r.opts.State, dir}) {
		return errStorage
	}
	lease, err := acquire(Options{State: dir, Profile: "identity"})
	if err != nil {
		return errStorage
	}
	r.identityLock = lease
	n, err := r.operatorListener("")
	if err != nil {
		return err
	}
	// Re-read the same protected identity at expiry. A changed or inaccessible
	// credential stops this owner instead of silently changing installations.
	r.workers.Go(func() {
		for {
			timer := time.NewTimer(time.Until(n.cert.Leaf.NotAfter))
			select {
			case <-n.ctx.Done():
				timer.Stop()
				r.operatorMu.Lock()
				if r.currentNetwork() == n {
					r.cancel()
				}
				r.operatorMu.Unlock()
				return
			case <-timer.C:
				r.operatorMu.Lock()
				if r.currentNetwork() != n {
					r.operatorMu.Unlock()
					return
				}
				r.disable()
				next, err := r.operatorListener(n.pins.local)
				r.operatorMu.Unlock()
				if err != nil {
					r.cancel()
					return
				}
				n = next
			}
		}
	})
	return nil
}

func (r *Runtime) operatorListener(expected string) (*network, error) {
	if !privateRoots([]string{r.opts.State, r.opts.Identity}) {
		return nil, errStorage
	}
	if _, err := os.Lstat(holdPath(r.opts)); !errors.Is(err, os.ErrNotExist) {
		return nil, errOffline
	}
	dir := r.opts.Identity
	key, err := operatorKey(dir, "load")
	if err != nil {
		return nil, err
	}
	public, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pins := newPinStore(r.opts, fingerprint(public))
	if expected != "" && pins.local != expected {
		return nil, errChanged
	}
	policy := hostPolicy{pins: pins, operator: true}
	for _, path := range []string{pins.path, policy.path()} {
		info, err := os.Lstat(path)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !operatorFile(info)) {
			return nil, errStorage
		}
	}
	if _, err = pins.read(); err != nil {
		return nil, err
	}
	p, err := propose()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(p.message()))
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return nil, errStorage
	}
	cert, err := p.certificate(pins, public, sig)
	if err != nil {
		return nil, err
	}
	return r.activate(cert, pins, r.opts.Fallback)
}
