package discovery

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"pc-share/internal/config"
)

const beaconMagic = "AETHERDESK_V1"

type Beacon struct {
	Magic       string `json:"magic"`
	DeviceID    string `json:"deviceId"`
	DeviceName  string `json:"deviceName"`
	Port        int    `json:"port"`
	Fingerprint string `json:"fingerprint"`
	OS          string `json:"os"`
}

type Peer struct {
	DeviceID         string    `json:"deviceId"`
	DeviceName       string    `json:"deviceName"`
	IP               string    `json:"ip"`
	Port             int       `json:"port"`
	Fingerprint      string    `json:"fingerprint"`
	ShortFingerprint string    `json:"shortFingerprint"`
	OS               string    `json:"os"`
	Trusted          bool      `json:"trusted"`
	LastSeen         time.Time `json:"lastSeen"`
}

type Service struct {
	cfg    *config.Config
	mu     sync.RWMutex
	peers  map[string]*Peer
	stopCh chan struct{}

	scanMu   sync.Mutex
	scanning bool
}

func New(cfg *config.Config) *Service {
	return &Service{
		cfg:    cfg,
		peers:  make(map[string]*Peer),
		stopCh: make(chan struct{}),
	}
}

func (s *Service) Start() {
	go s.listenLoop()
	go s.broadcastLoop()
	go s.startupGentleProbe()
	go s.cleanupLoop()
}

func (s *Service) Stop() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

func (s *Service) RegisterPeer(deviceID, deviceName, ip string, port int, fingerprint, osName string) {
	if deviceID == "" || deviceID == s.cfg.DeviceID || ip == "" {
		return
	}
	if port <= 0 {
		port = config.DefaultServicePort
	}
	if osName == "" {
		osName = "Windows"
	}
	s.mu.Lock()
	s.peers[deviceID] = &Peer{
		DeviceID:         deviceID,
		DeviceName:       deviceName,
		IP:               ip,
		Port:             port,
		Fingerprint:      fingerprint,
		ShortFingerprint: config.ShortFingerprint(fingerprint),
		OS:               osName,
		LastSeen:         time.Now(),
	}
	s.mu.Unlock()
	s.cfg.UpdateTrustedAddr(deviceID, ip, port)
}

func (s *Service) Peers() []Peer {
	s.mu.RLock()
	out := make([]Peer, 0, len(s.peers))
	for _, p := range s.peers {
		cp := *p
		cp.Trusted = s.cfg.IsTrusted(cp.DeviceID, cp.Fingerprint)
		out = append(out, cp)
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Trusted != out[j].Trusted {
			return out[i].Trusted
		}
		ni, nj := strings.ToLower(out[i].DeviceName), strings.ToLower(out[j].DeviceName)
		if ni != nj {
			return ni < nj
		}
		return out[i].IP < out[j].IP
	})
	return out
}

func (s *Service) makeBeaconBytes() ([]byte, error) {
	return json.Marshal(Beacon{
		Magic:       beaconMagic,
		DeviceID:    s.cfg.DeviceID,
		DeviceName:  s.cfg.GetDeviceName(),
		Port:        s.cfg.ServicePort,
		Fingerprint: s.cfg.Fingerprint(),
		OS:          "Windows",
	})
}

func (s *Service) listenLoop() {
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var sockErr error
			_ = c.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
			})
			return sockErr
		},
	}

	pc, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("0.0.0.0:%d", s.cfg.DiscoveryPort))
	if err != nil {
		return
	}
	defer pc.Close()

	go func() {
		<-s.stopCh
		_ = pc.Close()
	}()

	buf := make([]byte, 2048)
	for {
		n, raddr, err := pc.ReadFrom(buf)
		if err != nil {
			select {
			case <-s.stopCh:
				return
			default:
				time.Sleep(250 * time.Millisecond)
				continue
			}
		}
		udpAddr, ok := raddr.(*net.UDPAddr)
		if !ok {
			continue
		}
		var b Beacon
		if err := json.Unmarshal(buf[:n], &b); err != nil {
			continue
		}
		if b.Magic != beaconMagic || b.DeviceID == "" || b.DeviceID == s.cfg.DeviceID {
			continue
		}

		s.mu.RLock()
		_, existed := s.peers[b.DeviceID]
		s.mu.RUnlock()

		s.RegisterPeer(b.DeviceID, b.DeviceName, udpAddr.IP.String(), b.Port, b.Fingerprint, b.OS)

		if !existed {
			if reply, err := s.makeBeaconBytes(); err == nil {
				target := &net.UDPAddr{IP: udpAddr.IP, Port: s.cfg.DiscoveryPort}
				_, _ = pc.WriteTo(reply, target)
			}
		}
	}
}

