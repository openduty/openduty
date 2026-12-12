//go:build !linux && !darwin

package probe

import "fmt"

func diskUsage(path string) (total, used, avail uint64, err error) {
	return 0, 0, 0, fmt.Errorf("host disk checks are only supported on Linux and macOS agents")
}

func inodeUsage(path string) (total, free uint64, err error) {
	return 0, 0, fmt.Errorf("host inode checks are only supported on Linux and macOS agents")
}
