package hy2node

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// UDPSocket describes one bound UDP socket discovered from /proc/net/udp{,6}.
type UDPSocket struct {
	LocalAddr string // normalized IPv4 or IPv6 hex/text address
	Port      int
	Inode     string
	Proto     string // "udp" or "udp6"
}

// ParseProcNetUDP parses /proc/net/udp or /proc/net/udp6 content and returns
// all sockets bound to targetPort (compatible with IPv4 0.0.0.0, IPv6 ::
// dual-stack wildcard, loopback, or specific interface addresses, and multiple
// sockets on the same port).
func ParseProcNetUDP(content string, proto string, targetPort int) []UDPSocket {
	wantPortHex := fmt.Sprintf("%04X", targetPort)
	var out []UDPSocket
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if i == 0 {
			continue // skip header
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		local := fields[1]
		colon := strings.LastIndexByte(local, ':')
		if colon < 0 {
			continue
		}
		addrHex := local[:colon]
		portHex := strings.ToUpper(local[colon+1:])
		if portHex != wantPortHex {
			continue
		}
		// UDP listening/bound sockets appear with state 07 (TCP_CLOSE / unbound-peer UDP)
		// or 01 (established). For bound server sockets we accept state 07.
		stateHex := strings.ToUpper(fields[3])
		if stateHex != "07" {
			continue
		}
		inode := fields[9]
		if inode == "" || inode == "0" {
			continue
		}
		out = append(out, UDPSocket{
			LocalAddr: addrHex,
			Port:      targetPort,
			Inode:     inode,
			Proto:     proto,
		})
	}
	return out
}

// UDPGateDeps injects OS reads for VerifyUDPGate so tests are 100% deterministic.
type UDPGateDeps struct {
	ReadUDP4     func() ([]byte, error)
	ReadUDP6     func() ([]byte, error)
	OwnerByInode func(inodes map[string]bool) (map[string][]int, error)
	ReadExe      func(pid int) (string, error)
}

// VerifyUDPGate verifies spec §6.2 post-start gate:
//  1. ActiveState == "active" and mainPID > 0;
//  2. At least one UDP socket is bound on listenPort (IPv4, IPv6 ::, or both);
//  3. Every bound UDP socket on listenPort is owned exclusively by mainPID;
//  4. /proc/<mainPID>/exe matches expectedBin.
func VerifyUDPGate(activeState string, mainPID int, listenPort int, expectedBin string, deps UDPGateDeps) error {
	if activeState != "active" {
		return fmt.Errorf("proxyctl-hy2 ActiveState=%q, want \"active\"", activeState)
	}
	if mainPID <= 0 {
		return fmt.Errorf("proxyctl-hy2 MainPID=%d, want > 0", mainPID)
	}
	if listenPort < 1 || listenPort > 65535 {
		return fmt.Errorf("invalid listen port %d", listenPort)
	}
	if deps.ReadUDP4 == nil {
		deps.ReadUDP4 = defaultReadUDP4
	}
	if deps.ReadUDP6 == nil {
		deps.ReadUDP6 = defaultReadUDP6
	}
	if deps.OwnerByInode == nil {
		deps.OwnerByInode = defaultOwnerByInode
	}
	if deps.ReadExe == nil {
		deps.ReadExe = defaultReadExe
	}

	var sockets []UDPSocket
	b4, err4 := deps.ReadUDP4()
	if err4 != nil {
		return fmt.Errorf("read /proc/net/udp: %w", err4)
	}
	sockets = append(sockets, ParseProcNetUDP(string(b4), "udp", listenPort)...)

	b6, err6 := deps.ReadUDP6()
	if err6 != nil {
		// Only tolerate ENOENT on /proc/net/udp6 (hosts with IPv6 disabled).
		if !os.IsNotExist(err6) {
			return fmt.Errorf("read /proc/net/udp6: %w", err6)
		}
	} else {
		sockets = append(sockets, ParseProcNetUDP(string(b6), "udp6", listenPort)...)
	}
	if len(sockets) == 0 {
		return fmt.Errorf("no UDP socket bound on port %d", listenPort)
	}

	inodeSet := make(map[string]bool, len(sockets))
	for _, s := range sockets {
		inodeSet[s.Inode] = true
	}
	owners, err := deps.OwnerByInode(inodeSet)
	if err != nil {
		return fmt.Errorf("inspect UDP socket owners: %w", err)
	}
	for _, s := range sockets {
		pids := owners[s.Inode]
		if len(pids) == 0 {
			return fmt.Errorf("UDP port %d socket inode %s (%s) owner could not be determined", listenPort, s.Inode, s.Proto)
		}
		for _, pid := range pids {
			if pid != mainPID {
				return fmt.Errorf("UDP port %d socket inode %s (%s) owned by PID %d, want MainPID %d", listenPort, s.Inode, s.Proto, pid, mainPID)
			}
		}
	}

	exe, err := deps.ReadExe(mainPID)
	if err != nil {
		return fmt.Errorf("read /proc/%d/exe: %w", mainPID, err)
	}
	// Linux appends " (deleted)" if the binary was replaced; reject that too.
	if exe != expectedBin {
		return fmt.Errorf("MainPID %d exe=%q, want %q", mainPID, exe, expectedBin)
	}
	return nil
}

// ParseMainPID parses a systemctl show MainPID string.
func ParseMainPID(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty MainPID")
	}
	pid, err := strconv.Atoi(s)
	if err != nil || pid < 0 {
		return 0, fmt.Errorf("invalid MainPID %q", s)
	}
	return pid, nil
}