type ifaceTarget struct {
	localIP   net.IP
	bcastAddr *net.UDPAddr
}

func (s *Service) broadcastLoop() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	sendOnce := func() {
		payload, err := s.makeBeaconBytes()
		if err != nil {
			return
		}
		for _, it := range interfaceBroadcastTargets(s.cfg.DiscoveryPort) {
			laddr := &net.UDPAddr{IP: it.localIP, Port: 0}
			conn, err := net.DialUDP("udp4", laddr, it.bcastAddr)
			if err != nil {
				continue
			}
			_, _ = conn.Write(payload)
			_ = conn.Close()
		}
		// Unicast heartbeat to already-discovered & trusted IPs (zero SYN flood!)
		seenIPs := map[string]bool{}
		s.mu.RLock()
		for _, p := range s.peers {
			seenIPs[p.IP] = true
		}
		s.mu.RUnlock()
		for _, td := range s.cfg.ListTrusted() {
			if td.LastIP != "" {
				seenIPs[td.LastIP] = true
			}
		}
		for ipStr := range seenIPs {
			ip := net.ParseIP(ipStr)
			if ip == nil {
				continue
			}
			conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: ip, Port: s.cfg.DiscoveryPort})
			if err != nil {
				continue
			}
			_, _ = conn.Write(payload)
			_ = conn.Close()
		}
	}

	sendOnce()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			sendOnce()
		}
	}
}

// startupGentleProbe checks ONLY trusted peer IPs and active OS ARP neighbors once on startup.
// Never blasts 254-IP SYN floods in the background (which trips home Wi-Fi router DoS protection!).
func (s *Service) startupGentleProbe() {
	select {
	case <-time.After(1200 * time.Millisecond):
	case <-s.stopCh:
		return
	}
	s.probeKnownAndARP()
}

func (s *Service) probeKnownAndARP() {
	localSet := map[string]bool{}
	prefixes := map[string]bool{}
	for _, ip := range LocalIPs() {
		localSet[ip] = true
		parts := strings.Split(ip, ".")
		if len(parts) == 4 {
			prefixes[parts[0]+"."+parts[1]+"."+parts[2]+"."] = true
		}
	}

	targets := map[string]int{}
	for _, td := range s.cfg.ListTrusted() {
		if td.LastIP != "" && !localSet[td.LastIP] {
			p := td.LastPort
			if p <= 0 {
				p = config.DefaultServicePort
			}
			targets[td.LastIP] = p
		}
	}
	for _, arpIP := range readARPNeighborIPs() {
		if localSet[arpIP] {
			continue
		}
		for pref := range prefixes {
			if strings.HasPrefix(arpIP, pref) && !strings.HasSuffix(arpIP, ".255") && !strings.HasSuffix(arpIP, ".1") {
				if _, exists := targets[arpIP]; !exists {
					targets[arpIP] = config.DefaultServicePort
				}
			}
		}
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for ip, port := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(ip string, port int) {
			defer wg.Done()
			defer func() { <-sem }()
			conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", ip, port), 350*time.Millisecond)
			if err != nil {
				return
			}
			_ = conn.Close()
			s.probePeerInfo(ip, port)
		}(ip, port)
	}
	wg.Wait()
}

var ipv4Re = regexp.MustCompile(`\b(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})\b`)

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

