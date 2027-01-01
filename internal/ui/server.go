package ui

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"pc-share/internal/config"
	"pc-share/internal/discovery"
	"pc-share/internal/protocol"
	"pc-share/internal/transfer"
	"pc-share/internal/winapi"
)

//go:embed static/*
var staticFS embed.FS

type ClipboardEntry struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Text       string `json:"text,omitempty"`
	PNGBase64  string `json:"pngBase64,omitempty"`
	FromDevice string `json:"fromDevice"`
	Timestamp  int64  `json:"timestamp"`
}

type Server struct {
	cfg     *config.Config
	disc    *discovery.Service
	peerSrv *protocol.PeerServer
	clipMon *winapi.ClipboardMonitor
	onQuit  func()

	token   string
	port    int
	httpSrv *http.Server

	uiMu      sync.Mutex
	uiClients map[*uiClient]bool

	clientMu              sync.RWMutex
	peerClient            *protocol.PeerClient
	intentionalDisconnect bool

	clipMu      sync.Mutex
	clipHistory []ClipboardEntry

	approvalMu       sync.Mutex
	pendingApprovals map[string]protocol.ApprovalRequest

	camMu      sync.Mutex
	camSubs    map[chan []byte]bool
	lastCamJPG []byte
}

type uiClient struct {
	conn    *websocket.Conn
	binCh   chan []byte
	jsonCh  chan []byte
	doneCh  chan struct{}
	closeMu sync.Once
}

func newUIClient(conn *websocket.Conn) *uiClient {
	c := &uiClient{
		conn:   conn,
		binCh:  make(chan []byte, 4), // Tight 4-frame cap keeps visual latency razor-sharp
		jsonCh: make(chan []byte, 32),
		doneCh: make(chan struct{}),
	}
	go c.writeLoop()
	return c
}

func (c *uiClient) close() {
	c.closeMu.Do(func() {
		close(c.doneCh)
	})
}

func (c *uiClient) writeLoop() {
	for {
		select {
		case <-c.doneCh:
			return
		case b := <-c.jsonCh:
			_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				return
			}
		case b := <-c.binCh:
			_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if err := c.conn.WriteMessage(websocket.BinaryMessage, b); err != nil {
				return
			}
		}
	}
}

func (c *uiClient) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	select {
	case c.jsonCh <- b:
		return nil
	case <-c.doneCh:
		return fmt.Errorf("ui client closed")
	default:
		return nil
	}
}

func (c *uiClient) sendBinary(b []byte) error {
	select {
	case c.binCh <- b:
		return nil
	case <-c.doneCh:
		return fmt.Errorf("ui client closed")
	default:
		// Non-blocking: never stall the UDP media reader goroutine if UI tab is momentarily suspended!
		return nil
	}
}

var uiUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 256 * 1024,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

func NewServer(cfg *config.Config, disc *discovery.Service, onQuit func()) *Server {
	tokBytes := make([]byte, 24)
	_, _ = rand.Read(tokBytes)

	return &Server{
		cfg:              cfg,
		disc:             disc,
		onQuit:           onQuit,
		token:            hex.EncodeToString(tokBytes),
		uiClients:        make(map[*uiClient]bool),
		pendingApprovals: make(map[string]protocol.ApprovalRequest),
		camSubs:          make(map[chan []byte]bool),
	}
}

func (s *Server) AttachBackends(peerSrv *protocol.PeerServer, clipMon *winapi.ClipboardMonitor) {
	s.peerSrv = peerSrv
	s.clipMon = clipMon
}

