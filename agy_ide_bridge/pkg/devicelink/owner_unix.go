//go:build !windows

package devicelink

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

func acquire(o Options) (*os.File, error) {
	info, err := os.Lstat(o.State)
	if err != nil || !info.IsDir() || !owned(info) || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private Link state directory required")
	}
	f, err := os.OpenFile(filepath.Join(o.State, o.Profile+".lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("Link owner busy or locking unavailable")
	}
	return f, nil
}

func dialOwner(ctx context.Context, o Options) (io.ReadWriteCloser, error) {
	path := filepath.Join(o.State, o.Profile+".sock")
	info, err := os.Lstat(path)
	if err != nil || !owned(info) || info.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("private owner socket required")
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	return d.DialContext(ctx, "unix", path)
}

// Register inherited descriptors with the Go poller so Drain interrupts
// a blocked read even when the parent is still alive.
func interruptiblePipes(in, out, null *os.File) (*pipes, error) {
	wrap := func(f *os.File) (*os.File, error) {
		fd, err := unix.Dup(int(f.Fd()))
		if err != nil {
			return nil, err
		}
		unix.CloseOnExec(fd)
		if err = unix.SetNonblock(fd, true); err != nil {
			unix.Close(fd)
			return nil, err
		}
		return os.NewFile(uintptr(fd), "link-ipc"), nil
	}
	reader, err := wrap(in)
	if err != nil {
		return nil, err
	}
	writer, err := wrap(out)
	if err != nil {
		reader.Close()
		return nil, err
	}
	// Keep fd 0 and 1 occupied. Native code and descendants must never get
	// the IPC channel, even if they bypass Go's os.Stdin and os.Stdout.
	if err = unix.Dup2(int(null.Fd()), int(in.Fd())); err == nil {
		err = unix.Dup2(int(os.Stderr.Fd()), int(out.Fd()))
	}
	if err != nil {
		reader.Close()
		writer.Close()
		return nil, err
	}
	null.Close()
	return &pipes{reader, writer}, nil
}

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
