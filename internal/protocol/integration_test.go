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
	"pc-share/internal/transfer"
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

	// Regression test for Issue #1: calling ListMonitors > 2000 times must NEVER exhaust Go's Windows callback table!
	for i := 0; i < 2500; i++ {
		if len(winapi.ListMonitorsUncached()) == 0 {
			t.Fatalf("ListMonitorsUncached returned 0 at iteration %d", i)
		}
	}
	t.Log("Regression check passed: 2500x ListMonitorsUncached without syscall.NewCallback exhaustion")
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
	st.FileAccessMode = "folders"
	st.SharedFolders = []string{receiveDir}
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

	// 4. Verify Direct UDP 2-way handshake completes & stream H.264 (0x05) over Direct UDP!
	udpDeadline := time.Now().Add(2 * time.Second)
	for !pc.UsingUDP() && time.Now().Before(udpDeadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !pc.UsingUDP() {
		t.Fatal("expected Direct UDP 2-way handshake (UDP_HELLO <-> UDP_ACK) to complete on localhost")
	}
	t.Logf("Direct UDP media plane active (port=%d sessionID=0x%08x)", pc.UDPPort, pc.MediaSessionID)

	if err := pc.SendJSON("stream_config", "", protocol.StreamConfig{
		Streaming:     true,
		MonitorIndex:  0,
		Quality:       58,
		FPS:           60,
		ScalePct:      75,
		Codec:         "h264",
		BitrateKbps:   4000,
		ForceKeyframe: true,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case pkt := <-frameCh:
		if len(pkt) < 16 || pkt[0] != 0x05 {
			t.Fatalf("expected H.264 0x05 frame over Direct UDP, got len=%d type=0x%02x", len(pkt), pkt[0])
		}
		t.Logf("Received live Direct-UDP H.264 frame: isIDR=%v size=%.1f KB", (pkt[1]&1) != 0, float64(len(pkt))/1024)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for H.264 video frame over Direct UDP")
	}
	// Test instant UDP PLI keyframe recovery
	pc.RequestKeyframe()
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

	// 6. Download round-trip + FileAccessMode folder-jail enforcement!
	dlResp, err := pc.StreamDownload(savedPath)
	if err != nil {
		t.Fatalf("StreamDownload failed: %v", err)
	}
	dlBytes, err := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if err != nil || !bytes.Equal(dlBytes, sampleData) {
		t.Fatalf("downloaded bytes mismatch")
	}

	// Verify server-side folder jail rejects browsing or downloading outside SharedFolders!
	secretFile := filepath.Join(tmpDir, "outside-secret.txt")
	_ = os.WriteFile(secretFile, []byte("top-secret"), 0600)
	if secResp, secErr := pc.StreamDownload(secretFile); secErr == nil {
		secResp.Body.Close()
		if secResp.StatusCode != 403 {
			t.Fatalf("SECURITY FAILURE: StreamDownload returned HTTP %d for file outside SharedFolders (want 403)!", secResp.StatusCode)
		}
	}
	outList, err := pc.ListRemoteDir(tmpDir)
	if err != nil || outList.Error == "" {
		t.Fatalf("SECURITY FAILURE: ListRemoteDir allowed browsing outside SharedFolders! resp=%+v", outList)
	}
	t.Log("FileAccessMode=folders jail verified (blocked outside read & browse)")

	// Verify drop_only blocks remote browsing completely!
	stDrop := serverCfg.GetSettings()
	stDrop.FileAccessMode = "drop_only"
	serverCfg.UpdateSettings(stDrop)
	dropList, err := pc.ListRemoteDir("")
	if err != nil || dropList.Error == "" {
		t.Fatalf("SECURITY FAILURE: drop_only allowed remote browsing! resp=%+v", dropList)
	}
	// Restore folders mode for remaining chunked transfer test
	stDrop.FileAccessMode = "folders"
	serverCfg.UpdateSettings(stDrop)
	t.Log("FileAccessMode=drop_only browse restriction verified")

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

	// 8. BitTorrent-style Multi-Piece Parallel Chunked Transfer + Hash Rejection + Resume!
	chunkPayload := bytes.Repeat([]byte("AetherDesk Multi-GB Chunked Swarm Piece Test 0123456789! "), 40000) // ~2.28 MB across 5 pieces of 512 KB
	const pieceSize int64 = 512 * 1024
	totalPieces := int((int64(len(chunkPayload)) + pieceSize - 1) / pieceSize)

	initRes, err := pc.TransferInit(transfer.InitRequest{
		TransferID:  "swarm-test-001",
		FileName:    "LargeGameBackup.iso",
		DestDir:     receiveDir,
		TotalSize:   int64(len(chunkPayload)),
		PieceSize:   pieceSize,
		TotalPieces: totalPieces,
	})
	if err != nil || len(initRes.MissingPieces) != totalPieces {
		t.Fatalf("TransferInit failed: err=%v missing=%d want=%d", err, len(initRes.MissingPieces), totalPieces)
	}

	// Send pieces 2 and 0 out-of-order first (verifying random-access WriteAt!)
	sendOne := func(idx int, badHash bool) error {
		start := int64(idx) * pieceSize
		end := start + pieceSize
		if end > int64(len(chunkPayload)) {
			end = int64(len(chunkPayload))
		}
		part := chunkPayload[start:end]
		sum := sha256.Sum256(part)
		h := hex.EncodeToString(sum[:])
		if badHash {
			h = "0000000000000000000000000000000000000000000000000000000000000000"
		}
		_, err := pc.TransferPiece("swarm-test-001", idx, h, bytes.NewReader(part), int64(len(part)))
		return err
	}

	// Bad SHA-256 hash MUST be rejected!
	if err := sendOne(0, true); err == nil {
		t.Fatal("expected corrupted piece hash to be rejected")
	}
	if err := sendOne(2, false); err != nil {
		t.Fatalf("piece 2 failed: %v", err)
	}
	if err := sendOne(0, false); err != nil {
		t.Fatalf("piece 0 failed: %v", err)
	}

	// Simulate reconnect/resume: re-init same TransferID -> receiver must report ONLY remaining missing pieces!
	resumeRes, err := pc.TransferInit(transfer.InitRequest{
		TransferID:  "swarm-test-001",
		FileName:    "LargeGameBackup.iso",
		DestDir:     receiveDir,
		TotalSize:   int64(len(chunkPayload)),
		PieceSize:   pieceSize,
		TotalPieces: totalPieces,
	})
	if err != nil || !resumeRes.Resumed || resumeRes.ReceivedCount != 2 || len(resumeRes.MissingPieces) != totalPieces-2 {
		t.Fatalf("Resume failed: err=%v resumed=%v rec=%d missing=%v", err, resumeRes.Resumed, resumeRes.ReceivedCount, resumeRes.MissingPieces)
	}
	t.Logf("Chunked resume verified: %d/%d already on disk, missing=%v", resumeRes.ReceivedCount, totalPieces, resumeRes.MissingPieces)

	for _, idx := range resumeRes.MissingPieces {
		if err := sendOne(idx, false); err != nil {
			t.Fatalf("resumed piece %d failed: %v", idx, err)
		}
	}

	comp, err := pc.TransferComplete("swarm-test-001")
	if err != nil {
		t.Fatalf("TransferComplete failed: %v", err)
	}
	gotBytes, err := os.ReadFile(comp.SavedPath)
	if err != nil || !bytes.Equal(gotBytes, chunkPayload) {
		t.Fatalf("assembled chunked file byte mismatch! err=%v got=%d want=%d", err, len(gotBytes), len(chunkPayload))
	}
	t.Logf("Chunked swarm transfer finalized & verified: %s (%d bytes, %d pieces)", comp.FileName, comp.Size, comp.TotalPieces)

	// 9. Trusted 1-click reconnect without PIN + Host Ctrl+Alt+P control revocation + audio_config toggle
	pc.Close()
	ctrlCh := make(chan protocol.ControlStateMsg, 4)
	pc2, err := protocol.ConnectToPeer(context.Background(), clientCfg, "127.0.0.1", serverCfg.ServicePort, "", serverCfg.Fingerprint(), protocol.PeerClientCallbacks{
		OnControlState: func(msg protocol.ControlStateMsg) {
			ctrlCh <- msg
		},
	})
	if err != nil {
		t.Fatalf("trusted reconnect failed: %v", err)
	}
	defer pc2.Close()

	// Toggle remote system audio on & off cleanly
	if err := pc2.SendJSON("audio_config", "", protocol.AudioConfig{Enabled: true}); err != nil {
		t.Fatalf("audio_config enable failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := pc2.SendJSON("audio_config", "", protocol.AudioConfig{Enabled: false}); err != nil {
		t.Fatalf("audio_config disable failed: %v", err)
	}

	// Simulate host pressing Ctrl+Alt+P to take back control
	peerSrv.NotifyControlState(false)
	select {
	case cs := <-ctrlCh:
		if cs.Allowed {
			t.Fatalf("expected Allowed=false on host take-back, got true")
		}
		t.Logf("Host control take-back verified: %q", cs.Message)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for control_state revocation")
	}

	peerSrv.NotifyControlState(true)
	select {
	case cs := <-ctrlCh:
		if !cs.Allowed {
			t.Fatalf("expected Allowed=true on host resume, got false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for control_state resume")
	}
}

func TestWindowsNativeClipboardRoundTrip(t *testing.T) {
	prev, hadPrev := winapi.ReadClipboard()
	defer func() {
		if hadPrev && prev.Kind == "text" {
			_ = winapi.WriteClipboardText(prev.Text)
		}
	}()

	const marker = "AetherDesk-Shared-Clipboard-RoundTrip-OK-✓"
	if err := winapi.WriteClipboardText(marker); err != nil {
		t.Fatalf("WriteClipboardText failed: %v", err)
	}
	got, ok := winapi.ReadClipboard()
	if !ok || got.Kind != "text" || got.Text != marker {
		t.Fatalf("ReadClipboard mismatch: ok=%v kind=%q text=%q want=%q", ok, got.Kind, got.Text, marker)
	}
	t.Log("Native Windows HWND_MESSAGE clipboard write+read round-trip verified")
}