// ScanSubnetNow is called ONLY when the user explicitly clicks "Scan LAN".
// First checks trusted IPs & ARP neighbors (zero-flood), then gently paces remaining IPs if needed.
func (s *Service) ScanSubnetNow() {
	s.scanMu.Lock()
	if s.scanning {
		s.scanMu.Unlock()
		return
	}
	s.scanning = true
	s.scanMu.Unlock()
	defer func() {
		s.scanMu.Lock()
		s.scanning = false
		s.scanMu.Unlock()
	}()

	// Stage 1: Instant zero-flood trusted + ARP neighbor check
	s.probeKnownAndARP()
	s.mu.RLock()
	found := len(s.peers)
	s.mu.RUnlock()
	if found > 0 {
		return
	}

	// Stage 2: Gentle low-concurrency paced probe on real LAN interfaces only (max 10 concurrent -> router-safe)
	localIPs := LocalIPs()
	localSet := make(map[string]bool, len(localIPs))
	prefixes := make(map[string]bool)
	for _, ip := range localIPs {
		localSet[ip] = true
		parts := strings.Split(ip, ".")
		if len(parts) == 4 {
			prefixes[parts[0]+"."+parts[1]+"."+parts[2]] = true
		}
	}

	candidates := make([]string, 0, len(prefixes)*254)
	for pref := range prefixes {
		for host := 2; host <= 254; host++ {
			ip := fmt.Sprintf("%s.%d", pref, host)
			if !localSet[ip] {
				candidates = append(candidates, ip)
			}
		}
	}
	if len(candidates) == 0 {
		return
	}

	ch := make(chan string, len(candidates))
	for _, ip := range candidates {
		ch <- ip
	}
	close(ch)

	port := config.DefaultServicePort
	var wg sync.WaitGroup
	workers := 10
	if len(candidates) < workers {
		workers = len(candidates)
	}
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for ip := range ch {
				select {
				case <-s.stopCh:
					return
				default:
				}
				conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", ip, port), 220*time.Millisecond)
				if err != nil {
					continue
				}
				_ = conn.Close()
				s.probePeerInfo(ip, port)
			}
		}()
	}
	wg.Wait()
}

func (s *Service) probePeerInfo(ip string, port int) {
	var peerFP string
	cli := &http.Client{
		Timeout: 1500 * time.Millisecond,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS13,
				InsecureSkipVerify: true,
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCerts) > 0 {
						peerFP = config.CertFingerprint(rawCerts[0])
					}
					return nil
				},
			},
		},
	}
	resp, err := cli.Get(fmt.Sprintf("https://%s:%d/peer/info", ip, port))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var info struct {
		DeviceID    string `json:"deviceId"`
		DeviceName  string `json:"deviceName"`
		Fingerprint string `json:"fingerprint"`
		OS          string `json:"os"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return
	}
	if peerFP == "" {
		peerFP = info.Fingerprint
	}
	s.RegisterPeer(info.DeviceID, info.DeviceName, ip, port, peerFP, info.OS)
}

func (s *Service) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			now := time.Now()
			s.mu.Lock()
			for id, p := range s.peers {
				if now.Sub(p.LastSeen) > 30*time.Second {
					delete(s.peers, id)
				}
			}
			s.mu.Unlock()
		}
	}
}

func isVirtualInterface(name string) bool {
	low := strings.ToLower(name)
	for _, kw := range []string{"vethernet", "wsl", "hyper-v", "virtualbox", "vmware", "docker", "loopback", "tailscale", "zerotier", "hamachi", "bluetooth", "teredo", "isatap"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func interfaceBroadcastTargets(port int) []ifaceTarget {
	var out []ifaceTarget
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 || isVirtualInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() || len(ipNet.Mask) != 4 {
				continue
			}
			bcast := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				bcast[i] = ip4[i] | ^ipNet.Mask[i]
			}
			out = append(out,
				ifaceTarget{localIP: ip4, bcastAddr: &net.UDPAddr{IP: bcast, Port: port}},
				ifaceTarget{localIP: ip4, bcastAddr: &net.UDPAddr{IP: net.IPv4bcast, Port: port}},
			)
		}
	}
	return out
}

// LocalIPs returns real physical LAN/Wi-Fi IPv4 addresses (excluding virtual switches like WSL/Hyper-V).
func LocalIPs() []string {
	var ips []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 || isVirtualInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, ip4.String())
		}
	}
	sort.Strings(ips)
	return ips
}
