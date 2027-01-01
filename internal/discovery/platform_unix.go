//go:build !windows

package discovery

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func setReuseAddrControl(network, address string, c syscall.RawConn) error {
	var sockErr error
	_ = c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	})
	return sockErr
}

func readARPNeighborIPs() []string {
	seen := map[string]bool{}
	var ips []string

	// Fast zero-subprocess Linux path: /proc/net/arp
	if data, err := os.ReadFile("/proc/net/arp"); err == nil {
		lines := strings.Split(string(data), "\n")
		for i := 1; i < len(lines); i++ {
			fields := strings.Fields(lines[i])
			if len(fields) >= 4 && fields[2] != "0x0" && fields[3] != "00:00:00:00:00:00" {
				ip := fields[0]
				if ipv4Re.MatchString(ip) && !seen[ip] {
					seen[ip] = true
					ips = append(ips, ip)
				}
			}
		}
		if len(ips) > 0 {
			return ips
		}
	}

	// Fallback for macOS / BSD / minimal containers: arp -an
	if out, err := exec.Command("arp", "-an").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "incomplete") {
				continue
			}
			m := ipv4Re.FindStringSubmatch(line)
			if len(m) > 1 && !seen[m[1]] {
				seen[m[1]] = true
				ips = append(ips, m[1])
			}
		}
	}
	return ips
}