func (s *Server) Start() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s.port = ln.Addr().(*net.TCPAddr).Port

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return "", err
	}
	fileServer := http.FileServer(http.FS(sub))

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleUIWS)
	mux.HandleFunc("/wake", s.authMiddleware(s.handleWake))
	mux.HandleFunc("/icon.png", s.handleIconPNG)
	mux.HandleFunc("/stream/camera.mjpg", s.handleCameraMJPEG)
	mux.HandleFunc("/api/state", s.authMiddleware(s.handleState))
	mux.HandleFunc("/api/scan", s.authMiddleware(s.handleScan))
	mux.HandleFunc("/api/settings", s.authMiddleware(s.handleSettings))
	mux.HandleFunc("/api/control/toggle", s.authMiddleware(s.handleToggleControl))
	mux.HandleFunc("/api/pin/rotate", s.authMiddleware(s.handleRotatePIN))
	mux.HandleFunc("/api/pin/set", s.authMiddleware(s.handleSetPIN))
	mux.HandleFunc("/api/device/name", s.authMiddleware(s.handleSetDeviceName))
	mux.HandleFunc("/api/trusted/remove", s.authMiddleware(s.handleRemoveTrusted))
	mux.HandleFunc("/api/approval", s.authMiddleware(s.handleApprovalDecision))
	mux.HandleFunc("/api/sessions/disconnect", s.authMiddleware(s.handleDisconnectSession))
	mux.HandleFunc("/api/sessions/disconnect-all", s.authMiddleware(s.handleDisconnectAll))
	mux.HandleFunc("/api/connect", s.authMiddleware(s.handleConnect))
	mux.HandleFunc("/api/disconnect", s.authMiddleware(s.handleDisconnectPeer))
	mux.HandleFunc("/api/remote/fs/list", s.authMiddleware(s.handleRemoteFSList))
	mux.HandleFunc("/api/remote/fs/mkdir", s.authMiddleware(s.handleRemoteFSMkdir))
	mux.HandleFunc("/api/remote/upload", s.authMiddleware(s.handleRemoteUpload))
	mux.HandleFunc("/api/remote/download", s.authMiddleware(s.handleRemoteDownload))
	mux.HandleFunc("/api/remote/transfer/init", s.authMiddleware(s.handleRemoteTransferInit))
	mux.HandleFunc("/api/remote/transfer/piece", s.authMiddleware(s.handleRemoteTransferPiece))
	mux.HandleFunc("/api/remote/transfer/complete", s.authMiddleware(s.handleRemoteTransferComplete))
	mux.HandleFunc("/api/remote/transfer/cancel", s.authMiddleware(s.handleRemoteTransferCancel))
	mux.HandleFunc("/api/clipboard/send", s.authMiddleware(s.handleClipboardSend))
	mux.HandleFunc("/api/clipboard/apply", s.authMiddleware(s.handleClipboardApply))
	mux.HandleFunc("/api/open-folder", s.authMiddleware(s.handleOpenFolder))
	mux.HandleFunc("/api/pick-folder", s.authMiddleware(s.handlePickFolder))
	mux.HandleFunc("/api/transfer/decision", s.authMiddleware(s.handleTransferDecision))
	mux.HandleFunc("/api/shared-folders/add", s.authMiddleware(s.handleAddSharedFolder))
	mux.HandleFunc("/api/shared-folders/remove", s.authMiddleware(s.handleRemoveSharedFolder))
	mux.HandleFunc("/api/firewall", s.authMiddleware(s.handleFirewall))
	mux.HandleFunc("/api/quit", s.authMiddleware(s.handleQuit))
	mux.Handle("/", fileServer)

	s.httpSrv = &http.Server{Handler: mux}
	go func() {
		_ = s.httpSrv.Serve(ln)
	}()

	return s.URL(), nil
}

func (s *Server) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/?token=%s", s.port, s.token)
}

func (s *Server) WakeURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/wake?token=%s", s.port, s.token)
}

func (s *Server) Stop() {
	s.DisconnectPeer()
	if s.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(ctx)
	}
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-Local-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if tok != s.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleIconPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(winapi.RenderAppIconPNG(64))
}

func (s *Server) handleWake(w http.ResponseWriter, r *http.Request) {
	go winapi.LaunchAppWindow(s.URL(), s.cfg.DataDir())
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleFirewall(w http.ResponseWriter, r *http.Request) {
	if err := winapi.AddLANFirewallRules(s.cfg.DiscoveryPort, s.cfg.ServicePort); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Apply bool   `json:"apply"`
		Title string `json:"title"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	title := body.Title
	if title == "" {
		title = "Choose Folder for Received Files — AetherDesk"
	}
	dir, err := winapi.PickFolderDialog(title)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "cancelled": err == winapi.ErrDialogCancelled, "error": err.Error()})
		return
	}
	if body.Apply && dir != "" {
		st := s.cfg.GetSettings()
		st.ReceiveFolder = dir
		s.cfg.UpdateSettings(st)
	}
	writeJSON(w, map[string]any{"ok": true, "path": dir})
}

func (s *Server) handleTransferDecision(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string `json:"id"`
		Allow bool   `json:"allow"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		http.Error(w, "invalid transfer decision", http.StatusBadRequest)
		return
	}
	if s.peerSrv != nil {
		s.peerSrv.ResolveTransferOffer(body.ID, body.Allow)
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleAddSharedFolder(w http.ResponseWriter, r *http.Request) {
	dir, err := winapi.PickFolderDialog("Choose Folder to Expose to Remote PC — AetherDesk")
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "cancelled": err == winapi.ErrDialogCancelled, "error": err.Error()})
		return
	}
	st := s.cfg.GetSettings()
	exists := false
	for _, existing := range st.SharedFolders {
		if existing == dir {
			exists = true
			break
		}
	}
	if !exists && dir != "" {
		st.SharedFolders = append(st.SharedFolders, dir)
	}
	if st.FileAccessMode == "drop_only" {
		st.FileAccessMode = "folders"
	}
	s.cfg.UpdateSettings(st)
	writeJSON(w, map[string]any{"ok": true, "path": dir, "sharedFolders": st.SharedFolders, "fileAccessMode": st.FileAccessMode})
}

