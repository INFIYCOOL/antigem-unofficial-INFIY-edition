package handlers

import (
	"os"

	"golang.org/x/sys/windows"
)

func fsDiskSpace(path string) (total, free uint64) {
	name, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return 0, 0
	}
	var unused uint64
	if windows.GetDiskFreeSpaceEx(name, &free, &total, &unused) != nil {
		return 0, 0
	}
	return total, free
}

func fsWritable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().Perm()&0200 != 0
}
