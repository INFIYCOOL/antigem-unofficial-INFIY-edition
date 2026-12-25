package devicelink

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func acquire(o Options) (*os.File, error) {
	info, err := os.Lstat(o.State)
	if err != nil || !info.IsDir() || filepath.VolumeName(o.State) == "" {
		return nil, errors.New("private Link state directory required")
	}
	f, err := os.OpenFile(filepath.Join(o.State, o.Profile+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, errors.New("Link owner busy or locking unavailable")
	}
	return f, nil
}

func dialOwner(ctx context.Context, o Options) (io.ReadWriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := `\\.\pipe\antigem-link-` + o.Profile
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return nil, err
	}
	if !sameOwner(h) {
		windows.CloseHandle(h)
		return nil, errors.New("wrong Link pipe owner")
	}
	return os.NewFile(uintptr(h), name), nil
}

func sameOwner(h windows.Handle) bool {
	var pid uint32
	if windows.GetNamedPipeServerProcessId(h, &pid) != nil {
		return false
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(proc)
	var token windows.Token
	if windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	server, err := token.GetTokenUser()
	if err != nil {
		return false
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && self.User.Sid.Equals(server.User.Sid)
}

func interruptiblePipes(in, out, null *os.File) (*pipes, error) {
	os.Stdin, os.Stdout = null, os.Stderr
	return &pipes{in, out}, nil
}

// File contents are flushed before replacement. Directory fsync is Unix-only.
func syncDirectory(string) error { return nil }
