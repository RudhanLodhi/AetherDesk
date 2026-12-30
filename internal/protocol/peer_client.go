package protocol

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"pc-share/internal/config"
	"pc-share/internal/transfer"
	"pc-share/internal/winapi"
)

type PeerClientCallbacks struct {
	OnFrame          func(packet []byte)
	OnSystemAudio    func(packet []byte)
	OnMediaFrame     func(fromDevice string, packet []byte)
	OnClipboard      func(msg ClipboardMsg)
	OnStreamStatus   func(msg StreamStatusMsg)
	OnControlState   func(msg ControlStateMsg)
	OnPong           func(rttMs int64)
	OnTransportStats func(transport string, rttMs int64, lossPct int)
	OnDisconnect     func(reason string)
	OnStatus         func(status string)
}

type PeerClient struct {
	cfg *config.Config
	cb  PeerClientCallbacks

	Host           string
	Port           int
	UDPPort        int
	MediaSessionID uint32
	DeviceID       string
	DeviceName     string
	Fingerprint    string
	SessionToken   string
	Monitors       []winapi.Monitor
	Capabilities   Capabilities

	conn      *websocket.Conn
	udpCli    *UDPMediaClient
	httpCli   *http.Client
	writeMu   sync.Mutex
	closed    bool
	closeOnce sync.Once

	pendingMu sync.Mutex
	pending   map[string]chan json.RawMessage
}

