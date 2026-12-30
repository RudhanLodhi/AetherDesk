package protocol_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pc-share/internal/config"
	"pc-share/internal/protocol"
	"pc-share/internal/winapi"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestScreenCaptureDiffAndIcon(t *testing.T) {
	winapi.EnableDPIAwareness()
	mons := winapi.ListMonitors()
	if len(mons) == 0 {
		t.Fatal("expected at least 1 monitor")
	}

	cap := winapi.NewScreenCapturer()
	defer cap.Close()

	// Warm up GDI DIBSection once, then measure steady-state frame latency!
	_, _, _ = cap.CaptureDiffPacket(mons[0], 72, 100, true, time.Now().UnixMilli())

	start := time.Now()
	pkt, tiles, err := cap.CaptureDiffPacket(mons[0], 72, 100, true, time.Now().UnixMilli())
	if err != nil {
		t.Fatalf("CaptureDiffPacket keyframe failed: %v", err)
	}
	if len(pkt) < 16 || pkt[0] != 0x01 || pkt[1] != 0x01 || tiles == 0 {
		t.Fatalf("unexpected keyframe packet: len=%d tiles=%d", len(pkt), tiles)
	}
	t.Logf("DXGI GPU active=%v | Warm 100%% (%dx%d): %d strips, %.1f KB in %v",
		cap.UsingDXGI(), mons[0].Width, mons[0].Height, tiles, float64(len(pkt))/1024, time.Since(start))

	start75 := time.Now()
	pkt75, tiles75, err := cap.CaptureDiffPacket(mons[0], 58, 75, true, time.Now().UnixMilli())
	if err != nil || len(pkt75) < 16 {
		t.Fatalf("CaptureDiffPacket 75%% failed: err=%v len=%d", err, len(pkt75))
	}
	t.Logf("Warm Game Mode 75%%: %d strips, %.1f KB in %v",
		tiles75, float64(len(pkt75))/1024, time.Since(start75))

	start50 := time.Now()
	pkt50, tiles50, err := cap.CaptureDiffPacket(mons[0], 55, 50, true, time.Now().UnixMilli())
	if err != nil || len(pkt50) < 16 {
		t.Fatalf("CaptureDiffPacket 50%% failed: err=%v len=%d", err, len(pkt50))
	}
	t.Logf("Warm Ultra-Fast 50%%: %d strips, %.1f KB in %v",
		tiles50, float64(len(pkt50))/1024, time.Since(start50))

	// Verify multi-size ICO generator produces valid ICO header
	ico := winapi.BuildMultiSizeICO()
	if len(ico) < 100 || ico[0] != 0 || ico[1] != 0 || ico[2] != 1 {
		t.Fatalf("invalid ICO generated: len=%d", len(ico))
	}

	// Verify logical drives enumeration
	drives := winapi.ListLogicalDrives()
	if len(drives) == 0 {
		t.Fatal("expected at least 1 logical drive")
	}
}

