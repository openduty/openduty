//go:build linux || darwin

package probe

import "syscall"

func diskUsage(path string) (total, used, avail uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0, err
	}
	// Field types differ between Linux and macOS, so convert explicitly.
	bs := uint64(st.Bsize)
	total = uint64(st.Blocks) * bs
	free := uint64(st.Bfree) * bs
	avail = uint64(st.Bavail) * bs
	if free > total {
		free = total
	}
	return total, total - free, avail, nil
}

// inodeUsage returns a filesystem's inode count and how many are free.
func inodeUsage(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Files), uint64(st.Ffree), nil
}
