package protocol

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"pc-share/internal/config"
	"pc-share/internal/transfer"
	"pc-share/internal/winapi"
)

type IncomingSessionInfo struct {
	SessionID   string    `json:"sessionId"`
	DeviceID    string    `json:"deviceId"`
	DeviceName  string    `json:"deviceName"`
	RemoteIP    string    `json:"remoteIp"`
	Fingerprint string    `json:"fingerprint"`
	Connected   time.Time `json:"connectedAt"`
	Streaming   bool      `json:"streaming"`
}

type ApprovalDecision struct {
	Allow bool
	Trust bool
}

type PeerServerCallbacks struct {
	OnApprovalRequest   func(req ApprovalRequest)
	OnApprovalCancelled func(approvalID string)
	OnPeerConnected     func(deviceID, deviceName, remoteIP, fingerprint string)
	OnClipboardRemote   func(msg ClipboardMsg)
	OnMediaFrame        func(fromDevice string, packet []byte)
	OnFileReceived      func(ev FileReceivedEvent)
	OnTransferOffer     func(req TransferOfferRequest)
	OnTransferProgress  func(ev transfer.ProgressEvent)
	OnSessionsChanged   func()
}

type peerSession struct {
	id          string
	token       string
	deviceID    string
	deviceName  string
	remoteIP    string
	fingerprint string
	connected   time.Time

	conn           *websocket.Conn
	writeMu        sync.Mutex
	udpSrv         *UDPMediaServer
	mediaSessionID uint32

	inputMu        sync.Mutex
	pressedKeys    map[string]bool
	pressedButtons map[int]bool

	streamMu       sync.Mutex
	streaming      bool
	monitorIndex   int
	quality        int
	fps            int
	scalePct       int
	codec          string // "h264" or "mjpeg"
	bitrateKbps    int
	bitrateScale   float64 // 0.35..1.0 adaptive congestion factor
	forceKeyframe  bool
	streamStop     chan struct{}

	audioMu      sync.Mutex
	audioEnabled bool
	audioStop    chan struct{}
}

func (ps *peerSession) sendJSON(msgType, reqID string, payload any) error {
	b, err := MarshalEnvelope(msgType, reqID, payload)
	if err != nil {
		return err
	}
	ps.writeMu.Lock()
	defer ps.writeMu.Unlock()
	_ = ps.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return ps.conn.WriteMessage(websocket.TextMessage, b)
}

func (ps *peerSession) sendBinary(data []byte) error {
	ps.writeMu.Lock()
	defer ps.writeMu.Unlock()
	_ = ps.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return ps.conn.WriteMessage(websocket.BinaryMessage, data)
}

func (ps *peerSession) recordKey(code string, down bool) {
	ps.inputMu.Lock()
	if down {
		ps.pressedKeys[code] = true
	} else {
		delete(ps.pressedKeys, code)
	}
	ps.inputMu.Unlock()
}

func (ps *peerSession) recordMouseBtn(btn int, down bool) {
	ps.inputMu.Lock()
	if down {
		ps.pressedButtons[btn] = true
	} else {
		delete(ps.pressedButtons, btn)
	}
	ps.inputMu.Unlock()
}

func (ps *peerSession) releaseAllInputs() {
	ps.inputMu.Lock()
	keys := make([]string, 0, len(ps.pressedKeys))
	for k := range ps.pressedKeys {
		keys = append(keys, k)
	}
	btns := make([]int, 0, len(ps.pressedButtons))
	for b := range ps.pressedButtons {
		btns = append(btns, b)
	}
	ps.pressedKeys = make(map[string]bool)
	ps.pressedButtons = make(map[int]bool)
	ps.inputMu.Unlock()

	for _, k := range keys {
		winapi.KeyEvent(k, false)
	}
	for _, b := range btns {
		winapi.MouseButtonUp(b)
	}
}

type failRecord struct {
	count int
	until time.Time
}

type PeerServer struct {
	cfg *config.Config
	cb  PeerServerCallbacks

	srv     *http.Server
	udpSrv  *UDPMediaServer
	xferMgr *transfer.Manager

	mu             sync.RWMutex
	sessions       map[string]*peerSession
	tokens         map[string]*peerSession
	approvals      map[string]chan ApprovalDecision
	transferOffers map[string]chan bool
	failLimits     map[string]*failRecord
	recentApproved map[string]time.Time // deviceID|fingerprint -> expiry (allows seamless auto-reconnect!)
}

func NewPeerServer(cfg *config.Config, cb PeerServerCallbacks) *PeerServer {
	return &PeerServer{
		cfg:            cfg,
		cb:             cb,
		xferMgr:        transfer.NewManager(cb.OnTransferProgress),
		sessions:       make(map[string]*peerSession),
		tokens:         make(map[string]*peerSession),
		approvals:      make(map[string]chan ApprovalDecision),
		transferOffers: make(map[string]chan bool),
		failLimits:     make(map[string]*failRecord),
		recentApproved: make(map[string]time.Time),
	}
}

func (s *PeerServer) ResolveTransferOffer(id string, allow bool) {
	s.mu.Lock()
	ch, ok := s.transferOffers[id]
	if ok {
		delete(s.transferOffers, id)
	}
	s.mu.Unlock()
	if ok {
		select {
		case ch <- allow:
		default:
		}
	}
}

func (s *PeerServer) awaitTransferOffer(ctx context.Context, ps *peerSession, transferID, fileName string, totalSize int64) bool {
	if s.cb.OnTransferOffer == nil {
		return true
	}
	offerID := randomHex(8)
	ch := make(chan bool, 1)
	s.mu.Lock()
	s.transferOffers[offerID] = ch
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.transferOffers, offerID)
		s.mu.Unlock()
	}()

	s.cb.OnTransferOffer(TransferOfferRequest{
		ID:         offerID,
		TransferID: transferID,
		FileName:   fileName,
		TotalSize:  totalSize,
		FromDevice: ps.deviceName,
		RemoteIP:   ps.remoteIP,
	})

	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	select {
	case allow := <-ch:
		return allow
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	}
}

func (s *PeerServer) isRecentlyApproved(deviceID, fingerprint string) bool {
	key := deviceID + "|" + fingerprint
	s.mu.RLock()
	exp, ok := s.recentApproved[key]
	s.mu.RUnlock()
	return ok && time.Now().Before(exp)
}

