package api

import (
	"errors"

	"golang.org/x/sys/unix"
)

func (s *Server) ConfigureDiskMonitoring(path string) {
	s.monitorDiskPath = path
}

func filesystemAvailable(path string) (float64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	if stat.Blocks == 0 {
		return 0, errors.New("filesystem capacity unavailable")
	}
	return float64(stat.Bavail) / float64(stat.Blocks), nil
}