func TestEndToEndTLSProtocolAndEdgeCases(t *testing.T) {
	tmpDir := t.TempDir()
	receiveDir := filepath.Join(tmpDir, "received")
	_ = os.MkdirAll(receiveDir, 0755)

	serverCfg, err := config.LoadFromDir(filepath.Join(tmpDir, "server-data"))
	if err != nil {
		t.Fatal(err)
	}
	serverCfg.ServicePort = freePort(t)
	st := serverCfg.GetSettings()
	st.ReceiveFolder = receiveDir
	st.AutoAcceptWithPIN = false
	st.AllowFileTransfer = true
	st.AllowRemoteControl = true
	st.SyncClipboard = true
	st.SyncClipboardText = true
	st.SyncClipboardImage = true
	st.AllowMicBridge = true
	st.AllowCameraBridge = true
	serverCfg.UpdateSettings(st)

	var peerSrv *protocol.PeerServer
	fileRecCh := make(chan protocol.FileReceivedEvent, 4)
	clipRecCh := make(chan protocol.ClipboardMsg, 2)
	mediaRecCh := make(chan []byte, 4)
	approvalCancelCh := make(chan string, 2)
	approveMode := "cancel_test"

	peerSrv = protocol.NewPeerServer(serverCfg, protocol.PeerServerCallbacks{
		OnApprovalRequest: func(req protocol.ApprovalRequest) {
			if approveMode == "trust" {
				go peerSrv.ResolveApproval(req.ID, true, true)
			}
			// In cancel_test mode, do NOT respond so client cancellation is tested!
		},
		OnApprovalCancelled: func(id string) {
			approvalCancelCh <- id
		},
		OnFileReceived: func(ev protocol.FileReceivedEvent) {
			fileRecCh <- ev
		},
		OnClipboardRemote: func(msg protocol.ClipboardMsg) {
			clipRecCh <- msg
		},
		OnMediaFrame: func(_ string, pkt []byte) {
			cp := make([]byte, len(pkt))
			copy(cp, pkt)
			mediaRecCh <- cp
		},
	})
	if err := peerSrv.Start(); err != nil {
		t.Fatalf("PeerServer.Start failed: %v", err)
	}
	defer peerSrv.Stop()

	clientCfg, err := config.LoadFromDir(filepath.Join(tmpDir, "client-data"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Wrong PIN must be rejected
	if _, err := protocol.ConnectToPeer(context.Background(), clientCfg, "127.0.0.1", serverCfg.ServicePort, "000000", "", protocol.PeerClientCallbacks{}); err == nil {
		t.Fatal("expected wrong PIN to be rejected")
	}

	// 2. Client cancelling mid-approval must immediately cancel host approval modal!
	cancelCtx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	_, err = protocol.ConnectToPeer(cancelCtx, clientCfg, "127.0.0.1", serverCfg.ServicePort, serverCfg.GetPIN(), "", protocol.PeerClientCallbacks{})
	cancel()
	if err == nil {
		t.Fatal("expected cancelled connect to return error")
	}
	select {
	case id := <-approvalCancelCh:
		t.Logf("Host approval modal cancelled cleanly on client abort (id=%s)", id)
	case <-time.After(2 * time.Second):
		t.Fatal("expected OnApprovalCancelled when client disconnects mid-approval")
	}

	// 3. Valid PIN + Approval succeeds over TLS 1.3
	approveMode = "trust"
	frameCh := make(chan []byte, 4)
	pc, err := protocol.ConnectToPeer(context.Background(), clientCfg, "127.0.0.1", serverCfg.ServicePort, serverCfg.GetPIN(), "", protocol.PeerClientCallbacks{
		OnFrame: func(pkt []byte) {
			select {
			case frameCh <- pkt:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("valid ConnectToPeer failed: %v", err)
	}
	defer pc.Close()

	// 4. Request Game Mode 75% screen stream & verify live video frame arrives
	if err := pc.SendJSON("stream_config", "", protocol.StreamConfig{
		Streaming:     true,
		MonitorIndex:  0,
		Quality:       58,
		FPS:           60,
		ScalePct:      75,
		ForceKeyframe: true,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case pkt := <-frameCh:
		if len(pkt) < 16 || pkt[0] != 0x01 {
			t.Fatalf("invalid video frame packet: len=%d", len(pkt))
		}
		t.Logf("Received live TLS 1.3 video frame: %.1f KB", float64(len(pkt))/1024)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for video frame")
	}
	_ = pc.SendJSON("stream_config", "", protocol.StreamConfig{Streaming: false})

	// 5. Folder Drag-and-Drop relative path upload + path-traversal defense!
	sampleData := bytes.Repeat([]byte("AetherDesk encrypted LAN stream! "), 4096)
	expectedSum := sha256.Sum256(sampleData)
	expectedHex := hex.EncodeToString(expectedSum[:])

	upRes, err := pc.StreamUpload("photo.bin", receiveDir, "../../Photos/Trip", bytes.NewReader(sampleData), int64(len(sampleData)))
	if err != nil {
		t.Fatalf("StreamUpload failed: %v", err)
	}
	if upRes["sha256"] != expectedHex {
		t.Fatalf("upload sha256 mismatch")
	}
	savedPath, _ := upRes["savedPath"].(string)
	if !strings.HasPrefix(savedPath, receiveDir) {
		t.Fatalf("SECURITY FAILURE: relative path escaped receiveDir: %s", savedPath)
	}
	if !strings.Contains(savedPath, filepath.Join("Photos", "Trip")) {
		t.Fatalf("expected subfolder structure preserved, got %s", savedPath)
	}
	t.Logf("Safe folder upload verified: %s", savedPath)

	// 6. Download round-trip
	dlResp, err := pc.StreamDownload(savedPath)
	if err != nil {
		t.Fatalf("StreamDownload failed: %v", err)
	}
	dlBytes, err := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if err != nil || !bytes.Equal(dlBytes, sampleData) {
		t.Fatalf("downloaded bytes mismatch")
	}

	// 7. Mic (0x02) & Camera (0x03) binary media bridge + Clipboard + release_all_keys
	if err := pc.SendBinary([]byte{0x02, 0x01, 0xE0, 0x01, 0x10, 0x20}); err != nil {
		t.Fatalf("SendBinary mic failed: %v", err)
	}
	if err := pc.SendBinary([]byte{0x03, 0xFF, 0xD8, 0xFF, 0xD9}); err != nil {
		t.Fatalf("SendBinary cam failed: %v", err)
	}
	for i := 0; i < 2; i++ {
		select {
		case m := <-mediaRecCh:
			t.Logf("Server received encrypted media packet type=0x%02x (%d bytes)", m[0], len(m))
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for media bridge packet")
		}
	}

	_ = pc.SendJSON("release_all_keys", "", map[string]any{})
	_ = pc.SendJSON("clipboard_sync", "", protocol.ClipboardMsg{
		Kind: "text",
		Text: "Synced via AetherDesk!",
		Hash: winapi.ComputeClipboardHash("text", []byte("Synced via AetherDesk!")),
	})
	select {
	case cm := <-clipRecCh:
		if cm.Text != "Synced via AetherDesk!" {
			t.Fatalf("unexpected clipboard text: %q", cm.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for clipboard sync")
	}

	// 8. Trusted 1-click reconnect without PIN
	pc.Close()
	pc2, err := protocol.ConnectToPeer(context.Background(), clientCfg, "127.0.0.1", serverCfg.ServicePort, "", serverCfg.Fingerprint(), protocol.PeerClientCallbacks{})
	if err != nil {
		t.Fatalf("trusted reconnect failed: %v", err)
	}
	pc2.Close()
}