func (s *Server) handleRemoveSharedFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	st := s.cfg.GetSettings()
	next := make([]string, 0, len(st.SharedFolders))
	for _, p := range st.SharedFolders {
		if p != body.Path {
			next = append(next, p)
		}
	}
	st.SharedFolders = next
	s.cfg.UpdateSettings(st)
	writeJSON(w, map[string]any{"ok": true, "sharedFolders": st.SharedFolders})
}

func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	if s.onQuit != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			s.onQuit()
		}()
	}
}

func (s *Server) broadcastUI(eventType string, payload any) {
	msg := map[string]any{
		"type":    eventType,
		"payload": payload,
	}
	s.uiMu.Lock()
	clients := make([]*uiClient, 0, len(s.uiClients))
	for c := range s.uiClients {
		clients = append(clients, c)
	}
	s.uiMu.Unlock()
	for _, c := range clients {
		_ = c.sendJSON(msg)
	}
}

func (s *Server) broadcastFrame(pkt []byte) {
	s.uiMu.Lock()
	clients := make([]*uiClient, 0, len(s.uiClients))
	for c := range s.uiClients {
		clients = append(clients, c)
	}
	s.uiMu.Unlock()
	for _, c := range clients {
		_ = c.sendBinary(pkt)
	}
}

func (s *Server) OnApprovalRequest(req protocol.ApprovalRequest) {
	s.approvalMu.Lock()
	s.pendingApprovals[req.ID] = req
	s.approvalMu.Unlock()
	s.broadcastUI("approval_request", req)
}

func (s *Server) OnApprovalCancelled(approvalID string) {
	s.approvalMu.Lock()
	delete(s.pendingApprovals, approvalID)
	s.approvalMu.Unlock()
	s.broadcastUI("approval_cancelled", map[string]any{"id": approvalID})
}

func (s *Server) OnSessionsChanged() {
	if s.peerSrv != nil {
		s.broadcastUI("sessions_updated", s.peerSrv.ListSessions())
	}
}

func (s *Server) OnFileReceived(ev protocol.FileReceivedEvent) {
	s.broadcastUI("file_received", ev)
}

func (s *Server) OnTransferOffer(req protocol.TransferOfferRequest) {
	s.broadcastUI("transfer_offer", req)
}

func (s *Server) OnTransferProgress(ev transfer.ProgressEvent) {
	s.broadcastUI("transfer_progress", ev)
}

// handleCameraMJPEG exposes the live received remote camera as a standard localhost MJPEG stream
// (can be added directly as a Media Source / Browser Source in OBS Virtual Camera, VLC, etc.).
func (s *Server) handleCameraMJPEG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=aethercam")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	flusher, _ := w.(http.Flusher)

	ch := make(chan []byte, 4)
	s.camMu.Lock()
	s.camSubs[ch] = true
	initial := s.lastCamJPG
	s.camMu.Unlock()

	defer func() {
		s.camMu.Lock()
		delete(s.camSubs, ch)
		s.camMu.Unlock()
	}()

	writeFrame := func(jpg []byte) bool {
		if len(jpg) == 0 {
			return true
		}
		hdr := fmt.Sprintf("--aethercam\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(jpg))
		if _, err := w.Write([]byte(hdr)); err != nil {
			return false
		}
		if _, err := w.Write(jpg); err != nil {
			return false
		}
		if _, err := w.Write([]byte("\r\n")); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}

	if len(initial) > 0 {
		if !writeFrame(initial) {
			return
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case jpg := <-ch:
			if !writeFrame(jpg) {
				return
			}
		}
	}
}

