package agent

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func localProjectVolume(base string) bool {
	name, err := windows.UTF16PtrFromString(base)
	if err != nil {
		return false
	}
	switch windows.GetDriveType(name) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
		return true
	}
	return false
}

func isProjectReparse(st os.FileInfo) bool {
	data, ok := st.Sys().(*syscall.Win32FileAttributeData)
	return !ok || data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
