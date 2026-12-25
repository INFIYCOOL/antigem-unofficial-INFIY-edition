//go:build linux && !android

package devicelink

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func adminPath(state, profile string) string { return filepath.Join(state, profile+".admin") }

// Both ends check the kernel credentials. Never rely on the socket name
// alone and never switch to a TCP endpoint.
func sameOperator(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	same := false
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		same = e == nil && int(cred.Uid) == os.Geteuid() && cred.Uid != 0
	})
	return err == nil && same
}

// Admin opens the live operator console only on the controlling terminal.
// Nothing sensitive goes through command arguments, stdout or the run log.
func Admin(args []string) int {
	if len(args) != 2 || os.Geteuid() == 0 {
		return 2
	}
	id, err := uuid.Parse(args[1])
	if err != nil || id == uuid.Nil || id.String() != args[1] || !privateDir(args[0]) {
		return 2
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return 2
	}
	defer tty.Close()
	client, err := net.DialTimeout("unix", adminPath(args[0], args[1]), 2*time.Second)
	if err != nil {
		fmt.Fprintln(tty, "Operator unavailable. Check the local supervisor and profile.")
		return 1
	}
	defer client.Close()
	if !sameOperator(client.(*net.UnixConn)) {
		return 1
	}
	go func() {
		_, _ = io.Copy(client, tty)
		client.(*net.UnixConn).CloseWrite()
	}()
	if _, err = io.Copy(tty, client); err != nil {
		return 1
	}
	return 0
}

// ServeAdmin is started once by the service while it holds both leases.
// Only one local exchange can be in progress, bounded even on a stalled tty.
func (r *Runtime) ServeAdmin(inspect func(io.Writer)) error {
	o := r.opts
	if o.Mode != Headless || r.identityLock == nil || !privateDir(o.State) || inspect == nil {
		return errDenied
	}
	path := adminPath(o.State, o.Profile)
	if info, err := os.Lstat(path); err == nil {
		if !owned(info) || info.Mode()&os.ModeSocket == 0 || os.Remove(path) != nil {
			return errStorage
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errStorage
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if err != nil {
		return errStorage
	}
	if os.Chmod(path, 0600) != nil {
		l.Close()
		return errStorage
	}
	r.workers.Go(func() {
		stop := context.AfterFunc(r.ctx, func() { l.Close() })
		defer stop()
		defer l.Close()
		defer r.cancel()
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			r.adminSession(c, inspect)
		}
	})
	return nil
}

func (r *Runtime) adminSession(c *net.UnixConn, inspect func(io.Writer)) {
	defer c.Close()
	if !sameOperator(c) {
		return
	}
	stop := context.AfterFunc(r.ctx, func() { c.Close() })
	defer stop()
	c.SetDeadline(time.Now().Add(5 * time.Minute))
	inspect(c)
	if r.currentNetwork() == nil {
		return
	}
	key, err := operatorKey(r.opts.Identity, "load")
	if err == nil {
		in := bufio.NewScanner(c)
		in.Buffer(make([]byte, 2048), 2048)
		err = operatorCommands(r.opts, key, in, c, r)
	}
	if err != nil {
		fmt.Fprintln(c, "Command unconfirmed. Check identity, storage and service status before restarting.")
	}
}
