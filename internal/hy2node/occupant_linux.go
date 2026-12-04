//go:build linux

package hy2node

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func defaultReadUDP4() ([]byte, error) { return os.ReadFile("/proc/net/udp") }
func defaultReadUDP6() ([]byte, error) { return os.ReadFile("/proc/net/udp6") }

func defaultReadExe(pid int) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}

// defaultOwnerByInode scans /proc/<pid>/fd for socket:[<inode>] targets
// matching any inode in inodes and returns the set of owning PIDs per inode.
func defaultOwnerByInode(inodes map[string]bool) (map[string][]int, error) {
	result := make(map[string][]int, len(inodes))
	procEntries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, e := range procEntries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := filepath.Join("/proc", e.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		seenForPID := make(map[string]bool)
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
				continue
			}
			inode := target[len("socket:[") : len(target)-1]
			if inodes[inode] && !seenForPID[inode] {
				seenForPID[inode] = true
				result[inode] = append(result[inode], pid)
			}
		}
	}
	return result, nil
}
