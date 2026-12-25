//go:build unix

package storage

import (
	"os"
	"syscall"
)

func identity(fi os.FileInfo, _ string) (dev, ino uint64, allocated int64, linked bool) {
	st := fi.Sys().(*syscall.Stat_t)
	return uint64(st.Dev), uint64(st.Ino), int64(st.Blocks) * 512, st.Nlink > 1
}
