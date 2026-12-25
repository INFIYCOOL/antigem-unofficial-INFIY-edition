//go:build linux

package phoneenv

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

var unavailable = errors.New("AntiGem environment variables unavailable")

func read(scope string) (map[string]string, error) {
	if runtime.GOOS != "android" && os.Getenv("ANTIGEM_CHROOT") != "1" && scope != "global" {
		return nil, nil
	}
	uid := os.Getuid()
	socket := "@antigem.launch." + strconv.Itoa(uid)
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		if errors.Is(err, unix.ECONNREFUSED) && scope != "global" {
			// No environment has been configured on this phone.
			return nil, nil
		}
		return nil, unavailable
	}
	defer conn.Close()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return nil, unavailable
	}
	var cred *unix.Ucred
	if raw.Control(func(fd uintptr) {
		cred, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}) != nil || cred == nil || int(cred.Uid) != uid {
		return nil, unavailable
	}
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := io.WriteString(conn, scope+"\n"); err != nil {
		return nil, unavailable
	}
	var values map[string]string
	if json.NewDecoder(io.LimitReader(conn, 1<<20)).Decode(&values) != nil || values == nil {
		return nil, unavailable
	}
	return values, nil
}

// Shell replaces the launcher in the PTY, preserving the login shell's argv[0].
// Only the path and original arguments travel through su or the PTY setup.
func Shell(args []string) error {
	if len(args) < 2 {
		return unavailable
	}
	values, err := read("global")
	if err != nil {
		return err
	}
	return unix.Exec(args[0], args[1:], merge(os.Environ(), values))
}