func (s *PeerServer) markRecentlyApproved(deviceID, fingerprint string) {
	key := deviceID + "|" + fingerprint
	s.mu.Lock()
	s.recentApproved[key] = time.Now().Add(15 * time.Minute)
	s.mu.Unlock()
}

var peerUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 256 * 1024,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

func (s *PeerServer) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/peer/ws", s.handleWS)
	mux.HandleFunc("/peer/upload", s.handleUpload)
	mux.HandleFunc("/peer/download", s.handleDownload)
	mux.HandleFunc("/peer/transfer/init", s.handleTransferInit)
	mux.HandleFunc("/peer/transfer/piece", s.handleTransferPiece)
	mux.HandleFunc("/peer/transfer/complete", s.handleTransferComplete)
	mux.HandleFunc("/peer/transfer/cancel", s.handleTransferCancel)
	mux.HandleFunc("/peer/info", s.handleInfo)

	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{s.cfg.TLSCert()},
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", s.cfg.ServicePort))
	if err != nil {
		// Automatically fall back to an available port if default port is busy (e.g., another app or older build running)
		ln, err = net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			return err
		}
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
			s.cfg.ServicePort = tcpAddr.Port
		}
	}
	tlsLn := tls.NewListener(ln, tlsCfg)

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	// Start direct UDP media plane on the same port number (gracefully falls back to TCP if blocked)
	if udpSrv, uErr := NewUDPMediaServer(s.cfg.ServicePort); uErr == nil {
		s.udpSrv = udpSrv
	}
	go func() {
		_ = s.srv.Serve(tlsLn)
	}()
	return nil
}

func (s *PeerServer) Stop() {
	s.DisconnectAll()
	if s.udpSrv != nil {
		s.udpSrv.Stop()
	}
	if s.xferMgr != nil {
		s.xferMgr.CloseAll()
	}
	if s.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(ctx)
	}
}

func (s *PeerServer) ListSessions() []IncomingSessionInfo {
	s.mu.RLock()
	out := make([]IncomingSessionInfo, 0, len(s.sessions))
	for _, ps := range s.sessions {
		ps.streamMu.Lock()
		st := ps.streaming
		ps.streamMu.Unlock()
		out = append(out, IncomingSessionInfo{
			SessionID:   ps.id,
			DeviceID:    ps.deviceID,
			DeviceName:  ps.deviceName,
			RemoteIP:    ps.remoteIP,
			Fingerprint: ps.fingerprint,
			Connected:   ps.connected,
			Streaming:   st,
		})
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].Connected.Before(out[j].Connected)
	})
	return out
}

func (s *PeerServer) DisconnectAll() {
	s.mu.Lock()
	list := make([]*peerSession, 0, len(s.sessions))
	for _, ps := range s.sessions {
		list = append(list, ps)
	}
	s.sessions = make(map[string]*peerSession)
	s.tokens = make(map[string]*peerSession)
	s.mu.Unlock()

	for _, ps := range list {
		ps.stopStream()
		ps.stopAudio()
		ps.releaseAllInputs()
		_ = ps.conn.Close()
	}
	if s.cb.OnSessionsChanged != nil {
		s.cb.OnSessionsChanged()
	}
}

func (s *PeerServer) DisconnectSession(sessionID string) {
	s.mu.Lock()
	ps, ok := s.sessions[sessionID]
	if ok {
		delete(s.sessions, sessionID)
		delete(s.tokens, ps.token)
	}
	s.mu.Unlock()
	if ok {
		ps.stopStream()
		ps.stopAudio()
		ps.releaseAllInputs()
		_ = ps.conn.Close()
		if s.cb.OnSessionsChanged != nil {
			s.cb.OnSessionsChanged()
		}
	}
}

// NotifyControlState pushes real-time remote-control state changes (e.g. host pressed Ctrl+Alt+P)
// and immediately releases any held keys/mouse buttons when control is revoked.
func (s *PeerServer) NotifyControlState(allowed bool) {
	msg := ControlStateMsg{Allowed: allowed}
	if allowed {
		msg.Message = "Host restored remote control."
	} else {
		msg.Message = "Host took back control (View-Only) — press Ctrl+Alt+P on host to re-enable."
	}
	s.mu.RLock()
	list := make([]*peerSession, 0, len(s.sessions))
	for _, ps := range s.sessions {
		list = append(list, ps)
	}
	s.mu.RUnlock()
	for _, ps := range list {
		if !allowed {
			ps.releaseAllInputs()
		}
		_ = ps.sendJSON("control_state", "", msg)
	}
}

func (s *PeerServer) ResolveApproval(approvalID string, allow, trust bool) {
	s.mu.Lock()
	ch, ok := s.approvals[approvalID]
	if ok {
		delete(s.approvals, approvalID)
	}
	s.mu.Unlock()
	if ok {
		select {
		case ch <- ApprovalDecision{Allow: allow, Trust: trust}:
		default:
		}
	}
}

func (s *PeerServer) BroadcastClipboard(msg ClipboardMsg) {
	st := s.cfg.GetSettings()
	if (msg.Kind == "text" && !st.SyncClipboardText) || (msg.Kind == "image" && !st.SyncClipboardImage) {
		return
	}
	s.mu.RLock()
	list := make([]*peerSession, 0, len(s.sessions))
	for _, ps := range s.sessions {
		list = append(list, ps)
	}
	s.mu.RUnlock()
	for _, ps := range list {
		_ = ps.sendJSON("clipboard_sync", "", msg)
	}
}

func (s *PeerServer) BroadcastMedia(packet []byte) {
	if len(packet) == 0 {
		return
	}
	s.mu.RLock()
	list := make([]*peerSession, 0, len(s.sessions))
	for _, ps := range s.sessions {
		list = append(list, ps)
	}
	s.mu.RUnlock()
	for _, ps := range list {
		_ = ps.sendBinary(packet)
	}
}

