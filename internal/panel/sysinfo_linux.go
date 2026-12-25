package panel

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// diskSpace reports the free and total bytes of the disk holding path.
func diskSpace(path string) (free, total uint64) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil || st.Bsize <= 0 {
		return 0, 0
	}
	size := uint64(st.Bsize)
	return st.Bavail * size, st.Blocks * size
}

// memoryUse reports the service's memory and its MemoryHigh limit; 0 is unknown.
func memoryUse() (used, high uint64) {
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return 0, 0
	}
	_, path, ok := strings.Cut(strings.TrimSpace(string(raw)), "::")
	if !ok {
		return 0, 0
	}
	read := func(name string) uint64 {
		v, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", filepath.Clean("/"+path), name))
		if err != nil {
			return 0
		}
		n, _ := strconv.ParseUint(strings.TrimSpace(string(v)), 10, 64) // "max" is no limit
		return n
	}
	return read("memory.current"), read("memory.high")
}

// freeBind lets the panel listen before tailscaled has set up the address, so
// a reboot cannot leave it off.
func freeBind(_, _ string, c syscall.RawConn) error {
	var err error
	if ctl := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_FREEBIND, 1)
	}); ctl != nil {
		return ctl
	}
	return err
}
