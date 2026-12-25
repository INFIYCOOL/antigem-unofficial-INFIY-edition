package storage

import (
	"encoding/binary"
	"os"

	"golang.org/x/sys/windows"
)

func identity(fi os.FileInfo, path string) (dev, ino uint64, allocated int64, linked bool) {
	allocated = fi.Size()
	name, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return
	}
	h, e := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if e != nil {
		return
	}
	defer windows.CloseHandle(h)
	// FILE_STANDARD_INFO begins with a 64-bit AllocationSize, including for sparse files.
	var standard [24]byte
	if windows.GetFileInformationByHandleEx(h, windows.FileStandardInfo, &standard[0], uint32(len(standard))) == nil {
		allocated = int64(binary.LittleEndian.Uint64(standard[:8]))
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) == nil {
		dev = uint64(info.VolumeSerialNumber)
		ino = uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
		linked = info.NumberOfLinks > 1
	}
	return
}