func (s *PeerServer) handleInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"app":              config.AppName,
		"version":          config.AppVersion,
		"deviceId":         s.cfg.DeviceID,
		"deviceName":       s.cfg.GetDeviceName(),
		"fingerprint":      s.cfg.Fingerprint(),
		"shortFingerprint": config.ShortFingerprint(s.cfg.Fingerprint()),
		"os":               "Windows",
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *PeerServer) isRateLimited(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.failLimits[ip]
	if !ok {
		return false
	}
	if time.Now().After(rec.until) {
		delete(s.failLimits, ip)
		return false
	}
	return rec.count >= 5
}

func (s *PeerServer) recordAuthFail(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.failLimits[ip]
	if !ok || time.Now().After(rec.until) {
		s.failLimits[ip] = &failRecord{count: 1, until: time.Now().Add(60 * time.Second)}
		return
	}
	rec.count++
	rec.until = time.Now().Add(60 * time.Second)
}

func (s *PeerServer) handleWS(w http.ResponseWriter, r *http.Request) {
	remoteIP, _, _ := net.SplitHostPort(r.RemoteAddr)
	if remoteIP == "" {
		remoteIP = r.RemoteAddr
	}
	if s.isRateLimited(remoteIP) {
		http.Error(w, "too many failed attempts, try again in 60s", http.StatusTooManyRequests)
		return
	}

	conn, err := peerUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(16 * 1024 * 1024)

	ps := &peerSession{
		id:             randomHex(8),
		token:          randomHex(24),
		remoteIP:       remoteIP,
		connected:      time.Now(),
		conn:           conn,
		udpSrv:         s.udpSrv,
		mediaSessionID: randomUint32NonZero(),
		pressedKeys:    make(map[string]bool),
		pressedButtons: make(map[int]bool),
		quality:        s.cfg.GetSettings().DefaultQuality,
		fps:            s.cfg.GetSettings().DefaultFPS,
		scalePct:       100,
		codec:          "h264",
		bitrateKbps:    5000,
		bitrateScale:   1.0,
	}

	// Step 1: Send auth challenge
	nonce := randomHex(24)
	monitors := winapi.ListMonitors()
	if err := ps.sendJSON("auth_challenge", "", AuthChallenge{
		Nonce:       nonce,
		DeviceID:    s.cfg.DeviceID,
		DeviceName:  s.cfg.GetDeviceName(),
		Fingerprint: s.cfg.Fingerprint(),
		Monitors:    monitors,
	}); err != nil {
		return
	}

	// Step 2: Receive auth response
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "auth_response" {
		return
	}
	var resp AuthResponse
	if err := json.Unmarshal(env.Payload, &resp); err != nil {
		return
	}

	trusted := s.cfg.IsTrusted(resp.DeviceID, resp.Fingerprint)
	recentlyOK := s.isRecentlyApproved(resp.DeviceID, resp.Fingerprint)
	pinOK := VerifyAuthHMAC(s.cfg.GetPIN(), nonce, s.cfg.Fingerprint(), resp.DeviceID, resp.HMAC)

	if !trusted && !recentlyOK && !pinOK {
		s.recordAuthFail(remoteIP)
		_ = ps.sendJSON("auth_result", "", AuthResult{
			OK:    false,
			Error: "Invalid PIN. Check the 6-digit Pair PIN on the target PC.",
		})
		return
	}

	// Single dedicated reader goroutine for the remainder of the connection lifecycle
	// (avoids concurrent gorilla/websocket reads while allowing instant disconnect detection during approval).
	type wsReadMsg struct {
		mt   int
		data []byte
		err  error
	}
	readCh := make(chan wsReadMsg, 8)
	_ = conn.SetReadDeadline(time.Time{})
	go func() {
		defer close(readCh)
		for {
			mt, data, err := conn.ReadMessage()
			readCh <- wsReadMsg{mt: mt, data: data, err: err}
			if err != nil {
				return
			}
		}
	}()

	// Interactive approval for untrusted devices unless AutoAcceptWithPIN or recently approved (auto-reconnect!)
	if !trusted && !recentlyOK && !s.cfg.GetSettings().AutoAcceptWithPIN && s.cb.OnApprovalRequest != nil {
		_ = ps.sendJSON("auth_result", "", AuthResult{
			OK:              false,
			PendingApproval: true,
		})

		reqID := randomHex(8)
		ch := make(chan ApprovalDecision, 1)
		s.mu.Lock()
		s.approvals[reqID] = ch
		s.mu.Unlock()

		s.cb.OnApprovalRequest(ApprovalRequest{
			ID:          reqID,
			DeviceID:    resp.DeviceID,
			DeviceName:  resp.DeviceName,
			RemoteIP:    remoteIP,
			Fingerprint: resp.Fingerprint,
			ShortFP:     config.ShortFingerprint(resp.Fingerprint),
		})

		cleanupApproval := func(notifyCancel bool) {
			s.mu.Lock()
			delete(s.approvals, reqID)
			s.mu.Unlock()
			if notifyCancel && s.cb.OnApprovalCancelled != nil {
				s.cb.OnApprovalCancelled(reqID)
			}
		}

		approveTimer := time.NewTimer(60 * time.Second)
	waitApproval:
		for {
			select {
			case dec := <-ch:
				approveTimer.Stop()
				cleanupApproval(false)
				if !dec.Allow {
					_ = ps.sendJSON("auth_result", "", AuthResult{
						OK:    false,
						Error: "Connection declined on target PC.",
					})
					return
				}
				if dec.Trust {
					s.cfg.TrustDevice(resp.DeviceID, resp.DeviceName, resp.Fingerprint)
					trusted = true
				}
				break waitApproval
			case rr, ok := <-readCh:
				if !ok || rr.err != nil {
					approveTimer.Stop()
					cleanupApproval(true)
					return
				}
			case <-approveTimer.C:
				cleanupApproval(true)
				_ = ps.sendJSON("auth_result", "", AuthResult{
					OK:    false,
					Error: "Approval timed out on target PC.",
				})
				return
			}
		}
	}

	s.markRecentlyApproved(resp.DeviceID, resp.Fingerprint)

	ps.deviceID = resp.DeviceID
	ps.deviceName = resp.DeviceName
	ps.fingerprint = resp.Fingerprint
	if ps.deviceName == "" {
		ps.deviceName = remoteIP
	}

	s.mu.Lock()
	s.sessions[ps.id] = ps
	s.tokens[ps.token] = ps
	s.mu.Unlock()
	if s.cb.OnPeerConnected != nil {
		s.cb.OnPeerConnected(ps.deviceID, ps.deviceName, ps.remoteIP, ps.fingerprint)
	}
	if s.cb.OnSessionsChanged != nil {
		s.cb.OnSessionsChanged()
	}

	defer func() {
		ps.stopStream()
		ps.stopAudio()
		ps.releaseAllInputs()
		if s.udpSrv != nil {
			s.udpSrv.UnregisterSession(ps.mediaSessionID)
		}
		s.mu.Lock()
		delete(s.sessions, ps.id)
		delete(s.tokens, ps.token)
		s.mu.Unlock()
		if s.cb.OnSessionsChanged != nil {
			s.cb.OnSessionsChanged()
		}
	}()

	settings := s.cfg.GetSettings()
	udpPort := 0
	if s.udpSrv != nil && settings.UseDirectUDP {
		udpPort = s.udpSrv.Port()
		s.udpSrv.RegisterSession(
			ps.mediaSessionID,
			func() {
				ps.streamMu.Lock()
				ps.forceKeyframe = true
				ps.streamMu.Unlock()
			},
			func(st UDPStats) {
				ps.onUDPStats(st)
			},
		)
	}
	_ = ps.sendJSON("auth_result", "", AuthResult{
		OK:             true,
		Trusted:        trusted,
		SessionToken:   ps.token,
		UDPPort:        udpPort,
		MediaSessionID: ps.mediaSessionID,
		Monitors:       winapi.ListMonitors(),
		Capabilities: Capabilities{
			CanControl:     settings.AllowRemoteControl,
			CanClipboard:   settings.SyncClipboardText || settings.SyncClipboardImage,
			CanFiles:       settings.AllowFileTransfer,
			FileAccessMode: settings.FileAccessMode,
			CanMic:         settings.AllowMicBridge,
			CanCamera:      settings.AllowCameraBridge,
			ReceiveFolder:  settings.ReceiveFolder,
		},
	})

	// Step 3: Main message loop with 45s idle/keepalive watchdog (rides out brief Wi-Fi drops)
	idleTimer := time.NewTimer(45 * time.Second)
	defer idleTimer.Stop()
	for {
		select {
		case rr, ok := <-readCh:
			if !ok || rr.err != nil {
				return
			}
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(45 * time.Second)
			if rr.mt == websocket.BinaryMessage {
				if len(rr.data) > 1 && s.cb.OnMediaFrame != nil {
					st := s.cfg.GetSettings()
					if (rr.data[0] == 0x02 && st.AllowMicBridge) || (rr.data[0] == 0x03 && st.AllowCameraBridge) {
						s.cb.OnMediaFrame(ps.deviceName, rr.data)
					}
				}
				continue
			}
			if rr.mt != websocket.TextMessage {
				continue
			}
			var m Envelope
			if err := json.Unmarshal(rr.data, &m); err != nil {
				continue
			}
			s.handleMessage(ps, m)
		case <-idleTimer.C:
			return
		}
	}
}