func ConnectToPeer(ctx context.Context, cfg *config.Config, host string, port int, pin string, expectedFP string, cb PeerClientCallbacks) (*PeerClient, error) {
	var peerFP string
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // Verified via TOFU / pinned fingerprint below
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("peer presented no certificate")
			}
			peerFP = config.CertFingerprint(rawCerts[0])
			if expectedFP != "" && peerFP != expectedFP {
				return fmt.Errorf("certificate fingerprint mismatch! Expected %s, got %s", config.ShortFingerprint(expectedFP), config.ShortFingerprint(peerFP))
			}
			return nil
		},
	}

	dialer := websocket.Dialer{
		NetDialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 5 * time.Second,
		}).DialContext,
		TLSClientConfig:  tlsCfg,
		HandshakeTimeout: 8 * time.Second,
		ReadBufferSize:   256 * 1024,
		WriteBufferSize:  64 * 1024,
	}

	wsURL := fmt.Sprintf("wss://%s:%d/peer/ws", host, port)
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s:%d (%w)", host, port, err)
	}
	conn.SetReadLimit(16 * 1024 * 1024)

	// Abort handshake cleanly if caller cancels context
	doneHandshake := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-doneHandshake:
		}
	}()

	pc := &PeerClient{
		cfg:         cfg,
		cb:          cb,
		Host:        host,
		Port:        port,
		Fingerprint: peerFP,
		conn:        conn,
		pending:     make(map[string]chan json.RawMessage),
		httpCli: &http.Client{
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 12,
				MaxConnsPerHost:     12,
				IdleConnTimeout:     60 * time.Second,
				TLSClientConfig: &tls.Config{
					MinVersion:         tls.VersionTLS13,
					InsecureSkipVerify: true,
					VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
						if len(rawCerts) == 0 {
							return fmt.Errorf("no cert")
						}
						fp := config.CertFingerprint(rawCerts[0])
						if fp != peerFP {
							return fmt.Errorf("fingerprint changed during session")
						}
						return nil
					},
				},
			},
		},
	}

	// Step 1: Read challenge
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		close(doneHandshake)
		_ = conn.Close()
		return nil, fmt.Errorf("handshake read failed: %w", err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "auth_challenge" {
		close(doneHandshake)
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected handshake message")
	}
	var ch AuthChallenge
	if err := json.Unmarshal(env.Payload, &ch); err != nil {
		close(doneHandshake)
		_ = conn.Close()
		return nil, err
	}

	for _, td := range cfg.ListTrusted() {
		if td.DeviceID == ch.DeviceID && td.Fingerprint != peerFP {
			close(doneHandshake)
			_ = conn.Close()
			return nil, fmt.Errorf("SECURITY WARNING: %s certificate fingerprint changed! Remove it from Trusted Devices if you reinstalled AetherDesk.", ch.DeviceName)
		}
	}

	pc.DeviceID = ch.DeviceID
	pc.DeviceName = ch.DeviceName
	pc.Monitors = ch.Monitors

	// Step 2: Send HMAC response
	mac := ComputeAuthHMAC(pin, ch.Nonce, peerFP, cfg.DeviceID)
	if err := pc.SendJSON("auth_response", "", AuthResponse{
		DeviceID:       cfg.DeviceID,
		DeviceName:     cfg.GetDeviceName(),
		Fingerprint:    cfg.Fingerprint(),
		HMAC:           mac,
		RequestControl: true,
	}); err != nil {
		close(doneHandshake)
		_ = conn.Close()
		return nil, err
	}

	// Step 3: Wait for auth_result
	_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			close(doneHandshake)
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil, fmt.Errorf("connection cancelled")
			}
			return nil, fmt.Errorf("authentication closed: %w", err)
		}
		var e Envelope
		if err := json.Unmarshal(raw, &e); err != nil || e.Type != "auth_result" {
			continue
		}
		var res AuthResult
		if err := json.Unmarshal(e.Payload, &res); err != nil {
			close(doneHandshake)
			_ = conn.Close()
			return nil, err
		}
		if res.PendingApproval {
			if cb.OnStatus != nil {
				cb.OnStatus("Waiting for approval on " + pc.DeviceName + "...")
			}
			continue
		}
		if !res.OK {
			close(doneHandshake)
			_ = conn.Close()
			if res.Error == "" {
				res.Error = "Authentication failed"
			}
			return nil, fmt.Errorf("%s", res.Error)
		}
		pc.SessionToken = res.SessionToken
		pc.UDPPort = res.UDPPort
		pc.MediaSessionID = res.MediaSessionID
		pc.Capabilities = res.Capabilities
		if len(res.Monitors) > 0 {
			pc.Monitors = res.Monitors
		}
		if res.Trusted {
			cfg.TrustDevice(pc.DeviceID, pc.DeviceName, peerFP)
		}
		break
	}

	close(doneHandshake)
	_ = conn.SetReadDeadline(time.Time{})

	// Launch lightweight 2-way Direct UDP Media Plane if host & local settings allow it
	if pc.UDPPort > 0 && pc.MediaSessionID != 0 && cfg.GetSettings().UseDirectUDP {
		if uc, uErr := StartUDPMediaClient(
			host,
			pc.UDPPort,
			pc.MediaSessionID,
			func(pkt []byte) {
				if cb.OnFrame != nil {
					cb.OnFrame(pkt)
				}
			},
			func(pkt []byte) {
				if cb.OnSystemAudio != nil {
					cb.OnSystemAudio(pkt)
				}
			},
			func(rttMs int64, lossPct int) {
				if cb.OnTransportStats != nil {
					cb.OnTransportStats("udp", rttMs, lossPct)
				}
			},
		); uErr == nil {
			pc.udpCli = uc
		}
	}

	go pc.readLoop()
	go pc.pingLoop()
	return pc, nil
}

func (pc *PeerClient) SendJSON(msgType, reqID string, payload any) error {
	b, err := MarshalEnvelope(msgType, reqID, payload)
	if err != nil {
		return err
	}
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	if pc.closed {
		return fmt.Errorf("connection closed")
	}
	_ = pc.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return pc.conn.WriteMessage(websocket.TextMessage, b)
}

func (pc *PeerClient) SendBinary(data []byte) error {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	if pc.closed {
		return fmt.Errorf("connection closed")
	}
	_ = pc.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return pc.conn.WriteMessage(websocket.BinaryMessage, data)
}

func (pc *PeerClient) UsingUDP() bool {
	return pc != nil && pc.udpCli != nil && pc.udpCli.IsReady()
}

