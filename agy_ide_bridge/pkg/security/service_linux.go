//go:build linux && !android

package security

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ServiceToken uses the existing bridge credential without following links,
// replacing a damaged secret, changing permissions or running on a throwaway
// token when persistence failed. The caller validates HOME first.
func ServiceToken() (string, error) {
	unavailable := errors.New("private bridge credential unavailable")
	path := getTokenFilePath()
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", unavailable
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", unavailable
	}
	info, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		var f *os.File
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return "", unavailable
		}
		token := GenerateToken()
		_, err = f.WriteString(token)
		if err == nil {
			err = f.Sync()
		}
		if f.Close() != nil || err != nil {
			return "", unavailable
		}
		var d *os.File
		d, err = os.Open(dir)
		if err != nil {
			return "", unavailable
		}
		defer d.Close()
		if d.Sync() != nil {
			return "", unavailable
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != TokenLen {
		return "", unavailable
	}
	st := info.Sys().(*syscall.Stat_t)
	if int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return "", unavailable
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) != TokenLen {
		return "", unavailable
	}
	for _, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			return "", unavailable
		}
	}
	return string(b), nil
}