func (s *PeerServer) handleMessage(ps *peerSession, m Envelope) {
	settings := s.cfg.GetSettings()
	switch m.Type {
	case "ping":
		var p PingMsg
		_ = json.Unmarshal(m.Payload, &p)
		_ = ps.sendJSON("pong", m.ReqID, p)

	case "stream_config":
		var sc StreamConfig
		if err := json.Unmarshal(m.Payload, &sc); err != nil {
			return
		}
		if !settings.AllowViewOnly && !settings.AllowRemoteControl {
			ps.stopStream()
			return
		}
		ps.updateStream(sc)
		if s.cb.OnSessionsChanged != nil {
			s.cb.OnSessionsChanged()
		}

	case "audio_config":
		var ac AudioConfig
		if err := json.Unmarshal(m.Payload, &ac); err != nil {
			return
		}
		if !settings.AllowViewOnly && !settings.AllowRemoteControl {
			ps.stopAudio()
			return
		}
		ps.updateAudio(ac.Enabled)

	case "request_keyframe":
		ps.streamMu.Lock()
		ps.forceKeyframe = true
		ps.streamMu.Unlock()

	case "release_all_keys":
		ps.releaseAllInputs()

	case "input_mouse_move":
		if !settings.AllowRemoteControl {
			return
		}
		var mm MouseMoveMsg
		if json.Unmarshal(m.Payload, &mm) == nil {
			mon := ps.currentMonitor()
			winapi.MoveMouseNormalized(mon, mm.NX, mm.NY)
		}

	case "input_mouse_rel":
		if !settings.AllowRemoteControl {
			return
		}
		var mr MouseRelMsg
		if json.Unmarshal(m.Payload, &mr) == nil {
			winapi.MoveMouseRelative(mr.DX, mr.DY)
		}

	case "input_mouse_btn":
		if !settings.AllowRemoteControl {
			return
		}
		var mb MouseBtnMsg
		if json.Unmarshal(m.Payload, &mb) == nil {
			mon := ps.currentMonitor()
			ps.recordMouseBtn(mb.Button, mb.Down)
			winapi.MouseButton(mon, mb.NX, mb.NY, mb.Button, mb.Down)
		}

	case "input_mouse_wheel":
		if !settings.AllowRemoteControl {
			return
		}
		var mw MouseWheelMsg
		if json.Unmarshal(m.Payload, &mw) == nil {
			winapi.MouseWheel(mw.DX, mw.DY)
		}

	case "input_key":
		if !settings.AllowRemoteControl {
			return
		}
		var km KeyMsg
		if json.Unmarshal(m.Payload, &km) == nil {
			ps.recordKey(km.Code, km.Down)
			winapi.KeyEvent(km.Code, km.Down)
		}

	case "input_combo":
		if !settings.AllowRemoteControl {
			return
		}
		var cm ComboMsg
		if json.Unmarshal(m.Payload, &cm) == nil {
			winapi.SendKeyCombo(cm.Codes)
		}

	case "input_text":
		if !settings.AllowRemoteControl {
			return
		}
		var tm TextMsg
		if json.Unmarshal(m.Payload, &tm) == nil {
			winapi.TypeUnicode(tm.Text)
		}

	case "clipboard_sync":
		var cm ClipboardMsg
		if json.Unmarshal(m.Payload, &cm) == nil && s.cb.OnClipboardRemote != nil {
			if (cm.Kind == "text" && !settings.SyncClipboardText) || (cm.Kind == "image" && !settings.SyncClipboardImage) {
				return
			}
			cm.FromDevice = ps.deviceName
			s.cb.OnClipboardRemote(cm)
		}

	case "fs_list_req":
		if !settings.AllowFileTransfer {
			_ = ps.sendJSON("fs_list_resp", m.ReqID, FSListResp{Error: "File transfer disabled on target PC"})
			return
		}
		var req FSListReq
		_ = json.Unmarshal(m.Payload, &req)
		resp := listLocalDirectory(req.Path, settings)
		_ = ps.sendJSON("fs_list_resp", m.ReqID, resp)

	case "fs_mkdir_req":
		if !settings.AllowFileTransfer {
			_ = ps.sendJSON("fs_mkdir_resp", m.ReqID, FSMkdirResp{OK: false, Error: "File transfer disabled"})
			return
		}
		var req FSMkdirReq
		_ = json.Unmarshal(m.Payload, &req)
		if req.Path == "" {
			_ = ps.sendJSON("fs_mkdir_resp", m.ReqID, FSMkdirResp{OK: false, Error: "Empty path"})
			return
		}
		if !isPathAllowedForBrowse(req.Path, settings) {
			_ = ps.sendJSON("fs_mkdir_resp", m.ReqID, FSMkdirResp{OK: false, Error: "Access denied by host file sharing policy"})
			return
		}
		if err := os.MkdirAll(req.Path, 0755); err != nil {
			_ = ps.sendJSON("fs_mkdir_resp", m.ReqID, FSMkdirResp{OK: false, Error: err.Error()})
			return
		}
		_ = ps.sendJSON("fs_mkdir_resp", m.ReqID, FSMkdirResp{OK: true})
	}
}

