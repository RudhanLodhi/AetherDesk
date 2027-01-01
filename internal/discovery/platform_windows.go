//go:build windows

package discovery

import (
	"os/exec"
	"strings"
	"syscall"
)

func setReuseAddrControl(network, address string, c syscall.RawConn) error {
	var sockErr error
	_ = c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	})
	return sockErr
}

func readARPNeighborIPs() []string {
	cmd := exec.Command("arp", "-a")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var ips []string
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(strings.ToLower(line), "dynamic") {
			continue
		}
		m := ipv4Re.FindStringSubmatch(line)
		if len(m) > 1 && !seen[m[1]] {
			seen[m[1]] = true
			ips = append(ips, m[1])
		}
	}
	return ips
}