func (s *Server) OnMediaFrame(fromDevice string, pkt []byte) {
	if len(pkt) < 2 {
		return
	}
	st := s.cfg.GetSettings()
	if pkt[0] == 0x02 && !st.AllowMicBridge {
		return
	}
	if pkt[0] == 0x03 {
		if !st.AllowCameraBridge {
			return
		}
		jpg := make([]byte, len(pkt)-1)
		copy(jpg, pkt[1:])
		s.camMu.Lock()
		s.lastCamJPG = jpg
		for ch := range s.camSubs {
			select {
			case ch <- jpg:
			default:
			}
		}
		s.camMu.Unlock()
	}
	s.broadcastFrame(pkt)
}

func (s *Server) OnLocalClipboardChange(item winapi.ClipboardItem) {
	st := s.cfg.GetSettings()
	if (item.Kind == "text" && !st.SyncClipboardText) || (item.Kind == "image" && !st.SyncClipboardImage) {
		return
	}
	msg := protocol.ClipboardMsg{
		Kind:       item.Kind,
		Text:       item.Text,
		Hash:       item.Hash,
		FromDevice: s.cfg.GetDeviceName(),
		Timestamp:  time.Now().UnixMilli(),
	}
	if item.Kind == "image" && len(item.PNG) > 0 {
		msg.PNGBase64 = base64.StdEncoding.EncodeToString(item.PNG)
	}
	s.addClipboardHistory(msg)
	if s.peerSrv != nil {
		s.peerSrv.BroadcastClipboard(msg)
	}
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc != nil {
		_ = pc.SendJSON("clipboard_sync", "", msg)
	}
}

func (s *Server) OnRemoteClipboard(msg protocol.ClipboardMsg) {
	st := s.cfg.GetSettings()
	if (msg.Kind == "text" && !st.SyncClipboardText) || (msg.Kind == "image" && !st.SyncClipboardImage) {
		return
	}
	if msg.Timestamp == 0 {
		msg.Timestamp = time.Now().UnixMilli()
	}
	s.addClipboardHistory(msg)

	if s.clipMon != nil {
		item := winapi.ClipboardItem{
			Kind: msg.Kind,
			Text: msg.Text,
			Hash: msg.Hash,
		}
		if msg.Kind == "image" && msg.PNGBase64 != "" {
			if pngBytes, err := base64.StdEncoding.DecodeString(msg.PNGBase64); err == nil {
				item.PNG = pngBytes
			}
		}
		_ = s.clipMon.ApplyRemote(item)
	}
}

func (s *Server) addClipboardHistory(msg protocol.ClipboardMsg) {
	entry := ClipboardEntry{
		ID:         fmt.Sprintf("%d", time.Now().UnixNano()),
		Kind:       msg.Kind,
		Text:       msg.Text,
		PNGBase64:  msg.PNGBase64,
		FromDevice: msg.FromDevice,
		Timestamp:  msg.Timestamp,
	}
	s.clipMu.Lock()
	if len(s.clipHistory) > 0 && s.clipHistory[0].Kind == entry.Kind && s.clipHistory[0].Text == entry.Text && entry.Kind == "text" {
		s.clipMu.Unlock()
		return
	}
	s.clipHistory = append([]ClipboardEntry{entry}, s.clipHistory...)
	if len(s.clipHistory) > 25 {
		s.clipHistory = s.clipHistory[:25]
	}
	s.clipMu.Unlock()
	s.broadcastUI("clipboard_entry", entry)
}

func (s *Server) DisconnectPeer() {
	s.clientMu.Lock()
	pc := s.peerClient
	s.peerClient = nil
	s.intentionalDisconnect = true
	s.clientMu.Unlock()
	if pc != nil {
		pc.Close()
	}
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	s.disc.ScanSubnetNow()
	writeJSON(w, map[string]any{"ok": true, "discoveredPeers": s.disc.Peers()})
}

