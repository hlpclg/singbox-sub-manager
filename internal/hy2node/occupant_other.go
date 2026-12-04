//go:build !linux

package hy2node

import "errors"

func defaultReadUDP4() ([]byte, error) { return nil, errors.New("procfs unavailable on non-linux") }
func defaultReadUDP6() ([]byte, error) { return nil, errors.New("procfs unavailable on non-linux") }

func defaultReadExe(pid int) (string, error) {
	return "", errors.New("procfs unavailable on non-linux")
}

func defaultOwnerByInode(inodes map[string]bool) (map[string][]int, error) {
	return nil, errors.New("procfs unavailable on non-linux")
}
