//go:build windows

package data

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL             = syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceExWProc = kernel32DLL.NewProc("GetDiskFreeSpaceExW")
)

// getDiskSpace queries the available and total bytes for the volume containing
// path using the Win32 GetDiskFreeSpaceExW API.
func getDiskSpace(path string) (DiskSpaceStats, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "."
	}
	pathPtr, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return DiskSpaceStats{}, fmt.Errorf("disk space: invalid path %q: %w", p, err)
	}
	var (
		freeAvailableToCaller uint64
		totalNumberOfBytes    uint64
		totalNumberOfFree     uint64
	)
	result, _, callErr := getDiskFreeSpaceExWProc.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&freeAvailableToCaller)),
		uintptr(unsafe.Pointer(&totalNumberOfBytes)),
		uintptr(unsafe.Pointer(&totalNumberOfFree)),
	)
	if result == 0 {
		if errno, ok := callErr.(syscall.Errno); ok && errno != 0 {
			return DiskSpaceStats{}, fmt.Errorf("disk space: GetDiskFreeSpaceExW %s: %w", p, errno)
		}
		return DiskSpaceStats{}, fmt.Errorf("disk space: GetDiskFreeSpaceExW %s failed", p)
	}
	_ = totalNumberOfFree
	return DiskSpaceStats{
		FreeBytes:  freeAvailableToCaller,
		TotalBytes: totalNumberOfBytes,
	}, nil
}