func (s *Server) handleUIWS(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("token") != s.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := uiUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	uc := newUIClient(conn)
	s.uiMu.Lock()
	s.uiClients[uc] = true
	s.uiMu.Unlock()

	defer func() {
		s.uiMu.Lock()
		delete(s.uiClients, uc)
		s.uiMu.Unlock()
		uc.close()
		_ = conn.Close()
	}()

	s.approvalMu.Lock()
	for _, req := range s.pendingApprovals {
		_ = uc.sendJSON(map[string]any{"type": "approval_request", "payload": req})
	}
	s.approvalMu.Unlock()

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if mt == websocket.BinaryMessage {
			// Forward local Mic (0x02) or Camera (0x03) binary packets to active peer AND/OR incoming peers!
			if len(data) > 1 && (data[0] == 0x02 || data[0] == 0x03) {
				s.clientMu.RLock()
				pc := s.peerClient
				s.clientMu.RUnlock()
				if pc != nil {
					_ = pc.SendBinary(data)
				}
				if s.peerSrv != nil {
					s.peerSrv.BroadcastMedia(data)
				}
			}
			continue
		}
		if mt != websocket.TextMessage {
			continue
		}
		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		s.clientMu.RLock()
		pc := s.peerClient
		s.clientMu.RUnlock()
		if pc == nil {
			continue
		}
		switch env.Type {
		case "request_keyframe":
			pc.RequestKeyframe()
		case "stream_config", "audio_config", "input_mouse_move", "input_mouse_rel", "input_mouse_btn", "input_mouse_wheel", "input_key", "input_combo", "input_text", "release_all_keys":
			var raw any
			if len(env.Payload) > 0 {
				_ = json.Unmarshal(env.Payload, &raw)
			}
			_ = pc.SendJSON(env.Type, "", raw)
		}
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.clientMu.RLock()
	pc := s.peerClient
	var activePeer any
	if pc != nil {
		activePeer = map[string]any{
			"host":             pc.Host,
			"port":             pc.Port,
			"deviceId":         pc.DeviceID,
			"deviceName":       pc.DeviceName,
			"fingerprint":      pc.Fingerprint,
			"shortFingerprint": config.ShortFingerprint(pc.Fingerprint),
			"monitors":         pc.Monitors,
			"capabilities":     pc.Capabilities,
		}
	}
	s.clientMu.RUnlock()

	s.clipMu.Lock()
	hist := make([]ClipboardEntry, len(s.clipHistory))
	copy(hist, s.clipHistory)
	s.clipMu.Unlock()

	var incoming []protocol.IncomingSessionInfo
	if s.peerSrv != nil {
		incoming = s.peerSrv.ListSessions()
	}

	writeJSON(w, map[string]any{
		"app": map[string]any{
			"name":    config.AppName,
			"version": config.AppVersion,
		},
		"self": map[string]any{
			"deviceId":         s.cfg.DeviceID,
			"deviceName":       s.cfg.GetDeviceName(),
			"pin":              s.cfg.GetPIN(),
			"servicePort":      s.cfg.ServicePort,
			"discoveryPort":    s.cfg.DiscoveryPort,
			"fingerprint":      s.cfg.Fingerprint(),
			"shortFingerprint": config.ShortFingerprint(s.cfg.Fingerprint()),
			"localIps":         discovery.LocalIPs(),
			"monitors":         winapi.ListMonitors(),
			"cameraStreamUrl":  fmt.Sprintf("http://127.0.0.1:%d/stream/camera.mjpg", s.port),
		},
		"settings":         s.cfg.GetSettings(),
		"trustedDevices":   s.cfg.ListTrusted(),
		"discoveredPeers":  s.disc.Peers(),
		"incomingSessions": incoming,
		"activePeer":       activePeer,
		"clipboardHistory": hist,
	})
}

func (s *Server) ToggleHostControl() bool {
	st := s.cfg.GetSettings()
	st.AllowRemoteControl = !st.AllowRemoteControl
	s.cfg.UpdateSettings(st)
	if s.peerSrv != nil {
		s.peerSrv.NotifyControlState(st.AllowRemoteControl)
	}
	s.broadcastUI("host_control_toggled", map[string]any{
		"allowed": st.AllowRemoteControl,
	})
	return st.AllowRemoteControl
}

func (s *Server) handleToggleControl(w http.ResponseWriter, r *http.Request) {
	allowed := s.ToggleHostControl()
	writeJSON(w, map[string]any{"ok": true, "allowRemoteControl": allowed})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	prev := s.cfg.GetSettings()
	var st config.Settings
	if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.cfg.UpdateSettings(st)
	if !st.DiscoveryEnabled && s.disc != nil {
		s.disc.ClearPeers()
	}
	if prev.AllowRemoteControl != st.AllowRemoteControl && s.peerSrv != nil {
		s.peerSrv.NotifyControlState(st.AllowRemoteControl)
	}
	writeJSON(w, map[string]any{"ok": true, "settings": s.cfg.GetSettings()})
}

