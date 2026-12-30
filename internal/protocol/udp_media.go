package protocol

import (
	"encoding/binary"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Ultra-Low-Latency Direct UDP Media Plane
//
// Keeps authentication, input, clipboard, and file transfers on TLS 1.3 TCP, while offloading
// high-frequency Video (0x05 H.264 / 0x01 MJPEG) and System Audio (0x04 IMA-ADPCM) onto direct
// MTU-safe UDP datagrams with zero head-of-line blocking and a lightweight 2-way handshake:
//
//   Viewer -> Host:  UDP_HELLO (0x10) [magic "AD"][0x10][0x00][sessionID 4B][nonce 4B]
//   Host -> Viewer:  UDP_ACK   (0x11) [magic "AD"][0x11][0x00][sessionID 4B][nonce 4B]
//
// Media datagram layout (14-byte header + up to 1340-byte payload, always <= 1354B UDP payload):
//   [0..2]   "AD" magic
//   [2]      pktType: 0x01=Video/Media fragment, 0x04=Audio, 0x10=HELLO, 0x11=ACK, 0x12=PLI, 0x13=PING, 0x14=PONG, 0x15=STATS
//   [3]      flags (bit 0 = keyframe / IDR)
//   [4..8]   uint32 BE mediaSessionID (issued during TLS 1.3 auth)
//   [8..12]  uint32 BE frameID (or ping timestamp / nonce)
//   [12]     uint8  fragIdx
//   [13]     uint8  fragCount
//   [14..]   payload
const (
	udpMagic0 = 'A'
	udpMagic1 = 'D'

	udpTypeMedia = 0x01
	udpTypeAudio = 0x04
	udpTypeHello = 0x10
	udpTypeAck   = 0x11
	udpTypePLI   = 0x12
	udpTypePing  = 0x13
	udpTypePong  = 0x14
	udpTypeStats = 0x15

	udpHeaderSize = 14
	udpMaxPayload = 1340 // Strictly below 1500-byte Ethernet/Wi-Fi MTU (zero IP fragmentation)
	udpMaxFrags   = 250  // Up to ~335 KB per fragmented frame
)

type UDPStats struct {
	RTTMs   uint16
	LossPct uint8
}

type udpPeerEntry struct {
	sessionID uint32
	addr      *net.UDPAddr
	frameSeq  uint32
	lastSeen  time.Time
	onPLI     func()
	onStats   func(UDPStats)
}

// UDPMediaServer runs on the host (same port number as ServicePort, on UDP) and serves
// direct low-latency video + audio datagrams to authenticated peer sessions.
type UDPMediaServer struct {
	conn *net.UDPConn
	port int

	mu       sync.RWMutex
	sessions map[uint32]*udpPeerEntry
	stopCh   chan struct{}
	closed   atomic.Bool
}

func NewUDPMediaServer(port int) (*UDPMediaServer, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port})
	if err != nil {
		return nil, err
	}
	_ = conn.SetWriteBuffer(1 * 1024 * 1024)
	_ = conn.SetReadBuffer(512 * 1024)

	actualPort := port
	if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		actualPort = ua.Port
	}
	s := &UDPMediaServer{
		conn:     conn,
		port:     actualPort,
		sessions: make(map[uint32]*udpPeerEntry),
		stopCh:   make(chan struct{}),
	}
	go s.readLoop()
	return s, nil
}

func (s *UDPMediaServer) Port() int {
	if s == nil {
		return 0
	}
	return s.port
}

func (s *UDPMediaServer) RegisterSession(sessionID uint32, onPLI func(), onStats func(UDPStats)) {
	if s == nil || sessionID == 0 {
		return
	}
	s.mu.Lock()
	s.sessions[sessionID] = &udpPeerEntry{
		sessionID: sessionID,
		onPLI:     onPLI,
		onStats:   onStats,
	}
	s.mu.Unlock()
}

func (s *UDPMediaServer) UnregisterSession(sessionID uint32) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.sessions, sessionID)
	s.mu.Unlock()
}

func (s *UDPMediaServer) IsReady(sessionID uint32) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	ent := s.sessions[sessionID]
	ok := ent != nil && ent.addr != nil && time.Since(ent.lastSeen) < 12*time.Second
	s.mu.RUnlock()
	return ok
}

func (s *UDPMediaServer) Stop() {
	if s == nil {
		return
	}
	if s.closed.CompareAndSwap(false, true) {
		close(s.stopCh)
		_ = s.conn.Close()
	}
}

