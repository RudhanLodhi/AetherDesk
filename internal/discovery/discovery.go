package discovery

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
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
	go s.activeScanLoop()
	go s.cleanupLoop()
}

func (s *Service) Stop() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

// RegisterPeer records a discovered or incoming peer so both sides always see each other.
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
				time.Sleep(200 * time.Millisecond)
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

		// Check if this is a newly seen peer so we immediately unicast our beacon back!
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
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	sendOnce := func() {
		payload, err := s.makeBeaconBytes()
		if err != nil {
			return
		}
		// 1. Send per-interface bound broadcasts (fixes multi-NIC / VPN / WSL routing!)
		for _, it := range interfaceBroadcastTargets(s.cfg.DiscoveryPort) {
			laddr := &net.UDPAddr{IP: it.localIP, Port: 0}
			conn, err := net.DialUDP("udp4", laddr, it.bcastAddr)
			if err != nil {
				continue
			}
			_, _ = conn.Write(payload)
			_ = conn.Close()
		}
		// 2. Also unicast refresh to any already-known peers so flaky Wi-Fi broadcast never drops them
		s.mu.RLock()
		knownIPs := make([]string, 0, len(s.peers))
		for _, p := range s.peers {
			knownIPs = append(knownIPs, p.IP)
		}
		s.mu.RUnlock()
		for _, ipStr := range knownIPs {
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

// activeScanLoop periodically runs a fast TCP /peer/info scan on local /24 Wi-Fi subnets
// as a bulletproof fallback when UDP broadcasts are filtered by router or Windows Firewall.
func (s *Service) activeScanLoop() {
	// Run immediately shortly after startup, then every 12s when 0 peers found (or 45s otherwise)
	select {
	case <-time.After(1500 * time.Millisecond):
	case <-s.stopCh:
		return
	}
	s.ScanSubnetNow()

	ticker := time.NewTicker(12 * time.Second)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			ticks++
			s.mu.RLock()
			count := len(s.peers)
			s.mu.RUnlock()
			if count == 0 || ticks%4 == 0 {
				s.ScanSubnetNow()
			}
		}
	}
}

// ScanSubnetNow probes local /24 LAN subnets on TCP 47891 in parallel (< 600ms total).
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
		for host := 1; host <= 254; host++ {
			ip := fmt.Sprintf("%s.%d", pref, host)
			if !localSet[ip] {
				candidates = append(candidates, ip)
			}
		}
	}
	if len(candidates) == 0 {
		return
	}

	// Fast parallel TCP connect probe (64 workers, 350ms timeout -> ~1.2s worst case, <0.4s typical)
	ch := make(chan string, len(candidates))
	for _, ip := range candidates {
		ch <- ip
	}
	close(ch)

	port := config.DefaultServicePort
	var wg sync.WaitGroup
	workers := 64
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
				conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", ip, port), 320*time.Millisecond)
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
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			now := time.Now()
			s.mu.Lock()
			for id, p := range s.peers {
				// 25s grace period so brief Wi-Fi drops don't make discovered PCs disappear
				if now.Sub(p.LastSeen) > 25*time.Second {
					delete(s.peers, id)
				}
			}
			s.mu.Unlock()
		}
	}
}

func interfaceBroadcastTargets(port int) []ifaceTarget {
	var out []ifaceTarget
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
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

func LocalIPs() []string {
	var ips []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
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