func (pc *PeerClient) RequestKeyframe() {
	if pc == nil {
		return
	}
	if pc.udpCli != nil && pc.udpCli.IsReady() {
		pc.udpCli.SendPLI()
		return
	}
	_ = pc.SendJSON("request_keyframe", "", map[string]any{})
}

func (pc *PeerClient) Close() {
	pc.closeOnce.Do(func() {
		pc.writeMu.Lock()
		pc.closed = true
		pc.writeMu.Unlock()
		if pc.udpCli != nil {
			pc.udpCli.Close()
		}
		_ = pc.conn.Close()
	})
}

func (pc *PeerClient) pingLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		pc.writeMu.Lock()
		c := pc.closed
		pc.writeMu.Unlock()
		if c {
			return
		}
		if err := pc.SendJSON("ping", "", PingMsg{ClientTime: time.Now().UnixMilli()}); err != nil {
			pc.Close()
			return
		}
	}
}

func (pc *PeerClient) readLoop() {
	defer func() {
		pc.Close()
		if pc.cb.OnDisconnect != nil {
			pc.cb.OnDisconnect("Disconnected from " + pc.DeviceName)
		}
	}()

	for {
		// 45s watchdog rides out brief Wi-Fi drops while still catching dead peers cleanly
		_ = pc.conn.SetReadDeadline(time.Now().Add(45 * time.Second))
		mt, data, err := pc.conn.ReadMessage()
		if err != nil {
			return
		}
		if mt == websocket.BinaryMessage {
			if len(data) > 1 {
				switch data[0] {
				case 0x01, 0x05:
					if pc.cb.OnFrame != nil {
						pc.cb.OnFrame(data)
					}
				case 0x02, 0x03:
					if pc.cb.OnMediaFrame != nil {
						pc.cb.OnMediaFrame(pc.DeviceName, data)
					}
				case 0x04:
					if pc.cb.OnSystemAudio != nil {
						pc.cb.OnSystemAudio(data)
					}
				}
			}
			continue
		}
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.ReqID != "" {
			pc.pendingMu.Lock()
			ch, ok := pc.pending[env.ReqID]
			if ok {
				delete(pc.pending, env.ReqID)
			}
			pc.pendingMu.Unlock()
			if ok {
				ch <- env.Payload
				continue
			}
		}
		switch env.Type {
		case "pong":
			var p PingMsg
			if json.Unmarshal(env.Payload, &p) == nil && pc.cb.OnPong != nil {
				rtt := time.Now().UnixMilli() - p.ClientTime
				if rtt < 0 {
					rtt = 0
				}
				pc.cb.OnPong(rtt)
			}
		case "clipboard_sync":
			var cm ClipboardMsg
			if json.Unmarshal(env.Payload, &cm) == nil && pc.cb.OnClipboard != nil {
				pc.cb.OnClipboard(cm)
			}
		case "stream_status":
			var sm StreamStatusMsg
			if json.Unmarshal(env.Payload, &sm) == nil && pc.cb.OnStreamStatus != nil {
				pc.cb.OnStreamStatus(sm)
			}
		case "control_state":
			var cs ControlStateMsg
			if json.Unmarshal(env.Payload, &cs) == nil && pc.cb.OnControlState != nil {
				pc.cb.OnControlState(cs)
			}
		}
	}
}

func (pc *PeerClient) request(msgType string, payload any, timeout time.Duration) (json.RawMessage, error) {
	reqID := randomHex(8)
	ch := make(chan json.RawMessage, 1)
	pc.pendingMu.Lock()
	pc.pending[reqID] = ch
	pc.pendingMu.Unlock()

	if err := pc.SendJSON(msgType, reqID, payload); err != nil {
		pc.pendingMu.Lock()
		delete(pc.pending, reqID)
		pc.pendingMu.Unlock()
		return nil, err
	}

	select {
	case resp := <-ch:
		return resp, nil
	case <-time.After(timeout):
		pc.pendingMu.Lock()
		delete(pc.pending, reqID)
		pc.pendingMu.Unlock()
		return nil, fmt.Errorf("request timed out")
	}
}