func (s *UDPMediaServer) readLoop() {
	buf := make([]byte, 2048)
	for {
		n, remoteAddr, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if s.closed.Load() {
				return
			}
			continue
		}
		if n < udpHeaderSize || buf[0] != udpMagic0 || buf[1] != udpMagic1 {
			continue
		}
		pktType := buf[2]
		sessionID := binary.BigEndian.Uint32(buf[4:8])

		s.mu.Lock()
		ent := s.sessions[sessionID]
		if ent == nil {
			s.mu.Unlock()
			continue
		}
		ent.lastSeen = time.Now()
		if pktType == udpTypeHello || ent.addr == nil {
			cp := *remoteAddr
			ent.addr = &cp
		}
		onPLI := ent.onPLI
		onStats := ent.onStats
		s.mu.Unlock()

		switch pktType {
		case udpTypeHello:
			// Complete lightweight 2-way handshake immediately!
			var ack [udpHeaderSize]byte
			ack[0] = udpMagic0
			ack[1] = udpMagic1
			ack[2] = udpTypeAck
			binary.BigEndian.PutUint32(ack[4:8], sessionID)
			copy(ack[8:12], buf[8:12]) // echo nonce
			_, _ = s.conn.WriteToUDP(ack[:], remoteAddr)
		case udpTypePing:
			var pong [udpHeaderSize]byte
			pong[0] = udpMagic0
			pong[1] = udpMagic1
			pong[2] = udpTypePong
			binary.BigEndian.PutUint32(pong[4:8], sessionID)
			copy(pong[8:12], buf[8:12]) // echo client ms timestamp
			_, _ = s.conn.WriteToUDP(pong[:], remoteAddr)
		case udpTypePLI:
			if onPLI != nil {
				onPLI()
			}
		case udpTypeStats:
			if onStats != nil && n >= udpHeaderSize+3 {
				st := UDPStats{
					RTTMs:   binary.BigEndian.Uint16(buf[14:16]),
					LossPct: buf[16],
				}
				onStats(st)
			}
		}
	}
}

// SendFrame fragments and sends a video/media packet over UDP with gentle micro-burst pacing
// to avoid overflowing 2.4 GHz Wi-Fi NIC TX rings. Returns false if UDP is not active or frame too large.
func (s *UDPMediaServer) SendFrame(sessionID uint32, payload []byte, isKeyframe bool) bool {
	if s == nil || len(payload) == 0 {
		return false
	}
	fragCount := (len(payload) + udpMaxPayload - 1) / udpMaxPayload
	if fragCount > udpMaxFrags {
		return false
	}

	s.mu.RLock()
	ent := s.sessions[sessionID]
	if ent == nil || ent.addr == nil || time.Since(ent.lastSeen) > 12*time.Second {
		s.mu.RUnlock()
		return false
	}
	addr := ent.addr
	s.mu.RUnlock()

	frameID := atomic.AddUint32(&ent.frameSeq, 1)
	var flags byte
	if isKeyframe {
		flags = 0x01
	}

	var pkt [udpHeaderSize + udpMaxPayload]byte
	pkt[0] = udpMagic0
	pkt[1] = udpMagic1
	pkt[2] = udpTypeMedia
	pkt[3] = flags
	binary.BigEndian.PutUint32(pkt[4:8], sessionID)
	binary.BigEndian.PutUint32(pkt[8:12], frameID)
	pkt[13] = byte(fragCount)

	for i := 0; i < fragCount; i++ {
		start := i * udpMaxPayload
		end := start + udpMaxPayload
		if end > len(payload) {
			end = len(payload)
		}
		pkt[12] = byte(i)
		n := copy(pkt[udpHeaderSize:], payload[start:end])
		_, _ = s.conn.WriteToUDP(pkt[:udpHeaderSize+n], addr)

		// Smooth micro-burst pacing on large keyframes prevents 2.4 GHz Wi-Fi TX ring tail-drops
		if fragCount > 6 && (i&1) == 1 && i+1 < fragCount {
			time.Sleep(110 * time.Microsecond)
		}
	}
	return true
}

// SendAudio sends an unfragmented low-latency system audio datagram (0x04 IMA-ADPCM) directly over UDP.
func (s *UDPMediaServer) SendAudio(sessionID uint32, payload []byte) bool {
	if s == nil || len(payload) == 0 || len(payload) > udpMaxPayload {
		return false
	}
	s.mu.RLock()
	ent := s.sessions[sessionID]
	if ent == nil || ent.addr == nil || time.Since(ent.lastSeen) > 12*time.Second {
		s.mu.RUnlock()
		return false
	}
	addr := ent.addr
	s.mu.RUnlock()

	var pkt [udpHeaderSize + udpMaxPayload]byte
	pkt[0] = udpMagic0
	pkt[1] = udpMagic1
	pkt[2] = udpTypeAudio
	binary.BigEndian.PutUint32(pkt[4:8], sessionID)
	pkt[12] = 0
	pkt[13] = 1
	n := copy(pkt[udpHeaderSize:], payload)
	_, err := s.conn.WriteToUDP(pkt[:udpHeaderSize+n], addr)
	return err == nil
}

