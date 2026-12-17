//go:build !windows

package data

import (
	"fmt"
	"strings"
	"syscall"
)

// getDiskSpace queries the available and total bytes for the filesystem
// containing path using statfs(2).
func getDiskSpace(path string) (DiskSpaceStats, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "."
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(p, &stat); err != nil {
		return DiskSpaceStats{}, fmt.Errorf("disk space: statfs %s: %w", p, err)
	}
	blockSize := uint64(stat.Bsize)
	total := uint64(stat.Blocks) * blockSize
	free := uint64(stat.Bavail) * blockSize
	if free > total {
		free = total
	}
	return DiskSpaceStats{
		FreeBytes:  free,
		TotalBytes: total,
	}, nil
}