func (ps *peerSession) currentMonitor() winapi.Monitor {
	mons := winapi.ListMonitors()
	if len(mons) == 0 {
		return winapi.Monitor{Width: 1920, Height: 1080}
	}
	ps.streamMu.Lock()
	idx := ps.monitorIndex
	ps.streamMu.Unlock()
	if idx < 0 || idx >= len(mons) {
		idx = 0
	}
	return mons[idx]
}

func (ps *peerSession) stopAudio() {
	ps.audioMu.Lock()
	defer ps.audioMu.Unlock()
	ps.audioEnabled = false
	if ps.audioStop != nil {
		close(ps.audioStop)
		ps.audioStop = nil
	}
}

func randomUint32NonZero() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	v := binary.BigEndian.Uint32(b[:])
	if v == 0 {
		v = 0xA37E5D01
	}
	return v
}

func (ps *peerSession) onUDPStats(st UDPStats) {
	ps.streamMu.Lock()
	defer ps.streamMu.Unlock()
	if st.LossPct >= 3 || st.RTTMs > 45 {
		// Step down H.264 bitrate smoothly to prevent Wi-Fi bufferbloat
		ps.bitrateScale *= 0.82
		if ps.bitrateScale < 0.35 {
			ps.bitrateScale = 0.35
		}
	} else if st.LossPct == 0 && st.RTTMs < 22 && ps.bitrateScale < 1.0 {
		ps.bitrateScale += 0.06
		if ps.bitrateScale > 1.0 {
			ps.bitrateScale = 1.0
		}
	}
}

func (ps *peerSession) sendMediaPacket(pkt []byte, isKeyframe bool) (usedUDP bool, err error) {
	if ps.udpSrv != nil && ps.udpSrv.SendFrame(ps.mediaSessionID, pkt, isKeyframe) {
		return true, nil
	}
	return false, ps.sendBinary(pkt)
}

func (ps *peerSession) sendAudioPacket(pkt []byte) error {
	if ps.udpSrv != nil && ps.udpSrv.SendAudio(ps.mediaSessionID, pkt) {
		return nil
	}
	return ps.sendBinary(pkt)
}

func (ps *peerSession) updateAudio(enabled bool) {
	ps.audioMu.Lock()
	if !enabled {
		ps.audioEnabled = false
		if ps.audioStop != nil {
			close(ps.audioStop)
			ps.audioStop = nil
		}
		ps.audioMu.Unlock()
		return
	}
	if ps.audioEnabled && ps.audioStop != nil {
		ps.audioMu.Unlock()
		return
	}
	ps.audioEnabled = true
	stopCh := make(chan struct{})
	ps.audioStop = stopCh
	ps.audioMu.Unlock()

	go func() {
		err := winapi.StreamSystemAudio(stopCh, func(pkt []byte) {
			if err := ps.sendAudioPacket(pkt); err != nil {
				ps.stopAudio()
			}
		})
		if err != nil {
			ps.stopAudio()
		}
	}()
}

func (ps *peerSession) stopStream() {
	ps.streamMu.Lock()
	defer ps.streamMu.Unlock()
	ps.streaming = false
	if ps.streamStop != nil {
		close(ps.streamStop)
		ps.streamStop = nil
	}
}

func (ps *peerSession) updateStream(sc StreamConfig) {
	ps.streamMu.Lock()
	if sc.Quality >= 30 && sc.Quality <= 95 {
		ps.quality = sc.Quality
	}
	if sc.FPS >= 5 && sc.FPS <= 60 {
		ps.fps = sc.FPS
	}
	if sc.ScalePct == 50 || sc.ScalePct == 75 || sc.ScalePct == 100 {
		if sc.ScalePct != ps.scalePct {
			ps.scalePct = sc.ScalePct
			ps.forceKeyframe = true
		}
	}
	if sc.Codec == "h264" || sc.Codec == "mjpeg" {
		if sc.Codec != ps.codec {
			ps.codec = sc.Codec
			ps.forceKeyframe = true
		}
	}
	if sc.BitrateKbps >= 500 && sc.BitrateKbps <= 20000 {
		ps.bitrateKbps = sc.BitrateKbps
		ps.bitrateScale = 1.0
	}
	if sc.MonitorIndex != ps.monitorIndex {
		ps.monitorIndex = sc.MonitorIndex
		ps.forceKeyframe = true
	}
	if sc.ForceKeyframe {
		ps.forceKeyframe = true
	}

	if !sc.Streaming {
		ps.streaming = false
		if ps.streamStop != nil {
			close(ps.streamStop)
			ps.streamStop = nil
		}
		ps.streamMu.Unlock()
		return
	}

	alreadyRunning := ps.streaming && ps.streamStop != nil
	if !alreadyRunning {
		ps.streaming = true
		ps.forceKeyframe = true
		stopCh := make(chan struct{})
		ps.streamStop = stopCh
		ps.streamMu.Unlock()
		go ps.streamLoop(stopCh)
		return
	}
	ps.streamMu.Unlock()
}