// --- Viewer-Side UDP Media Client ---

type reassemblySlot struct {
	frameID   uint32
	fragCount int
	gotCount  int
	isKey     bool
	createdAt time.Time
	frags     [][]byte
}

type UDPMediaClient struct {
	conn      *net.UDPConn
	sessionID uint32

	onMedia func(pkt []byte)
	onAudio func(pkt []byte)
	onRTT   func(rttMs int64, lossPct int)

	ready     atomic.Bool
	closed    atomic.Bool
	closeOnce sync.Once
	stopCh    chan struct{}

	statsMu         sync.Mutex
	lastCompletedID uint32
	framesComplete  int
	framesDropped   int
	lastRTTMs       int64
	lastPLIAt       time.Time
}

func StartUDPMediaClient(host string, udpPort int, sessionID uint32, onMedia func([]byte), onAudio func([]byte), onRTT func(int64, int)) (*UDPMediaClient, error) {
	if udpPort <= 0 || sessionID == 0 {
		return nil, nil
	}
	raddr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, itoa(udpPort)))
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUDP("udp4", nil, raddr)
	if err != nil {
		return nil, err
	}
	_ = conn.SetReadBuffer(1 * 1024 * 1024)
	_ = conn.SetWriteBuffer(256 * 1024)

	c := &UDPMediaClient{
		conn:      conn,
		sessionID: sessionID,
		onMedia:   onMedia,
		onAudio:   onAudio,
		onRTT:     onRTT,
		stopCh:    make(chan struct{}),
	}

	go c.readLoop()
	go c.handshakeAndPingLoop()
	return c, nil
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func (c *UDPMediaClient) IsReady() bool {
	return c != nil && c.ready.Load()
}

func (c *UDPMediaClient) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		close(c.stopCh)
		_ = c.conn.Close()
	})
}

func (c *UDPMediaClient) SendPLI() {
	if c == nil || !c.ready.Load() || c.closed.Load() {
		return
	}
	c.statsMu.Lock()
	if time.Since(c.lastPLIAt) < 500*time.Millisecond {
		c.statsMu.Unlock()
		return
	}
	c.lastPLIAt = time.Now()
	c.statsMu.Unlock()

	var pkt [udpHeaderSize]byte
	pkt[0] = udpMagic0
	pkt[1] = udpMagic1
	pkt[2] = udpTypePLI
	binary.BigEndian.PutUint32(pkt[4:8], c.sessionID)
	_, _ = c.conn.Write(pkt[:])
}

func (c *UDPMediaClient) sendHello() {
	var pkt [udpHeaderSize]byte
	pkt[0] = udpMagic0
	pkt[1] = udpMagic1
	pkt[2] = udpTypeHello
	binary.BigEndian.PutUint32(pkt[4:8], c.sessionID)
	binary.BigEndian.PutUint32(pkt[8:12], uint32(time.Now().UnixMilli()))
	_, _ = c.conn.Write(pkt[:])
}

func (c *UDPMediaClient) handshakeAndPingLoop() {
	// Rapid 2-way handshake retries (0ms, 80ms, 200ms, 450ms)
	for _, wait := range []time.Duration{0, 80 * time.Millisecond, 120 * time.Millisecond, 250 * time.Millisecond} {
		if wait > 0 {
			select {
			case <-c.stopCh:
				return
			case <-time.After(wait):
			}
		}
		if c.ready.Load() {
			break
		}
		c.sendHello()
	}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			if !c.ready.Load() {
				c.sendHello()
				continue
			}
			// Send UDP_PING for real-time media-plane RTT
			var ping [udpHeaderSize]byte
			ping[0] = udpMagic0
			ping[1] = udpMagic1
			ping[2] = udpTypePing
			binary.BigEndian.PutUint32(ping[4:8], c.sessionID)
			binary.BigEndian.PutUint32(ping[8:12], uint32(time.Now().UnixMilli()))
			_, _ = c.conn.Write(ping[:])

			// Send UDP_STATS feedback so host adapts H.264 bitrate cleanly
			c.statsMu.Lock()
			comp := c.framesComplete
			drop := c.framesDropped
			rtt := c.lastRTTMs
			c.framesComplete = 0
			c.framesDropped = 0
			c.statsMu.Unlock()

			var lossPct uint8
			if comp+drop > 0 {
				p := (drop * 100) / (comp + drop)
				if p > 100 {
					p = 100
				}
				lossPct = uint8(p)
			}
			var stats [udpHeaderSize + 3]byte
			stats[0] = udpMagic0
			stats[1] = udpMagic1
			stats[2] = udpTypeStats
			binary.BigEndian.PutUint32(stats[4:8], c.sessionID)
			if rtt < 0 {
				rtt = 0
			}
			if rtt > 65000 {
				rtt = 65000
			}
			binary.BigEndian.PutUint16(stats[14:16], uint16(rtt))
			stats[16] = lossPct
			_, _ = c.conn.Write(stats[:])

			if c.onRTT != nil {
				c.onRTT(rtt, int(lossPct))
			}
		}
	}
}