func (s *Server) handleRotatePIN(w http.ResponseWriter, r *http.Request) {
	pin := s.cfg.RotatePIN()
	writeJSON(w, map[string]any{"ok": true, "pin": pin})
}

func (s *Server) handleSetPIN(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PIN string `json:"pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.PIN) != 6 {
		http.Error(w, "PIN must be 6 digits", http.StatusBadRequest)
		return
	}
	s.cfg.SetPIN(body.PIN)
	writeJSON(w, map[string]any{"ok": true, "pin": s.cfg.GetPIN()})
}

func (s *Server) handleSetDeviceName(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	s.cfg.SetDeviceName(body.Name)
	writeJSON(w, map[string]any{"ok": true, "deviceName": s.cfg.GetDeviceName()})
}

func (s *Server) handleRemoveTrusted(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID string `json:"deviceId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	s.cfg.RemoveTrusted(body.DeviceID)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleApprovalDecision(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string `json:"id"`
		Allow bool   `json:"allow"`
		Trust bool   `json:"trust"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	s.approvalMu.Lock()
	delete(s.pendingApprovals, body.ID)
	s.approvalMu.Unlock()
	if s.peerSrv != nil {
		s.peerSrv.ResolveApproval(body.ID, body.Allow, body.Trust)
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleDisconnectSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if s.peerSrv != nil && body.SessionID != "" {
		s.peerSrv.DisconnectSession(body.SessionID)
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleDisconnectAll(w http.ResponseWriter, r *http.Request) {
	if s.peerSrv != nil {
		s.peerSrv.DisconnectAll()
	}
	s.DisconnectPeer()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Host        string `json:"host"`
		Port        int    `json:"port"`
		PIN         string `json:"pin"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Host == "" {
		http.Error(w, "host required", http.StatusBadRequest)
		return
	}
	if body.Port <= 0 {
		body.Port = config.DefaultServicePort
	}

	// Close any existing connection without flagging the NEW session as intentionally disconnected
	s.clientMu.Lock()
	oldPC := s.peerClient
	s.peerClient = nil
	s.intentionalDisconnect = true
	s.clientMu.Unlock()
	if oldPC != nil {
		oldPC.Close()
	}

	pc, err := protocol.ConnectToPeer(r.Context(), s.cfg, body.Host, body.Port, body.PIN, body.Fingerprint, protocol.PeerClientCallbacks{
		OnFrame: func(pkt []byte) {
			s.broadcastFrame(pkt)
		},
		OnSystemAudio: func(pkt []byte) {
			s.broadcastFrame(pkt)
		},
		OnMediaFrame: func(fromDevice string, pkt []byte) {
			s.OnMediaFrame(fromDevice, pkt)
		},
		OnClipboard: func(msg protocol.ClipboardMsg) {
			s.OnRemoteClipboard(msg)
		},
		OnStreamStatus: func(msg protocol.StreamStatusMsg) {
			s.broadcastUI("stream_status", msg)
		},
		OnControlState: func(msg protocol.ControlStateMsg) {
			s.broadcastUI("control_state", msg)
		},
		OnPong: func(rttMs int64) {
			s.broadcastUI("peer_rtt", map[string]any{"rttMs": rttMs})
		},
		OnTransportStats: func(transport string, rttMs int64, lossPct int) {
			s.broadcastUI("peer_transport", map[string]any{
				"transport": transport,
				"rttMs":     rttMs,
				"lossPct":   lossPct,
			})
		},
		OnStatus: func(status string) {
			s.broadcastUI("connect_status", map[string]any{"status": status})
		},
		OnDisconnect: func(reason string) {
			s.clientMu.Lock()
			intentional := s.intentionalDisconnect
			s.intentionalDisconnect = false
			if s.peerClient != nil && s.peerClient.Host == body.Host {
				s.peerClient = nil
			}
			s.clientMu.Unlock()
			s.broadcastUI("peer_disconnected", map[string]any{
				"reason":      reason,
				"intentional": intentional,
			})
		},
	})
	if err != nil {
		s.clientMu.Lock()
		s.intentionalDisconnect = false
		s.clientMu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	s.clientMu.Lock()
	s.peerClient = pc
	s.intentionalDisconnect = false
	s.clientMu.Unlock()

	writeJSON(w, map[string]any{
		"ok": true,
		"peer": map[string]any{
			"host":             pc.Host,
			"port":             pc.Port,
			"deviceId":         pc.DeviceID,
			"deviceName":       pc.DeviceName,
			"fingerprint":      pc.Fingerprint,
			"shortFingerprint": config.ShortFingerprint(pc.Fingerprint),
			"monitors":         pc.Monitors,
			"capabilities":     pc.Capabilities,
		},
	})
}

func (s *Server) handleDisconnectPeer(w http.ResponseWriter, r *http.Request) {
	s.DisconnectPeer()
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleRemoteFSList(w http.ResponseWriter, r *http.Request) {
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	path := r.URL.Query().Get("path")
	resp, err := pc.ListRemoteDir(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) handleRemoteFSMkdir(w http.ResponseWriter, r *http.Request) {
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	resp, err := pc.MkdirRemote(body.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) handleRemoteUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	fileName := r.URL.Query().Get("name")
	destDir := r.URL.Query().Get("dest")
	relPath := r.URL.Query().Get("rel")
	res, err := pc.StreamUpload(fileName, destDir, relPath, r.Body, r.ContentLength)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}

func (s *Server) handleRemoteDownload(w http.ResponseWriter, r *http.Request) {
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	remotePath := r.URL.Query().Get("path")
	resp, err := pc.StreamDownload(remotePath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		http.Error(w, "remote download failed", resp.StatusCode)
		return
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.CopyBuffer(w, resp.Body, make([]byte, 256*1024))
}

func (s *Server) handleRemoteTransferInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	var req transfer.InitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp, err := pc.TransferInit(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) handleRemoteTransferPiece(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	id := r.URL.Query().Get("id")
	idx, err := strconv.Atoi(r.URL.Query().Get("index"))
	if err != nil || id == "" {
		http.Error(w, "invalid transfer id or piece index", http.StatusBadRequest)
		return
	}
	sha := r.Header.Get("X-Piece-SHA256")
	if sha == "" {
		sha = r.URL.Query().Get("sha256")
	}
	resp, err := pc.TransferPiece(id, idx, sha, r.Body, r.ContentLength)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) handleRemoteTransferComplete(w http.ResponseWriter, r *http.Request) {
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc == nil {
		http.Error(w, "not connected to a peer", http.StatusBadRequest)
		return
	}
	id := r.URL.Query().Get("id")
	resp, err := pc.TransferComplete(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, resp)
}

func (s *Server) handleRemoteTransferCancel(w http.ResponseWriter, r *http.Request) {
	s.clientMu.RLock()
	pc := s.peerClient
	s.clientMu.RUnlock()
	if pc != nil {
		_ = pc.TransferCancel(r.URL.Query().Get("id"))
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleClipboardSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Text == "" {
		http.Error(w, "text required", http.StatusBadRequest)
		return
	}
	item := winapi.ClipboardItem{
		Kind: "text",
		Text: body.Text,
		Hash: winapi.ComputeClipboardHash("text", []byte(body.Text)),
	}
	if s.clipMon != nil {
		_ = s.clipMon.ApplyRemote(item)
	} else {
		_ = winapi.WriteClipboardText(body.Text)
	}
	s.OnLocalClipboardChange(item)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleClipboardApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind      string `json:"kind"`
		Text      string `json:"text"`
		PNGBase64 string `json:"pngBase64"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if body.Kind == "text" {
		item := winapi.ClipboardItem{
			Kind: "text",
			Text: body.Text,
			Hash: winapi.ComputeClipboardHash("text", []byte(body.Text)),
		}
		if s.clipMon != nil {
			_ = s.clipMon.ApplyRemote(item)
		} else {
			_ = winapi.WriteClipboardText(body.Text)
		}
	} else if body.Kind == "image" && body.PNGBase64 != "" {
		if b, err := base64.StdEncoding.DecodeString(body.PNGBase64); err == nil {
			item := winapi.ClipboardItem{
				Kind: "image",
				PNG:  b,
				Hash: winapi.ComputeClipboardHash("image", b),
			}
			if s.clipMon != nil {
				_ = s.clipMon.ApplyRemote(item)
			} else {
				_ = winapi.WriteClipboardPNG(b)
			}
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleOpenFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p := body.Path
	if p == "" {
		p = s.cfg.GetSettings().ReceiveFolder
	}
	winapi.OpenFolder(p)
	writeJSON(w, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