func (ps *peerSession) streamLoop(stopCh chan struct{}) {
	defer func() {
		if r := recover(); r != nil {
			// Never let a screen-capture panic crash the host process
			_ = r
		}
	}()
	capturer := winapi.NewScreenCapturer()
	defer capturer.Close()

	var h264Enc *winapi.H264Encoder
	defer func() {
		if h264Enc != nil {
			h264Enc.Close()
		}
	}()

	h264Failed := false
	sentInitial := false
	unavailableNotified := false
	dynQuality := 0
	var appliedBitrate uint32

	for {
		select {
		case <-stopCh:
			return
		default:
		}

		start := time.Now()
		ps.streamMu.Lock()
		fps := ps.fps
		targetQuality := ps.quality
		scalePct := ps.scalePct
		codec := ps.codec
		targetBitrateKbps := ps.bitrateKbps
		bScale := ps.bitrateScale
		forceKF := ps.forceKeyframe
		ps.forceKeyframe = false
		ps.streamMu.Unlock()

		if fps < 5 {
			fps = 15
		}
		if scalePct == 0 {
			scalePct = 100
		}
		if targetBitrateKbps <= 0 {
			targetBitrateKbps = 5000
		}
		if bScale <= 0 {
			bScale = 1.0
		}
		if dynQuality == 0 || dynQuality > targetQuality {
			dynQuality = targetQuality
		}

		mon := ps.currentMonitor()
		useH264 := codec == "h264" && !h264Failed

		var pkt []byte
		var isKey bool
		var err error

		if useH264 {
			pix, w, h, stride, isRGBA, capErr := capturer.CaptureRawFrame(mon, forceKF || !sentInitial)
			err = capErr
			if err == nil && len(pix) > 0 {
				encW := ((w * scalePct) / 100) &^ 1
				encH := ((h * scalePct) / 100) &^ 1
				effBitrate := uint32(float64(targetBitrateKbps) * 1000.0 * bScale)
				if effBitrate < 500_000 {
					effBitrate = 500_000
				}
				if h264Enc == nil || h264Enc.Width != encW || h264Enc.Height != encH || h264Enc.FPS != fps {
					if h264Enc != nil {
						h264Enc.Close()
						h264Enc = nil
					}
					newEnc, encErr := winapi.NewH264Encoder(encW, encH, fps, effBitrate)
					if encErr != nil {
						h264Failed = true
						useH264 = false
					} else {
						h264Enc = newEnc
						appliedBitrate = effBitrate
						forceKF = true
					}
				} else if appliedBitrate != effBitrate {
					diff := int64(effBitrate) - int64(appliedBitrate)
					if diff < 0 {
						diff = -diff
					}
					if diff >= 250_000 {
						h264Enc.SetBitrate(effBitrate)
						appliedBitrate = effBitrate
					}
				}
				if useH264 && h264Enc != nil {
					var encErr error
					pkt, isKey, encErr = h264Enc.EncodePacket(pix, w, h, stride, isRGBA, forceKF || !sentInitial, time.Now().UnixMilli())
					if encErr != nil {
						h264Enc.Close()
						h264Enc = nil
						h264Failed = true
						useH264 = false
					}
				}
			}
		}

		if !useH264 {
			if h264Enc != nil {
				h264Enc.Close()
				h264Enc = nil
			}
			var tiles int
			pkt, tiles, err = capturer.CaptureDiffPacket(mon, dynQuality, scalePct, forceKF || !sentInitial, time.Now().UnixMilli())
			isKey = forceKF || tiles > 0 && len(pkt) > 1 && pkt[1] == 0x01
		}

		if err != nil {
			if errors.Is(err, winapi.ErrDesktopUnavailable) && !unavailableNotified {
				unavailableNotified = true
				_ = ps.sendJSON("stream_status", "", StreamStatusMsg{
					Status:  "unavailable",
					Message: "Target PC screen is locked or displaying a Windows UAC prompt.",
				})
			}
			timer := time.NewTimer(350 * time.Millisecond)
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}

		if unavailableNotified {
			unavailableNotified = false
			_ = ps.sendJSON("stream_status", "", StreamStatusMsg{Status: "ok"})
		}

		var congestionPause time.Duration
		if len(pkt) > 0 {
			sentInitial = true
			wStart := time.Now()
			usedUDP, sendErr := ps.sendMediaPacket(pkt, isKey)
			if sendErr != nil {
				return
			}
			if !usedUDP {
				// Adaptive TCP fallback pacing so Wi-Fi TX queue never fills up
				wDur := time.Since(wStart)
				if wDur > 26*time.Millisecond {
					dynQuality -= 6
					if dynQuality < 38 {
						dynQuality = 38
					}
					congestionPause = wDur / 2
					if congestionPause > 45*time.Millisecond {
						congestionPause = 45 * time.Millisecond
					}
				} else if wDur < 10*time.Millisecond && dynQuality < targetQuality {
					dynQuality += 2
					if dynQuality > targetQuality {
						dynQuality = targetQuality
					}
				}
			}
		}

		frameBudget := time.Second/time.Duration(fps) + congestionPause
		elapsed := time.Since(start)
		if elapsed < frameBudget {
			timer := time.NewTimer(frameBudget - elapsed)
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (s *PeerServer) authenticateHTTP(r *http.Request) (*peerSession, bool) {
	tok := r.Header.Get("X-Aether-Token")
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	s.mu.RLock()
	ps, ok := s.tokens[tok]
	s.mu.RUnlock()
	return ps, ok
}

func (s *PeerServer) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ps, ok := s.authenticateHTTP(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	settings := s.cfg.GetSettings()
	if !settings.AllowFileTransfer {
		http.Error(w, "file transfer disabled", http.StatusForbidden)
		return
	}

	rawName := r.Header.Get("X-File-Name")
	if rawName == "" {
		rawName = r.URL.Query().Get("name")
	}
	if decoded, err := base64.StdEncoding.DecodeString(r.Header.Get("X-File-Name-B64")); err == nil && len(decoded) > 0 {
		rawName = string(decoded)
	}
	fileName := sanitizeFileName(rawName)
	if fileName == "" {
		fileName = fmt.Sprintf("received_%d.bin", time.Now().Unix())
	}

	destDir := r.Header.Get("X-Dest-Dir")
	if decoded, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Dest-Dir-B64")); err == nil && len(decoded) > 0 {
		destDir = string(decoded)
	}
	if settings.FileAccessMode == "drop_only" {
		destDir = settings.ReceiveFolder
		if !s.awaitTransferOffer(r.Context(), ps, "", fileName, r.ContentLength) {
			http.Error(w, "transfer declined by receiver", http.StatusForbidden)
			return
		}
	} else if destDir == "" {
		destDir = settings.ReceiveFolder
	} else if !isPathAllowedForBrowse(destDir, settings) {
		http.Error(w, "destination folder not allowed by host policy", http.StatusForbidden)
		return
	}

	// Optional safe relative subfolder path (when user drops an entire folder!)
	if relRaw, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Rel-Path-B64")); err == nil && len(relRaw) > 0 {
		if safeRel := sanitizeRelDir(string(relRaw)); safeRel != "" {
			destDir = filepath.Join(destDir, safeRel)
		}
	}

	if err := os.MkdirAll(destDir, 0755); err != nil {
		destDir = settings.ReceiveFolder
		_ = os.MkdirAll(destDir, 0755)
	}

	targetPath := uniqueFilePath(filepath.Join(destDir, fileName))
	f, err := os.Create(targetPath)
	if err != nil {
		http.Error(w, "create file failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	hasher := sha256.New()
	written, copyErr := io.CopyBuffer(io.MultiWriter(f, hasher), r.Body, make([]byte, 256*1024))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(targetPath)
		http.Error(w, "transfer interrupted", http.StatusInternalServerError)
		return
	}

	sum := hex.EncodeToString(hasher.Sum(nil))
	if s.cb.OnFileReceived != nil {
		s.cb.OnFileReceived(FileReceivedEvent{
			FileName:   filepath.Base(targetPath),
			SavedPath:  targetPath,
			Size:       written,
			SHA256:     sum,
			FromDevice: ps.deviceName,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        true,
		"savedPath": targetPath,
		"fileName":  filepath.Base(targetPath),
		"size":      written,
		"sha256":    sum,
	})
}

func (s *PeerServer) handleDownload(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authenticateHTTP(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	settings := s.cfg.GetSettings()
	if !settings.AllowFileTransfer {
		http.Error(w, "file transfer disabled", http.StatusForbidden)
		return
	}
	reqPath := r.URL.Query().Get("path")
	if reqPath == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	if !isPathAllowedForBrowse(reqPath, settings) {
		http.Error(w, "access denied by host file sharing policy", http.StatusForbidden)
		return
	}
	info, err := os.Stat(reqPath)
	if err != nil || info.IsDir() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	f, err := os.Open(reqPath)
	if err != nil {
		http.Error(w, "cannot open file", http.StatusForbidden)
		return
	}
	defer f.Close()

	clean := sanitizeFileName(info.Name())
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, clean, url.PathEscape(clean)))
	w.Header().Set("Content-Type", "application/octet-stream")
	// http.ServeContent natively supports HTTP Range requests for resumable multi-GB downloads!
	http.ServeContent(w, r, clean, info.ModTime(), f)
}

func (s *PeerServer) handleTransferInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ps, ok := s.authenticateHTTP(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	settings := s.cfg.GetSettings()
	if !settings.AllowFileTransfer {
		http.Error(w, "file transfer disabled", http.StatusForbidden)
		return
	}
	var req transfer.InitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid init request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if settings.FileAccessMode == "drop_only" {
		req.DestDir = settings.ReceiveFolder
		if !s.awaitTransferOffer(r.Context(), ps, req.TransferID, req.FileName, req.TotalSize) {
			http.Error(w, "transfer declined by receiver", http.StatusForbidden)
			return
		}
	} else if req.DestDir != "" && !isPathAllowedForBrowse(req.DestDir, settings) {
		http.Error(w, "destination folder not allowed by host policy", http.StatusForbidden)
		return
	}
	resp, err := s.xferMgr.InitReceive(req, settings.ReceiveFolder, ps.deviceName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *PeerServer) handleTransferPiece(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.authenticateHTTP(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.cfg.GetSettings().AllowFileTransfer {
		http.Error(w, "file transfer disabled", http.StatusForbidden)
		return
	}
	id := r.URL.Query().Get("id")
	idx, err := strconv.Atoi(r.URL.Query().Get("index"))
	if err != nil || id == "" {
		http.Error(w, "invalid id or piece index", http.StatusBadRequest)
		return
	}
	expectedHash := r.Header.Get("X-Piece-SHA256")
	resp, err := s.xferMgr.WritePiece(id, idx, expectedHash, r.Body)
	if err != nil {
		if errors.Is(err, transfer.ErrHashMismatch) {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if errors.Is(err, transfer.ErrSessionNotFound) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *PeerServer) handleTransferComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ps, ok := s.authenticateHTTP(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.URL.Query().Get("id")
	resp, err := s.xferMgr.CompleteReceive(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.cb.OnFileReceived != nil {
		s.cb.OnFileReceived(FileReceivedEvent{
			FileName:   resp.FileName,
			SavedPath:  resp.SavedPath,
			Size:       resp.Size,
			FromDevice: ps.deviceName,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *PeerServer) handleTransferCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authenticateHTTP(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.URL.Query().Get("id")
	if id != "" {
		s.xferMgr.CancelReceive(id)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func sanitizeFileName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == ".." || name == "" || name == string(os.PathSeparator) {
		return ""
	}
	bad := []string{"<", ">", ":", `"`, "/", "\\", "|", "?", "*"}
	for _, b := range bad {
		name = strings.ReplaceAll(name, b, "_")
	}
	return name
}

func sanitizeRelDir(rel string) string {
	rel = strings.ReplaceAll(rel, "\\", "/")
	parts := strings.Split(rel, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		sp := sanitizeFileName(p)
		if sp != "" {
			clean = append(clean, sp)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return filepath.Join(clean...)
}

func uniqueFilePath(p string) string {
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return fmt.Sprintf("%s_%d%s", base, time.Now().Unix(), ext)
}

func isPathWithinRoot(target, root string) bool {
	if target == "" || root == "" {
		return false
	}
	absTarget, err1 := filepath.Abs(filepath.Clean(target))
	absRoot, err2 := filepath.Abs(filepath.Clean(root))
	if err1 != nil || err2 != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		absTarget = strings.ToLower(absTarget)
		absRoot = strings.ToLower(absRoot)
	}
	if absTarget == absRoot {
		return true
	}
	sep := string(os.PathSeparator)
	if !strings.HasSuffix(absRoot, sep) {
		absRoot += sep
	}
	return strings.HasPrefix(absTarget, absRoot)
}

func isPathAllowedForBrowse(path string, settings config.Settings) bool {
	switch settings.FileAccessMode {
	case "full":
		return true
	case "folders":
		for _, root := range settings.SharedFolders {
			if isPathWithinRoot(path, root) {
				return true
			}
		}
		return false
	default: // "drop_only"
		return false
	}
}

func listLocalDirectory(path string, settings config.Settings) FSListResp {
	if settings.FileAccessMode == "drop_only" {
		return FSListResp{
			Error: "Remote file browsing is restricted (Drop & Accept Only). Drag & drop files on the left to send — the receiver will be prompted to accept.",
		}
	}

	if settings.FileAccessMode == "folders" {
		shortcuts := make([]FSShortcut, 0, len(settings.SharedFolders))
		for _, sf := range settings.SharedFolders {
			name := filepath.Base(strings.TrimRight(sf, `/\`))
			if name == "" || name == "." {
				name = sf
			}
			shortcuts = append(shortcuts, FSShortcut{Name: name, Path: sf})
		}
		if path == "" {
			entries := make([]FSEntry, 0, len(settings.SharedFolders))
			for _, sf := range settings.SharedFolders {
				info, err := os.Stat(sf)
				if err != nil {
					continue
				}
				name := filepath.Base(strings.TrimRight(sf, `/\`))
				if name == "" || name == "." {
					name = sf
				}
				entries = append(entries, FSEntry{
					Name:    name,
					Path:    sf,
					IsDir:   true,
					ModTime: info.ModTime().UnixMilli(),
				})
			}
			if len(entries) == 0 {
				return FSListResp{
					Error: "No shared folders selected on the remote PC yet. Add folders in Sync & Security -> File Access Policy.",
				}
			}
			return FSListResp{Path: "", Parent: "", Entries: entries, Shortcuts: shortcuts}
		}
		if !isPathAllowedForBrowse(path, settings) {
			return FSListResp{Error: "Access denied: folder is outside the remote PC's Shared Folders list.", Shortcuts: shortcuts}
		}
		dirEntries, err := os.ReadDir(path)
		if err != nil {
			return FSListResp{Path: path, Shortcuts: shortcuts, Error: err.Error()}
		}
		entries := make([]FSEntry, 0, len(dirEntries))
		for _, de := range dirEntries {
			info, err := de.Info()
			if err != nil {
				continue
			}
			entries = append(entries, FSEntry{
				Name:    de.Name(),
				Path:    filepath.Join(path, de.Name()),
				IsDir:   de.IsDir(),
				Size:    info.Size(),
				ModTime: info.ModTime().UnixMilli(),
			})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
		})
		parent := filepath.Dir(strings.TrimRight(path, `/\`))
		if !isPathAllowedForBrowse(parent, settings) || parent == path {
			parent = ""
		}
		return FSListResp{Path: path, Parent: parent, Entries: entries, Shortcuts: shortcuts}
	}

	// Full System / Drive Access Mode (explicit opt-in)
	shortcuts := buildShortcuts(settings.ReceiveFolder)

	if path == "" {
		drives := winapi.ListLogicalDrives()
		entries := make([]FSEntry, 0, len(drives))
		for _, root := range drives {
			label := root
			if runtime.GOOS == "windows" {
				label = fmt.Sprintf("Local Disk (%s)", strings.TrimRight(root, `\`))
			} else if root == "/" {
				label = "Filesystem Root (/)"
			}
			entries = append(entries, FSEntry{
				Name:  label,
				Path:  root,
				IsDir: true,
			})
		}
		return FSListResp{
			Path:      "",
			Parent:    "",
			Entries:   entries,
			Shortcuts: shortcuts,
		}
	}

	dirEntries, err := os.ReadDir(path)
	if err != nil {
		return FSListResp{Path: path, Shortcuts: shortcuts, Error: err.Error()}
	}

	entries := make([]FSEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		info, err := de.Info()
		if err != nil {
			continue
		}
		entries = append(entries, FSEntry{
			Name:    de.Name(),
			Path:    filepath.Join(path, de.Name()),
			IsDir:   de.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	trimmed := strings.TrimRight(path, `/\`)
	parent := filepath.Dir(trimmed)
	if runtime.GOOS == "windows" {
		if parent == path || len(path) <= 3 {
			parent = ""
		}
	} else {
		if path == "/" || trimmed == "" || parent == path {
			parent = ""
		}
	}
	return FSListResp{
		Path:      path,
		Parent:    parent,
		Entries:   entries,
		Shortcuts: shortcuts,
	}
}

func buildShortcuts(receiveFolder string) []FSShortcut {
	var out []FSShortcut
	out = append(out, FSShortcut{Name: "AetherDesk Received", Path: receiveFolder})
	if home, err := os.UserHomeDir(); err == nil {
		for _, sub := range []string{"Desktop", "Downloads", "Documents", "Pictures"} {
			p := filepath.Join(home, sub)
			if _, err := os.Stat(p); err == nil {
				out = append(out, FSShortcut{Name: sub, Path: p})
			}
		}
	}
	return out
}