func (pc *PeerClient) ListRemoteDir(path string) (FSListResp, error) {
	raw, err := pc.request("fs_list_req", FSListReq{Path: path}, 10*time.Second)
	if err != nil {
		return FSListResp{}, err
	}
	var resp FSListResp
	err = json.Unmarshal(raw, &resp)
	return resp, err
}

func (pc *PeerClient) MkdirRemote(path string) (FSMkdirResp, error) {
	raw, err := pc.request("fs_mkdir_req", FSMkdirReq{Path: path}, 10*time.Second)
	if err != nil {
		return FSMkdirResp{}, err
	}
	var resp FSMkdirResp
	err = json.Unmarshal(raw, &resp)
	return resp, err
}

func (pc *PeerClient) StreamUpload(fileName, destDir, relPath string, body io.Reader, contentLength int64) (map[string]any, error) {
	endpoint := fmt.Sprintf("https://%s:%d/peer/upload", pc.Host, pc.Port)
	req, err := http.NewRequest(http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	if contentLength > 0 {
		req.ContentLength = contentLength
	}
	req.Header.Set("X-Aether-Token", pc.SessionToken)
	req.Header.Set("X-File-Name-B64", base64.StdEncoding.EncodeToString([]byte(fileName)))
	if destDir != "" {
		req.Header.Set("X-Dest-Dir-B64", base64.StdEncoding.EncodeToString([]byte(destDir)))
	}
	if relPath != "" {
		req.Header.Set("X-Rel-Path-B64", base64.StdEncoding.EncodeToString([]byte(relPath)))
	}

	resp, err := pc.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("upload failed (%d): %s", resp.StatusCode, string(b))
	}
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out, nil
}

func (pc *PeerClient) StreamDownload(remotePath string) (*http.Response, error) {
	endpoint := fmt.Sprintf("https://%s:%d/peer/download?path=%s", pc.Host, pc.Port, url.QueryEscape(remotePath))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Aether-Token", pc.SessionToken)
	return pc.httpCli.Do(req)
}

func (pc *PeerClient) TransferInit(reqBody transfer.InitRequest) (*transfer.InitResponse, error) {
	b, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("https://%s:%d/peer/transfer/init", pc.Host, pc.Port)
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Aether-Token", pc.SessionToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := pc.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("transfer init failed (%d): %s", resp.StatusCode, string(raw))
	}
	var out transfer.InitResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (pc *PeerClient) TransferPiece(transferID string, index int, pieceSHA256 string, body io.Reader, contentLength int64) (*transfer.PieceResponse, error) {
	endpoint := fmt.Sprintf("https://%s:%d/peer/transfer/piece?id=%s&index=%d", pc.Host, pc.Port, url.QueryEscape(transferID), index)
	req, err := http.NewRequest(http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	req.Header.Set("X-Aether-Token", pc.SessionToken)
	if pieceSHA256 != "" {
		req.Header.Set("X-Piece-SHA256", pieceSHA256)
	}
	resp, err := pc.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("piece %d failed (%d): %s", index, resp.StatusCode, string(raw))
	}
	var out transfer.PieceResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (pc *PeerClient) TransferComplete(transferID string) (*transfer.CompleteResponse, error) {
	endpoint := fmt.Sprintf("https://%s:%d/peer/transfer/complete?id=%s", pc.Host, pc.Port, url.QueryEscape(transferID))
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Aether-Token", pc.SessionToken)
	resp, err := pc.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("transfer complete failed (%d): %s", resp.StatusCode, string(raw))
	}
	var out transfer.CompleteResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (pc *PeerClient) TransferCancel(transferID string) error {
	endpoint := fmt.Sprintf("https://%s:%d/peer/transfer/cancel?id=%s", pc.Host, pc.Port, url.QueryEscape(transferID))
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Aether-Token", pc.SessionToken)
	resp, err := pc.httpCli.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}