func (c *UDPMediaClient) readLoop() {
	buf := make([]byte, 2048)
	slots := make(map[uint32]*reassemblySlot, 4)

	for {
		n, err := c.conn.Read(buf)
		if err != nil {
			if c.closed.Load() {
				return
			}
			continue
		}
		if n < udpHeaderSize || buf[0] != udpMagic0 || buf[1] != udpMagic1 {
			continue
		}
		sid := binary.BigEndian.Uint32(buf[4:8])
		if sid != c.sessionID {
			continue
		}

		pktType := buf[2]
		switch pktType {
		case udpTypeAck:
			c.ready.Store(true)
		case udpTypePong:
			c.ready.Store(true)
			sent := binary.BigEndian.Uint32(buf[8:12])
			now := uint32(time.Now().UnixMilli())
			rtt := int64(now - sent)
			if rtt >= 0 && rtt < 5000 {
				c.statsMu.Lock()
				c.lastRTTMs = rtt
				c.statsMu.Unlock()
			}
		case udpTypeAudio:
			c.ready.Store(true)
			if c.onAudio != nil && n > udpHeaderSize {
				out := make([]byte, n-udpHeaderSize)
				copy(out, buf[udpHeaderSize:n])
				c.onAudio(out)
			}
		case udpTypeMedia:
			c.ready.Store(true)
			frameID := binary.BigEndian.Uint32(buf[8:12])
			fragIdx := int(buf[12])
			fragCount := int(buf[13])
			if fragCount <= 0 || fragIdx >= fragCount || n <= udpHeaderSize {
				continue
			}

			// Fast path: single-fragment frame (common for H.264 P-frames!)
			if fragCount == 1 {
				out := make([]byte, n-udpHeaderSize)
				copy(out, buf[udpHeaderSize:n])
				c.recordCompleteAndCheckGap(frameID, (buf[3]&0x01) != 0)
				if c.onMedia != nil {
					c.onMedia(out)
				}
				continue
			}

			c.statsMu.Lock()
			lastID := c.lastCompletedID
			c.statsMu.Unlock()
			if frameID <= lastID && lastID-frameID < 10000 {
				continue // Late fragment for an already-superseded frame
			}

			sl := slots[frameID]
			if sl == nil {
				// Evict stale incomplete frames (>120ms old or too many slots)
				now := time.Now()
				for k, old := range slots {
					if now.Sub(old.createdAt) > 120*time.Millisecond || len(slots) > 4 {
						delete(slots, k)
						c.statsMu.Lock()
						c.framesDropped++
						c.statsMu.Unlock()
						c.SendPLI()
					}
				}
				sl = &reassemblySlot{
					frameID:   frameID,
					fragCount: fragCount,
					isKey:     (buf[3] & 0x01) != 0,
					createdAt: now,
					frags:     make([][]byte, fragCount),
				}
				slots[frameID] = sl
			}

			if sl.frags[fragIdx] == nil {
				part := make([]byte, n-udpHeaderSize)
				copy(part, buf[udpHeaderSize:n])
				sl.frags[fragIdx] = part
				sl.gotCount++
			}

			if sl.gotCount == sl.fragCount {
				delete(slots, frameID)
				// Also discard any older incomplete slots immediately
				for k := range slots {
					if k < frameID {
						delete(slots, k)
						c.statsMu.Lock()
						c.framesDropped++
						c.statsMu.Unlock()
					}
				}
				total := 0
				for _, f := range sl.frags {
					total += len(f)
				}
				assembled := make([]byte, 0, total)
				for _, f := range sl.frags {
					assembled = append(assembled, f...)
				}
				c.recordCompleteAndCheckGap(frameID, sl.isKey)
				if c.onMedia != nil {
					c.onMedia(assembled)
				}
			}
		}
	}
}

func (c *UDPMediaClient) recordCompleteAndCheckGap(frameID uint32, isKey bool) {
	c.statsMu.Lock()
	gap := false
	if c.lastCompletedID > 0 && frameID > c.lastCompletedID+1 && !isKey {
		c.framesDropped += int(frameID - c.lastCompletedID - 1)
		gap = true
	}
	if frameID > c.lastCompletedID {
		c.lastCompletedID = frameID
	}
	c.framesComplete++
	c.statsMu.Unlock()

	if gap {
		// Ask host for an instant IDR keyframe on the next frame (zero TCP stall!)
		c.SendPLI()
	}
}
