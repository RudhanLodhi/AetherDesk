package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"pc-share/internal/config"
	"pc-share/internal/discovery"
	"pc-share/internal/protocol"
	"pc-share/internal/ui"
	"pc-share/internal/winapi"
)

func main() {
	noWindow := flag.Bool("background", false, "Start minimized in system tray without opening the UI window")
	flag.Parse()

	winapi.EnableDPIAwareness()
	winapi.SetHighResTimer()
	defer winapi.RestoreHighResTimer()

	cfg, err := config.Load()
	if err != nil {
		winapi.ShowErrorDialog(config.AppName+" Error", fmt.Sprintf("Could not initialize configuration:\n%v", err))
		os.Exit(1)
	}

	// Single-instance guard: double-clicking AetherDesk.exe again wakes the running UI cleanly!
	mutexHandle, isPrimary := winapi.AcquireSingleInstance("Local\\AetherDesk_SingleInstance_v1")
	if !isPrimary {
		if !*noWindow {
			_ = winapi.WakeRunningInstance(cfg.DataDir())
		}
		os.Exit(0)
	}
	if mutexHandle != 0 {
		defer winapi.ReleaseSingleInstance(mutexHandle)
	}

	quitCh := make(chan struct{})
	closeQuit := func() {
		select {
		case <-quitCh:
		default:
			close(quitCh)
		}
	}

	disc := discovery.New(cfg)
	uiSrv := ui.NewServer(cfg, disc, closeQuit)

	peerSrv := protocol.NewPeerServer(cfg, protocol.PeerServerCallbacks{
		OnApprovalRequest:   uiSrv.OnApprovalRequest,
		OnApprovalCancelled: uiSrv.OnApprovalCancelled,
		OnPeerConnected: func(deviceID, deviceName, remoteIP, fingerprint string) {
			disc.RegisterPeer(deviceID, deviceName, remoteIP, config.DefaultServicePort, fingerprint, discovery.CurrentOSName())
		},
		OnClipboardRemote:  uiSrv.OnRemoteClipboard,
		OnMediaFrame:       uiSrv.OnMediaFrame,
		OnFileReceived:     uiSrv.OnFileReceived,
		OnTransferOffer:    uiSrv.OnTransferOffer,
		OnTransferProgress: uiSrv.OnTransferProgress,
		OnSessionsChanged:  uiSrv.OnSessionsChanged,
	})
	if err := peerSrv.Start(); err != nil {
		winapi.ShowErrorDialog(config.AppName+" Error", fmt.Sprintf("Could not start encrypted LAN listener:\n%v", err))
		os.Exit(1)
	}
	defer peerSrv.Stop()

	disc.Start()
	defer disc.Stop()

	clipMon := winapi.NewClipboardMonitor(uiSrv.OnLocalClipboardChange)
	clipMon.Start()
	defer clipMon.Stop()

	uiSrv.AttachBackends(peerSrv, clipMon)

	appURL, err := uiSrv.Start()
	if err != nil {
		winapi.ShowErrorDialog(config.AppName+" Error", fmt.Sprintf("Could not start local UI server:\n%v", err))
		os.Exit(1)
	}
	defer uiSrv.Stop()

	winapi.WriteWakeFile(cfg.DataDir(), uiSrv.WakeURL())
	defer winapi.RemoveWakeFile(cfg.DataDir())

	tray := winapi.RunTray("AetherDesk — Local Wi-Fi Link ("+cfg.GetDeviceName()+")", winapi.TrayCallbacks{
		OnOpenUI: func() {
			winapi.LaunchAppWindow(appURL, cfg.DataDir())
		},
		OnCopyPIN: func() {
			_ = winapi.WriteClipboardText(cfg.GetPIN())
		},
		OnOpenReceived: func() {
			winapi.OpenFolder(cfg.GetSettings().ReceiveFolder)
		},
		OnToggleControl: func() {
			uiSrv.ToggleHostControl()
		},
		OnDisconnectAll: func() {
			peerSrv.DisconnectAll()
			uiSrv.DisconnectPeer()
		},
		OnQuit: closeQuit,
	})
	defer tray.Close()

	if !*noWindow {
		winapi.LaunchAppWindow(appURL, cfg.DataDir())
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case <-quitCh:
	case <-sigCh:
	}
}
