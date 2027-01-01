(() => {
  const params = new URLSearchParams(window.location.search);
  const TOKEN = params.get("token") || "";
  const THEMES = ["midnight", "ashen", "claude-dark", "claude-light"];

  let ws = null;
  let state = null;
  let activePeer = null;
  let connectMode = "desktop"; // "desktop" or "files"
  let streamActive = false;
  let controlEnabled = true;
  let fitMode = true;
  let fpsModeActive = false;
  let keysLocked = false;
  let fpsHudTimer = null;
  let heldKeysLocal = new Set();
  let currentRemotePath = "";
  let currentParentPath = "";
  let pendingConnectTarget = null;
  let pendingApprovalId = null;
  let pendingOfferId = null;
  let connectAbortCtrl = null;
  let activeTransfers = 0;

  // Differential DOM signatures (zero flicker!)
  let lastPeersSig = "";
  let lastIncomingSig = "";
  let lastTrustedSig = "";
  let lastClipSig = "";
  let lastSharedFoldersSig = "";

  // Zero-queue MJPEG frame dropper + WebCodecs H.264 GPU decoder state
  let decodingVideo = false;
  let queuedVideoBuf = null;
  const supportsWebCodecs = typeof VideoDecoder !== "undefined" && typeof EncodedVideoChunk !== "undefined";
  let videoDecoder = null;
  let h264Width = 0;
  let h264Height = 0;
  let h264WaitingKey = true;
  let lastKeyframeReqAt = 0;
  let activeCodecLabel = "";
  let activeTransport = "TCP";
  let lastLossPct = 0;

  // Input & HUD tracking
  let mouseButtonsHeld = new Set();
  let frameCount = 0;
  let bytesInSec = 0;
  let lastHudTime = performance.now();
  let lastRttMs = null;
  let lastPeerActivity = 0;
  let lastMouseMoveSent = 0;

  // Auto-Reconnect state
  let lastConnectParams = null;
  let reconnecting = false;
  let reconnectInFlight = false;
  let reconnectTimer = null;
  let reconnectAttempt = 0;
  const MAX_RECONNECT_ATTEMPTS = 25;

  // Media Bridge state (Mic & Camera)
  let micSending = false;
  let micStream = null;
  let micAudioCtx = null;
  let micProcessor = null;

  let camSending = false;
  let camStream = null;
  let camTimer = null;
  let camOffCanvas = document.createElement("canvas");
  let camOffCtx = camOffCanvas.getContext("2d");

  let recvAudioMuted = false;
  let recvAudioCtx = null;
  let recvNextPlayTime = 0;
  let recvAudioSinkId = "";
  let recvMediaActiveTimer = null;
  let recvCamDecoding = false;

  // Remote System Audio Playback (WASAPI Loopback 0x04)
  let remoteAudioEnabled = false;
  let sysAudioCtx = null;
  let sysNextPlayTime = 0;

  const $ = (id) => document.getElementById(id);
  const canvas = $("remoteCanvas");
  const ctx = canvas.getContext("2d", { alpha: false });
  const remoteCamCanvas = $("remoteCamCanvas");
  const remoteCamCtx = remoteCamCanvas.getContext("2d", { alpha: false });

  const SVG = {
    laptop: `<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="12" rx="2"/><line x1="2" y1="20" x2="22" y2="20"/></svg>`,
    radar: `<svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12.55a11 11 0 0 1 14.08 0"/><path d="M8.53 16.11a6 6 0 0 1 6.95 0"/><circle cx="12" cy="20" r="1"/></svg>`,
    folder: `<svg class="fs-icon-dir" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9"><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.93a2 2 0 0 1-1.66-.9l-.82-1.2A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13c0 1.1.9 2 2 2Z"/></svg>`,
    file: `<svg class="fs-icon-file" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M14.5 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7.5L14.5 2z"/><polyline points="14 2 14 8 20 8"/></svg>`,
  };

  // --- Theme Engine ---
  function applyTheme(theme, persist = false) {
    if (!THEMES.includes(theme)) theme = "midnight";
    document.documentElement.setAttribute("data-theme", theme);
    try { localStorage.setItem("aetherdesk_theme", theme); } catch (_) {}
    document.querySelectorAll(".theme-swatch").forEach((el) => {
      el.classList.toggle("selected", el.dataset.themeChoice === theme);
    });
    if (persist && state) {
      state.settings.theme = theme;
      api("/api/settings", { method: "POST", json: state.settings }).catch(() => {});
    }
  }
  try {
    const saved = localStorage.getItem("aetherdesk_theme");
    if (saved) applyTheme(saved, false);
  } catch (_) {}

  document.querySelectorAll(".theme-swatch").forEach((el) => {
    el.addEventListener("click", () => {
      applyTheme(el.dataset.themeChoice, true);
      toast(`Switched theme to ${el.querySelector("strong").textContent}`);
    });
  });

  $("btnQuickTheme").onclick = () => {
    const cur = document.documentElement.getAttribute("data-theme") || "midnight";
    const next = THEMES[(THEMES.indexOf(cur) + 1) % THEMES.length];
    applyTheme(next, true);
    const labels = { midnight: "Aether Midnight", ashen: "Ashen Dark", "claude-dark": "Claude Warm Dark", "claude-light": "Claude Parchment" };
    toast(`Theme: ${labels[next]}`);
  };

  async function api(path, opts = {}) {
    const headers = Object.assign({ "X-Local-Token": TOKEN }, opts.headers || {});
    if (opts.json !== undefined) {
      headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(opts.json);
      delete opts.json;
    }
    const res = await fetch(path, { ...opts, headers });
    if (!res.ok) {
      const txt = await res.text();
      throw new Error(txt || `HTTP ${res.status}`);
    }
    return res.json();
  }

  function toast(msg, kind = "ok", actionLabel = null, onAction = null) {
    const el = document.createElement("div");
    el.className = `toast ${kind}`;
    const span = document.createElement("span");
    span.textContent = msg;
    el.appendChild(span);
    if (actionLabel && onAction) {
      const btn = document.createElement("button");
      btn.className = "btn btn-sm btn-secondary";
      btn.textContent = actionLabel;
      btn.onclick = () => { onAction(); el.remove(); };
      el.appendChild(btn);
    }
    $("toastStack").appendChild(el);
    setTimeout(() => {
      el.style.opacity = "0";
      el.style.transform = "translateX(16px)";
      el.style.transition = "all 0.2s ease";
      setTimeout(() => el.remove(), 220);
    }, 4800);
  }

  function switchTab(tabName) {
    releaseAllRemoteInputs();
    if (fpsModeActive && tabName !== "screen") exitFPSMode(true);
    document.querySelectorAll(".nav-item").forEach((t) => t.classList.toggle("active", t.dataset.tab === tabName));
    document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === `view-${tabName}`));
    if (tabName === "screen" && activePeer) {
      // Do NOT auto-start streaming! Only re-focus stage if already streaming.
      if (streamActive) $("screenStage").focus();
    }
    if (tabName === "files" && activePeer && $("fsList").children.length <= 1) {
      loadRemoteDir("");
    }
    if (tabName === "media") {
      refreshMediaDevices();
    }
  }

  document.querySelectorAll(".nav-item").forEach((btn) => {
    btn.addEventListener("click", () => switchTab(btn.dataset.tab));
  });
  $("btnGoDevices").onclick = () => switchTab("devices");

  // --- Desktop App Menu Bar ---
  let openMenuName = null;
  function closeAllMenus() {
    openMenuName = null;
    document.querySelectorAll(".menu-trigger").forEach((b) => b.classList.remove("open"));
    document.querySelectorAll(".menu-dropdown").forEach((d) => d.classList.add("hidden"));
  }
  document.querySelectorAll(".menu-trigger").forEach((trigger) => {
    trigger.addEventListener("click", (e) => {
      e.stopPropagation();
      const name = trigger.dataset.menu;
      if (openMenuName === name) closeAllMenus();
      else {
        closeAllMenus();
        openMenuName = name;
        trigger.classList.add("open");
        $(`menu-${name}`).classList.remove("hidden");
      }
    });
    trigger.addEventListener("mouseenter", () => {
      if (openMenuName && openMenuName !== trigger.dataset.menu) {
        closeAllMenus();
        openMenuName = trigger.dataset.menu;
        trigger.classList.add("open");
        $(`menu-${openMenuName}`).classList.remove("hidden");
      }
    });
  });
  document.addEventListener("click", () => {
    closeAllMenus();
    $("specialKeysMenu").classList.add("hidden");
  });
  document.querySelectorAll(".menu-dropdown button[data-action]").forEach((btn) => {
    btn.addEventListener("click", () => { closeAllMenus(); runAppAction(btn.dataset.action); });
  });

  async function runAppAction(action) {
    switch (action) {
      case "open-received": api("/api/open-folder", { method: "POST", json: {} }).catch(() => {}); break;
      case "screenshot": saveRemoteScreenshot(); break;
      case "firewall": runFirewallHelper(); break;
      case "quit": await api("/api/quit", { method: "POST" }).catch(() => {}); window.close(); break;
      case "manual-connect": switchTab("devices"); $("manualHost").focus(); break;
      case "copy-pin": copyOwnPIN(); break;
      case "rotate-pin": rotateOwnPIN(); break;
      case "toggle-host-control": toggleHostControl(); break;
      case "disconnect-peer": disconnectActivePeer(); break;
      case "kill-switch": triggerKillSwitch(); break;
      case "tab-devices": switchTab("devices"); break;
      case "tab-screen": switchTab("screen"); break;
      case "tab-files": switchTab("files"); break;
      case "tab-media": switchTab("media"); break;
      case "tab-clipboard": switchTab("clipboard"); break;
      case "tab-security": switchTab("security"); break;
      case "theme-midnight": applyTheme("midnight", true); toast("Theme: Aether Midnight"); break;
      case "theme-ashen": applyTheme("ashen", true); toast("Theme: Ashen Dark"); break;
      case "theme-claude-dark": applyTheme("claude-dark", true); toast("Theme: Claude Warm Dark"); break;
      case "theme-claude-light": applyTheme("claude-light", true); toast("Theme: Claude Parchment"); break;
      case "fullscreen": toggleFullscreen(); break;
      case "cmd-palette": openCommandPalette(); break;
      case "type-text": openTypeTextModal(); break;
      case "toggle-fps-mouse": toggleFPSMode(); break;
      case "toggle-key-lock": toggleKeyLock(); break;
      case "combo-win": sendRemoteCombo(["MetaLeft"]); break;
      case "combo-alttab": sendRemoteCombo(["AltLeft", "Tab"]); break;
      case "combo-taskmgr": sendRemoteCombo(["ControlLeft", "ShiftLeft", "Escape"]); break;
      case "combo-lock": sendRemoteCombo(["MetaLeft", "KeyL"]); break;
      case "release-keys": releaseAllRemoteInputs(); toast("Released all remote keys"); break;
      case "diagnostics": showDiagnosticsModal(); break;
      case "shortcuts": showShortcutsModal(); break;
      case "about": showAboutModal(); break;
    }
  }

  function isRemoteKeyboardTarget() {
    if (!activePeer || !controlEnabled) return false;
    if (fpsModeActive || document.pointerLockElement === canvas) return true;
    if (!$("view-screen").classList.contains("active")) return false;
    // Do not hijack keys if a modal is open or user is typing in an input/select/textarea
    const modals = ["cmdModal", "infoModal", "promptModal", "connectModal", "approvalModal"];
    for (const id of modals) {
      if (!$(id).classList.contains("hidden")) return false;
    }
    const ae = document.activeElement;
    if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA" || ae.tagName === "SELECT")) return false;
    return true;
  }

  window.addEventListener("keydown", (e) => {
    heldKeysLocal.add(e.code);

    // FPS Mode Exit Combo: Esc + ~ (Backquote) pressed together!
    if (fpsModeActive) {
      const hasEsc = heldKeysLocal.has("Escape") || e.code === "Escape";
      const hasTilde = heldKeysLocal.has("Backquote") || e.code === "Backquote";
      if (hasEsc && hasTilde) {
        e.preventDefault();
        exitFPSMode(false);
        return;
      }
      // Forward ALL keys (including Escape, WASD, Win, Tab, Space, Shift) straight to the remote game!
      e.preventDefault();
      sendWS("input_key", { code: e.code, down: true });
      return;
    }

    const inRemoteCanvas = isRemoteKeyboardTarget();
    if (e.key === "Escape") {
      if (!$("cmdModal").classList.contains("hidden")) { $("cmdModal").classList.add("hidden"); return; }
      if (!$("infoModal").classList.contains("hidden")) { $("infoModal").classList.add("hidden"); return; }
      if (!$("promptModal").classList.contains("hidden")) { $("promptModal").classList.add("hidden"); return; }
      if (!$("connectModal").classList.contains("hidden")) { cancelConnectModal(); return; }
      closeAllMenus();
      if (!inRemoteCanvas) return;
    }
    if (e.ctrlKey && e.key.toLowerCase() === "k" && !inRemoteCanvas) { e.preventDefault(); openCommandPalette(); return; }
    if (inRemoteCanvas) return;

    if (e.ctrlKey && !e.shiftKey && ["1", "2", "3", "4", "5", "6"].includes(e.key)) {
      e.preventDefault();
      switchTab(["devices", "screen", "files", "media", "clipboard", "security"][Number(e.key) - 1]);
    } else if (e.ctrlKey && e.shiftKey && e.key.toLowerCase() === "d") { e.preventDefault(); triggerKillSwitch(); }
    else if (e.ctrlKey && e.shiftKey && e.key.toLowerCase() === "p") { e.preventDefault(); copyOwnPIN(); }
    else if (e.ctrlKey && e.key.toLowerCase() === "o") { e.preventDefault(); runAppAction("open-received"); }
    else if (e.ctrlKey && e.key.toLowerCase() === "s") { e.preventDefault(); saveRemoteScreenshot(); }
    else if (e.ctrlKey && e.key.toLowerCase() === "q") { e.preventDefault(); runAppAction("quit"); }
    else if (e.key === "F11") { e.preventDefault(); toggleFullscreen(); }
  });

  // --- Local WebSocket Bridge ---
  function connectLocalWS() {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    ws = new WebSocket(`${proto}//${location.host}/ws?token=${encodeURIComponent(TOKEN)}`);
    ws.binaryType = "arraybuffer";

    ws.onopen = () => {
      if (activePeer && streamActive && document.querySelector("#view-screen.active")) {
        startStream(true);
      }
    };

    ws.onmessage = (ev) => {
      if (ev.data instanceof ArrayBuffer) {
        const bytes = new Uint8Array(ev.data);
        if (!bytes.length) return;
        if (bytes[0] === 0x01) handleIncomingVideoPacket(ev.data);
        else if (bytes[0] === 0x02) handleIncomingMicPacket(ev.data);
        else if (bytes[0] === 0x03) handleIncomingCamPacket(bytes);
        else if (bytes[0] === 0x04) handleIncomingSystemAudio(ev.data);
        else if (bytes[0] === 0x05) handleIncomingH264Packet(ev.data);
        return;
      }
      try {
        const msg = JSON.parse(ev.data);
        handleUIEvent(msg.type, msg.payload);
      } catch (_) {}
    };

    ws.onclose = () => {
      if (!activePeer && !reconnecting) {
        $("connStatusPill").innerHTML = `<span class="pulse-dot offline" style="background:var(--danger)"></span><span>Service Offline</span>`;
      }
      setTimeout(connectLocalWS, 1500);
    };
  }

  function sendWS(type, payload) {
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type, payload }));
  }

  function sendWSBinary(buf) {
    if (ws && ws.readyState === WebSocket.OPEN && ws.bufferedAmount < 512 * 1024) {
      ws.send(buf);
    }
  }

  function handleUIEvent(type, payload) {
    switch (type) {
      case "approval_request": showApprovalModal(payload); break;
      case "transfer_offer": showTransferOfferModal(payload); break;
      case "approval_cancelled":
        if (pendingApprovalId && payload && payload.id === pendingApprovalId) {
          pendingApprovalId = null;
          $("approvalModal").classList.add("hidden");
          toast("Incoming connection cancelled by remote peer", "err");
        }
        break;
      case "sessions_updated":
        if (state) { state.incomingSessions = payload || []; renderIncomingSessions(); }
        break;
      case "file_received":
        toast(`Received "${payload.fileName}" from ${payload.fromDevice}`, "ok", "Open", () => {
          api("/api/open-folder", { method: "POST", json: {} }).catch(() => {});
        });
        break;
      case "transfer_progress":
        handleRemoteReceiveProgress(payload);
        break;
      case "clipboard_entry":
        if (state) { state.clipboardHistory = [payload, ...(state.clipboardHistory || [])].slice(0, 25); renderClipboardHistory(); }
        break;
      case "stream_status":
        if (payload.status === "unavailable") {
          $("streamBannerText").textContent = payload.message || "Target screen unavailable.";
          $("streamBanner").classList.remove("hidden");
        } else {
          $("streamBanner").classList.add("hidden");
        }
        break;
      case "control_state":
        controlEnabled = !!(payload && payload.allowed);
        updateControlButton();
        if (!controlEnabled) {
          releaseAllRemoteInputs();
          if (document.pointerLockElement === canvas) document.exitPointerLock();
          $("streamBannerText").textContent = (payload && payload.message) || "Host took back control (Ctrl+Alt+P).";
          $("streamBanner").classList.remove("hidden");
          toast((payload && payload.message) || "Host took back control (Ctrl+Alt+P)", "err");
        } else {
          $("streamBanner").classList.add("hidden");
          toast((payload && payload.message) || "Remote control re-enabled by host");
        }
        break;
      case "host_control_toggled": {
        const allowed = !!(payload && payload.allowed);
        if (state && state.settings) state.settings.allowRemoteControl = allowed;
        $("chkAllowControl").checked = allowed;
        updateHostControlButton(allowed);
        toast(allowed ? "Remote control re-enabled (Ctrl+Alt+P)" : "Control taken back — remote input paused (Ctrl+Alt+P)", allowed ? "ok" : "err");
        refreshState();
        break;
      }
      case "peer_rtt":
        if (activeTransport !== "UDP") lastRttMs = payload.rttMs;
        lastPeerActivity = performance.now();
        $("unstableBanner").classList.add("hidden");
        break;
      case "peer_transport":
        if (payload && payload.transport) {
          activeTransport = String(payload.transport).toUpperCase();
          if (payload.rttMs !== undefined) lastRttMs = payload.rttMs;
          if (payload.lossPct !== undefined) lastLossPct = payload.lossPct;
          lastPeerActivity = performance.now();
          $("unstableBanner").classList.add("hidden");
        }
        break;
      case "connect_status":
        $("modalStatus").textContent = payload.status;
        $("modalStatus").classList.remove("hidden");
        break;
      case "peer_disconnected":
        if (payload && !payload.intentional && lastConnectParams) {
          startAutoReconnect(payload.reason || "Connection dropped");
        } else {
          stopAutoReconnect();
          setActivePeer(null);
          toast((payload && payload.reason) || "Disconnected from remote PC", "err");
        }
        break;
    }
  }

  // --- Hardware-Accelerated WebCodecs H.264 Decoder (0x05 Annex B) ---
  function requestRemoteKeyframeThrottled() {
    const now = performance.now();
    if (now - lastKeyframeReqAt < 350) return;
    lastKeyframeReqAt = now;
    sendWS("request_keyframe", {});
  }

  function resetH264Decoder(askKeyframe = false) {
    if (videoDecoder) {
      try { if (videoDecoder.state !== "closed") videoDecoder.close(); } catch (_) {}
      videoDecoder = null;
    }
    h264Width = 0;
    h264Height = 0;
    h264WaitingKey = true;
    if (askKeyframe && activePeer) requestRemoteKeyframeThrottled();
  }

  function handleIncomingH264Packet(buf) {
    if (!supportsWebCodecs || buf.byteLength < 16) return;
    const view = new DataView(buf);
    const isKey = (view.getUint8(1) & 0x01) !== 0;
    const w = view.getUint16(2);
    const h = view.getUint16(4);
    if (w < 32 || h < 32) return;

    activeCodecLabel = "H.264";
    bytesInSec += buf.byteLength;
    lastPeerActivity = performance.now();
    $("unstableBanner").classList.add("hidden");

    if (!videoDecoder || videoDecoder.state === "closed" || h264Width !== w || h264Height !== h) {
      resetH264Decoder(false);
      h264Width = w;
      h264Height = h;
      h264WaitingKey = true;
      try {
        videoDecoder = new VideoDecoder({
          output: (frame) => {
            const fw = frame.displayWidth || w;
            const fh = frame.displayHeight || h;
            if (canvas.width !== fw || canvas.height !== fh) {
              canvas.width = fw;
              canvas.height = fh;
            }
            canvas.classList.remove("hidden");
            $("screenPlaceholder").classList.add("hidden");
            $("streamBanner").classList.add("hidden");
            ctx.drawImage(frame, 0, 0);
            frame.close();
            frameCount++;
          },
          error: () => {
            resetH264Decoder(true);
          },
        });
        videoDecoder.configure({
          codec: "avc1.42E028", // Constrained Baseline Level 4.0 (up to 1080p60/2K)
          avc: { format: "annexb" },
          hardwareAcceleration: "prefer-hardware",
          optimizeForLatency: true,
        });
      } catch (_) {
        resetH264Decoder(false);
        return;
      }
    }

    if (h264WaitingKey) {
      if (!isKey) {
        requestRemoteKeyframeThrottled();
        return;
      }
      h264WaitingKey = false;
    }

    if (videoDecoder.decodeQueueSize > 4 && !isKey) {
      // Decoder queue falling behind -> snap immediately to a fresh IDR keyframe
      resetH264Decoder(true);
      return;
    }

    try {
      const chunk = new EncodedVideoChunk({
        type: isKey ? "key" : "delta",
        timestamp: Math.round(performance.now() * 1000),
        data: new Uint8Array(buf, 14),
      });
      videoDecoder.decode(chunk);
    } catch (_) {
      resetH264Decoder(true);
    }
  }

  // --- Zero-Queue Low-Latency MJPEG Fallback Frame Renderer ---
  function handleIncomingVideoPacket(buf) {
    activeCodecLabel = "MJPEG";
    if (decodingVideo) {
      // Drop older queued packet unless it was a keyframe and the new one isn't
      queuedVideoBuf = buf;
      return;
    }
    processVideoPacket(buf);
  }

  async function processVideoPacket(buf) {
    decodingVideo = true;
    try {
      await renderBinaryFrame(buf);
    } finally {
      decodingVideo = false;
      if (queuedVideoBuf) {
        const next = queuedVideoBuf;
        queuedVideoBuf = null;
        processVideoPacket(next);
      }
    }
  }

  async function renderBinaryFrame(buf) {
    if (buf.byteLength < 16) return;
    const view = new DataView(buf);
    const w = view.getUint16(2);
    const h = view.getUint16(4);
    const tileCount = view.getUint16(6);

    if (canvas.width !== w || canvas.height !== h) {
      canvas.width = w;
      canvas.height = h;
    }
    canvas.classList.remove("hidden");
    $("screenPlaceholder").classList.add("hidden");
    $("streamBanner").classList.add("hidden");

    bytesInSec += buf.byteLength;
    frameCount++;
    lastPeerActivity = performance.now();
    $("unstableBanner").classList.add("hidden");

    let off = 16;
    const jobs = [];
    for (let i = 0; i < tileCount; i++) {
      if (off + 12 > buf.byteLength) break;
      const tx = view.getUint16(off);
      const ty = view.getUint16(off + 2);
      const tw = view.getUint16(off + 4);
      const th = view.getUint16(off + 6);
      const jlen = view.getUint32(off + 8);
      off += 12;
      if (off + jlen > buf.byteLength) break;
      const blob = new Blob([new Uint8Array(buf, off, jlen)], { type: "image/jpeg" });
      off += jlen;
      jobs.push(createImageBitmap(blob).then((bmp) => ({ bmp, tx, ty, tw, th })));
    }
    try {
      const decoded = await Promise.all(jobs);
      for (const item of decoded) {
        ctx.drawImage(item.bmp, item.tx, item.ty, item.tw, item.th);
        item.bmp.close();
      }
    } catch (_) {}
  }

  // Re-add missing heading rules safely if style.css edit replaced them
  // (No JS needed — checked below!)
  function setHudStats(text, rttMs) {
    $("hudStatsText").textContent = text;
    const bars = $("sigBars");
    bars.className = "sig-bars";
    if (rttMs !== null && rttMs !== undefined) {
      if (rttMs < 25) bars.classList.add("good");
      else if (rttMs < 65) bars.classList.add("mid");
      else bars.classList.add("poor");
    }
  }

  setInterval(() => {
    if (!activePeer || reconnecting) return;
    const now = performance.now();
    const elapsed = Math.max(0.2, (now - lastHudTime) / 1000);
    const fps = Math.round(frameCount / elapsed);
    const kbps = Math.round(bytesInSec / 1024 / elapsed);
    frameCount = 0; bytesInSec = 0; lastHudTime = now;
    const rtt = lastRttMs !== null ? `${lastRttMs} ms` : "— ms";
    const label = fps === 0 ? "Idle" : `${fps} FPS`;
    const prefix = activeCodecLabel ? `${activeTransport} ${activeCodecLabel} • ` : `${activeTransport} • `;
    const lossTag = activeTransport === "UDP" && lastLossPct > 0 ? ` • ${lastLossPct}%L` : "";
    setHudStats(`${prefix}${label} • ${rtt}${lossTag} • ${kbps} KB/s`, lastRttMs);

    if (lastPeerActivity > 0 && now - lastPeerActivity > 4500) {
      $("unstableBanner").classList.remove("hidden");
    }
  }, 1000);

  function stopAutoReconnect() {
    reconnecting = false;
    reconnectAttempt = 0;
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
    $("reconnectOverlay").classList.add("hidden");
    $("unstableBanner").classList.add("hidden");
  }

  function startAutoReconnect(reason) {
    if (reconnecting || !lastConnectParams) return;
    reconnecting = true;
    reconnectAttempt = 0;
    activePeer = null;
    $("unstableBanner").classList.add("hidden");
    $("connStatusPill").innerHTML = `<span class="pulse-dot offline"></span><span>Reconnecting…</span>`;
    $("reconnectTitle").textContent = "Connection Dropped — Reconnecting…";
    $("reconnectSub").textContent = `Waiting for ${lastConnectParams.deviceName} (${lastConnectParams.host}) to come back online…`;
    $("reconnectOverlay").classList.remove("hidden");
    scheduleReconnectAttempt(1200);
  }

  function scheduleReconnectAttempt(delayMs) {
    clearTimeout(reconnectTimer);
    reconnectTimer = setTimeout(tryReconnectOnce, delayMs);
  }

  async function tryReconnectOnce() {
    if (!reconnecting || !lastConnectParams || reconnectInFlight) return;
    reconnectInFlight = true;
    reconnectAttempt++;
    if (reconnectAttempt > MAX_RECONNECT_ATTEMPTS) {
      reconnectInFlight = false;
      stopAutoReconnect();
      setActivePeer(null);
      toast(`Could not reconnect to ${lastConnectParams.deviceName}`, "err");
      lastConnectParams = null;
      return;
    }
    $("reconnectSub").textContent = `Attempt ${reconnectAttempt}/${MAX_RECONNECT_ATTEMPTS} • Waiting for ${lastConnectParams.deviceName} (${lastConnectParams.host})…`;

    // Check passive UDP/ARP discovery for updated IP (NEVER SYN-flood the router during reconnect!)
    if (state && state.discoveredPeers && lastConnectParams.deviceId) {
      const match = state.discoveredPeers.find((p) => p.deviceId === lastConnectParams.deviceId);
      if (match) {
        lastConnectParams.host = match.ip;
        lastConnectParams.port = match.port;
      }
    }

    try {
      const res = await api("/api/connect", {
        method: "POST",
        json: {
          host: lastConnectParams.host,
          port: lastConnectParams.port,
          pin: lastConnectParams.pin || "",
          fingerprint: lastConnectParams.fingerprint || "",
        },
      });
      if (res.ok && res.peer) {
        reconnectInFlight = false;
        stopAutoReconnect();
        lastPeerActivity = performance.now();
        setActivePeer(res.peer);
        if (streamActive) {
          startStream(true);
        }
        if (remoteAudioEnabled) {
          sendWS("audio_config", { enabled: true });
          updateRemoteAudioButton();
        }
        toast(`Reconnected to ${res.peer.deviceName}!`);
        return;
      }
    } catch (_) {}
    reconnectInFlight = false;
    if (reconnecting) {
      const backoff = Math.min(6000, 1800 + reconnectAttempt * 500);
      scheduleReconnectAttempt(backoff);
    }
  }

  $("btnRetryNow").onclick = () => { if (reconnecting) { clearTimeout(reconnectTimer); tryReconnectOnce(); } };
  $("btnCancelReconnect").onclick = () => {
    lastConnectParams = null;
    stopAutoReconnect();
    setActivePeer(null);
    toast("Reconnection cancelled");
  };

  function updateStreamButton() {
    const btn = $("btnToggleStream");
    if (!btn) return;
    btn.textContent = streamActive ? "Stop Stream" : "Start Stream";
    btn.classList.toggle("btn-danger-ghost", streamActive);
    btn.classList.toggle("btn-primary", !streamActive);
  }

  function startStream(forceKeyframe = true) {
    if (!activePeer) return;
    streamActive = true;
    updateStreamButton();
    const parts = $("selQuality").value.split("|").map(Number);
    const q = parts[0] || 65;
    const fps = parts[1] || 60;
    const scale = parts[2] || 100;
    const bitrateKbps = parts[3] || 5000;
    const monIdx = parseInt($("selMonitor").value || "0", 10);
    const wantH264 = supportsWebCodecs && (!state || state.settings.preferH264 !== false);
    if (forceKeyframe) h264WaitingKey = true;
    sendWS("stream_config", {
      streaming: true,
      monitorIndex: monIdx,
      quality: q,
      fps: fps,
      scalePct: scale,
      codec: wantH264 ? "h264" : "mjpeg",
      bitrateKbps: bitrateKbps,
      forceKeyframe: forceKeyframe,
    });
    $("screenStage").focus();
  }

  function stopStream() {
    streamActive = false;
    updateStreamButton();
    if (fpsModeActive) exitFPSMode(true);
    releaseAllRemoteInputs();
    if (activePeer) {
      sendWS("stream_config", { streaming: false });
    }
    resetH264Decoder(false);
    canvas.classList.add("hidden");
    $("streamBanner").classList.add("hidden");
    $("screenPlaceholder").classList.remove("hidden");
    if (activePeer) {
      $("screenPlaceholder").querySelector(".empty-title").textContent = `Connected to ${activePeer.deviceName} — Stream Off`;
      $("screenPlaceholder").querySelector(".empty-sub").textContent = "Desktop video is off (0 KB/s) to keep Wi-Fi latency minimal. Click below whenever you want to stream the screen.";
      $("btnGoDevices").textContent = "Start Desktop Stream";
      $("btnGoDevices").onclick = () => startStream(true);
    }
    setHudStats("Stream Off • 0 KB/s", lastRttMs);
  }

  function setScreenControlsEnabled(enabled) {
    ["btnToggleStream", "selMonitor", "selQuality", "btnControlMode", "btnRemoteAudio", "btnFpsMouse", "btnKeyLock", "btnFitMode", "btnScreenshot", "btnTypeText", "btnSpecialKeys", "btnFullscreen", "btnDisconnectPeer"].forEach((id) => {
      $(id).disabled = !enabled;
    });
  }

  function setActivePeer(peer) {
    activePeer = peer;
    setScreenControlsEnabled(!!peer);
    if (peer) {
      $("connStatusPill").innerHTML = `<span class="pulse-dot online"></span><span>${escapeHtml(peer.deviceName)}</span>`;
      $("screenLiveDot").classList.remove("hidden");
      $("screenPeerName").textContent = `${peer.deviceName} (${peer.host})`;
      $("dropTargetName").textContent = peer.deviceName;
      $("dropDestLabel").textContent = `Drop files or folders to stream directly to ${peer.deviceName}`;
      $("fsTitle").textContent = `${peer.deviceName} — Files`;

      const sel = $("selMonitor");
      sel.innerHTML = "";
      const mons = peer.monitors || [{ index: 0, name: "Primary", width: 1920, height: 1080 }];
      mons.forEach((m, i) => {
        const opt = document.createElement("option");
        opt.value = i;
        opt.textContent = `Display ${i + 1} (${m.width}×${m.height})${m.isPrimary ? " ★" : ""}`;
        sel.appendChild(opt);
      });

      controlEnabled = peer.capabilities ? peer.capabilities.canControl : true;
      updateControlButton();
      updateStreamButton();
      if (!streamActive) {
        canvas.classList.add("hidden");
        $("screenPlaceholder").classList.remove("hidden");
        $("screenPlaceholder").querySelector(".empty-title").textContent = `Connected to ${peer.deviceName} — Stream Off`;
        $("screenPlaceholder").querySelector(".empty-sub").textContent = "Desktop video is off (0 KB/s) to keep Wi-Fi latency minimal. Click below whenever you want to stream the screen.";
        $("btnGoDevices").textContent = "Start Desktop Stream";
        $("btnGoDevices").onclick = () => startStream(true);
      }
    } else {
      streamActive = false;
      updateStreamButton();
      connectMode = "desktop";
      if (fpsModeActive) exitFPSMode(true);
      if (keysLocked) unlockSystemKeys();
      lastRttMs = null;
      lastLossPct = 0;
      activeTransport = "TCP";
      activeCodecLabel = "";
      resetH264Decoder(false);
      if (!reconnecting) {
        remoteAudioEnabled = false;
        updateRemoteAudioButton();
        if (sysAudioCtx) { sysAudioCtx.close().catch(() => {}); sysAudioCtx = null; sysNextPlayTime = 0; }
      }
      if (document.pointerLockElement === canvas) document.exitPointerLock();
      $("connStatusPill").innerHTML = `<span class="pulse-dot offline"></span><span>LAN Ready</span>`;
      $("screenLiveDot").classList.add("hidden");
      $("screenPeerName").textContent = "Not Connected";
      canvas.classList.add("hidden");
      $("streamBanner").classList.add("hidden");
      $("screenPlaceholder").classList.remove("hidden");
      $("screenPlaceholder").querySelector(".empty-title").textContent = "No Active Remote Desktop";
      $("screenPlaceholder").querySelector(".empty-sub").innerHTML = "Select your PC or laptop in <strong>Devices</strong> to view and control its screen over encrypted local Wi-Fi.";
      $("btnGoDevices").textContent = "Browse LAN Devices";
      $("btnGoDevices").onclick = () => switchTab("devices");
      setHudStats("Idle • — ms • 0 KB/s", null);
      $("fsTitle").textContent = "Connect to Browse Remote Files";
      $("fsList").innerHTML = `<div class="empty-mini">Connect to a device to browse drives and download files.</div>`;
      $("fsShortcuts").innerHTML = "";
      $("fsPathBar").textContent = "Not connected";
    }
  }

  function updateControlButton() {
    const btn = $("btnControlMode");
    btn.textContent = controlEnabled ? "Control: ON" : "View Only";
    btn.classList.toggle("active-toggle", controlEnabled);
  }

  function updateRemoteAudioButton() {
    const btn = $("btnRemoteAudio");
    btn.textContent = remoteAudioEnabled ? "Audio: ON" : "Audio: OFF";
    btn.classList.toggle("active-toggle", remoteAudioEnabled);
    btn.classList.toggle("btn-secondary", remoteAudioEnabled);
    btn.classList.toggle("btn-ghost", !remoteAudioEnabled);
  }

  function updateHostControlButton(allowed) {
    const btn = $("btnHostToggleControl");
    if (!btn) return;
    btn.textContent = allowed ? "Take Back Control (Ctrl+Alt+P)" : "Resume Control (Ctrl+Alt+P)";
    btn.classList.toggle("btn-danger-ghost", !allowed);
    btn.classList.toggle("btn-secondary", allowed);
  }

  async function toggleHostControl() {
    try {
      const res = await api("/api/control/toggle", { method: "POST" });
      updateHostControlButton(!!res.allowRemoteControl);
    } catch (e) {
      toast("Could not toggle host control: " + e.message, "err");
    }
  }

  async function ensureSysAudioCtx(sampleRate) {
    if (!sysAudioCtx || sysAudioCtx.sampleRate !== sampleRate) {
      if (sysAudioCtx) sysAudioCtx.close().catch(() => {});
      sysAudioCtx = new (window.AudioContext || window.webkitAudioContext)({ sampleRate });
      sysNextPlayTime = sysAudioCtx.currentTime;
    }
    if (sysAudioCtx.state === "suspended") await sysAudioCtx.resume().catch(() => {});
  }

  const IMA_INDEX_TABLE = [-1, -1, -1, -1, 2, 4, 6, 8, -1, -1, -1, -1, 2, 4, 6, 8];
  const IMA_STEP_TABLE = [
    7, 8, 9, 10, 11, 12, 13, 14, 16, 17, 19, 21, 23, 25, 28, 31, 34, 37, 41, 45,
    50, 55, 60, 66, 73, 80, 88, 97, 107, 118, 130, 143, 157, 173, 190, 209, 230, 253, 279, 307,
    337, 371, 408, 449, 494, 544, 598, 658, 724, 796, 876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066,
    2272, 2499, 2749, 3024, 3327, 3660, 4026, 4428, 4871, 5358, 5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
    15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794, 32767,
  ];

  async function handleIncomingSystemAudio(buf) {
    if (!remoteAudioEnabled || buf.byteLength < 8) return;
    const dv = new DataView(buf);
    const sampleRate = dv.getUint16(1) * 100 || 48000;
    const fmtByte = dv.getUint8(3);
    const codec = (fmtByte >> 4) & 0x0f;
    const channels = Math.max(1, Math.min(2, (fmtByte & 0x0f) || 2));

    let frames = 0;
    if (codec === 1) {
      if (buf.byteLength < 6 + channels * 3) return;
      frames = dv.getUint16(4);
    } else {
      frames = Math.floor(Math.floor((buf.byteLength - 4) / 2) / channels);
    }
    if (frames <= 0) return;

    await ensureSysAudioCtx(sampleRate);
    if (!sysAudioCtx || !remoteAudioEnabled) return;

    const audioBuf = sysAudioCtx.createBuffer(channels, frames, sampleRate);
    if (codec === 1) {
      // 4:1 Stateless IMA-ADPCM decode (fits 12ms stereo in one 587-byte UDP datagram!)
      const pred = new Int32Array(channels);
      const idx = new Int32Array(channels);
      const chData = [];
      for (let c = 0; c < channels; c++) {
        const off = 6 + c * 3;
        pred[c] = dv.getInt16(off, true);
        idx[c] = Math.max(0, Math.min(88, dv.getUint8(off + 2)));
        const arr = audioBuf.getChannelData(c);
        arr[0] = pred[c] / 32768;
        chData.push(arr);
      }
      const bytes = new Uint8Array(buf);
      let inPos = 6 + channels * 3;
      let lowHalf = true;
      for (let f = 1; f < frames; f++) {
        for (let c = 0; c < channels; c++) {
          if (inPos >= bytes.length) break;
          let code;
          if (lowHalf) {
            code = bytes[inPos] & 0x0f;
            lowHalf = false;
          } else {
            code = (bytes[inPos] >> 4) & 0x0f;
            inPos++;
            lowHalf = true;
          }
          const step = IMA_STEP_TABLE[idx[c]];
          let vpdiff = step >> 3;
          if (code & 4) vpdiff += step;
          if (code & 2) vpdiff += step >> 1;
          if (code & 1) vpdiff += step >> 2;
          let p = (code & 8) ? (pred[c] - vpdiff) : (pred[c] + vpdiff);
          if (p > 32767) p = 32767;
          else if (p < -32768) p = -32768;
          pred[c] = p;
          let ni = idx[c] + IMA_INDEX_TABLE[code];
          if (ni < 0) ni = 0;
          else if (ni > 88) ni = 88;
          idx[c] = ni;
          chData[c][f] = p / 32768;
        }
      }
    } else if (channels === 2) {
      const left = audioBuf.getChannelData(0);
      const right = audioBuf.getChannelData(1);
      let off = 4;
      for (let i = 0; i < frames; i++) {
        left[i] = dv.getInt16(off, true) / 32768;
        right[i] = dv.getInt16(off + 2, true) / 32768;
        off += 4;
      }
    } else {
      const ch0 = audioBuf.getChannelData(0);
      let off = 4;
      for (let i = 0; i < frames; i++) {
        ch0[i] = dv.getInt16(off, true) / 32768;
        off += 2;
      }
    }

    const src = sysAudioCtx.createBufferSource();
    src.buffer = audioBuf;
    src.connect(sysAudioCtx.destination);
    const now = sysAudioCtx.currentTime;
    if (sysNextPlayTime < now || sysNextPlayTime > now + 0.14) {
      sysNextPlayTime = now + 0.02; // Tight 20ms low-latency jitter buffer
    }
    src.start(sysNextPlayTime);
    sysNextPlayTime += audioBuf.duration;
  }

  function releaseAllRemoteInputs() {
    mouseButtonsHeld.clear();
    if (activePeer) sendWS("release_all_keys", {});
  }

  // --- Mic & Camera Input Bridge ---
  function markRemoteMediaActive() {
    $("mediaLiveDot").classList.remove("hidden");
    $("mediaRecvChip").textContent = "Receiving Live";
    $("mediaRecvChip").classList.add("chip-ok");
    clearTimeout(recvMediaActiveTimer);
    recvMediaActiveTimer = setTimeout(() => {
      if (!micSending && !camSending) $("mediaLiveDot").classList.add("hidden");
      $("mediaRecvChip").textContent = "Waiting…";
      $("mediaRecvChip").classList.remove("chip-ok");
      $("vuRecvFill").style.width = "0%";
    }, 2500);
  }

  async function refreshMediaDevices() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.enumerateDevices) return;
    try {
      const devices = await navigator.mediaDevices.enumerateDevices();
      const fill = (selId, kind, fallback) => {
        const sel = $(selId);
        const prev = sel.value;
        sel.innerHTML = "";
        const list = devices.filter((d) => d.kind === kind);
        if (!list.length) {
          const opt = document.createElement("option");
          opt.value = ""; opt.textContent = fallback;
          sel.appendChild(opt);
          return;
        }
        list.forEach((d, i) => {
          const opt = document.createElement("option");
          opt.value = d.deviceId;
          opt.textContent = d.label || `${fallback} ${i + 1}`;
          sel.appendChild(opt);
        });
        if (prev) sel.value = prev;
      };
      fill("selMicInput", "audioinput", "Default Microphone");
      fill("selCamInput", "videoinput", "Default Camera");
      fill("selAudioOut", "audiooutput", "Default Speakers / Output");
    } catch (_) {}
  }
  $("btnRefreshMediaDevices").onclick = refreshMediaDevices;

  function updateMediaSendChip() {
    const active = micSending || camSending;
    $("mediaSendChip").textContent = active ? [micSending && "Mic Live", camSending && "Cam Live"].filter(Boolean).join(" • ") : "Idle";
    $("mediaSendChip").classList.toggle("chip-ok", active);
    if (active) $("mediaLiveDot").classList.remove("hidden");
  }

  async function toggleMicSend() {
    if (micSending) {
      micSending = false;
      if (micProcessor) { micProcessor.disconnect(); micProcessor = null; }
      if (micAudioCtx) { micAudioCtx.close().catch(() => {}); micAudioCtx = null; }
      if (micStream) { micStream.getTracks().forEach((t) => t.stop()); micStream = null; }
      $("btnToggleMicSend").textContent = "Share Mic";
      $("btnToggleMicSend").classList.remove("btn-danger-ghost");
      $("btnToggleMicSend").classList.add("btn-primary");
      $("vuSendFill").style.width = "0%";
      updateMediaSendChip();
      toast("Stopped sharing microphone");
      return;
    }

    try {
      const devId = $("selMicInput").value;
      micStream = await navigator.mediaDevices.getUserMedia({
        audio: {
          deviceId: devId ? { exact: devId } : undefined,
          echoCancellation: true,
          noiseSuppression: true,
          autoGainControl: true,
        },
      });
      refreshMediaDevices(); // labels populate after permission grant
      micAudioCtx = new (window.AudioContext || window.webkitAudioContext)({ sampleRate: 48000 });
      const src = micAudioCtx.createMediaStreamSource(micStream);
      micProcessor = micAudioCtx.createScriptProcessor(1024, 1, 1);
      const srCode = Math.round(micAudioCtx.sampleRate / 100);

      micProcessor.onaudioprocess = (ev) => {
        if (!micSending) return;
        const input = ev.inputBuffer.getChannelData(0);
        let peak = 0;
        const pkt = new ArrayBuffer(4 + input.length * 2);
        const dv = new DataView(pkt);
        dv.setUint8(0, 0x02);
        dv.setUint16(1, srCode);
        dv.setUint8(3, 1);
        for (let i = 0; i < input.length; i++) {
          const s = Math.max(-1, Math.min(1, input[i]));
          const abs = Math.abs(s);
          if (abs > peak) peak = abs;
          dv.setInt16(4 + i * 2, s < 0 ? s * 0x8000 : s * 0x7fff, true);
        }
        $("vuSendFill").style.width = `${Math.min(100, Math.round(peak * 160))}%`;
        sendWSBinary(pkt);
      };

      src.connect(micProcessor);
      micProcessor.connect(micAudioCtx.destination);
      micSending = true;
      $("btnToggleMicSend").textContent = "Stop Mic";
      $("btnToggleMicSend").classList.remove("btn-primary");
      $("btnToggleMicSend").classList.add("btn-danger-ghost");
      updateMediaSendChip();
      toast("Streaming microphone over TLS 1.3");
    } catch (e) {
      toast("Microphone access failed: " + e.message, "err");
    }
  }
  $("btnToggleMicSend").onclick = toggleMicSend;

  async function toggleCamSend() {
    if (camSending) {
      camSending = false;
      clearInterval(camTimer); camTimer = null;
      if (camStream) { camStream.getTracks().forEach((t) => t.stop()); camStream = null; }
      $("localCamVideo").srcObject = null;
      $("localCamVideo").classList.add("hidden");
      $("localCamEmpty").classList.remove("hidden");
      $("btnToggleCamSend").textContent = "Share Cam";
      $("btnToggleCamSend").classList.remove("btn-danger-ghost");
      $("btnToggleCamSend").classList.add("btn-primary");
      updateMediaSendChip();
      toast("Stopped sharing camera");
      return;
    }

    try {
      const [w, h, fps] = $("selCamRes").value.split("|").map(Number);
      const devId = $("selCamInput").value;
      camStream = await navigator.mediaDevices.getUserMedia({
        video: {
          deviceId: devId ? { exact: devId } : undefined,
          width: { ideal: w },
          height: { ideal: h },
          frameRate: { ideal: fps },
        },
      });
      refreshMediaDevices();
      const vid = $("localCamVideo");
      vid.srcObject = camStream;
      vid.classList.remove("hidden");
      $("localCamEmpty").classList.add("hidden");

      camSending = true;
      $("btnToggleCamSend").textContent = "Stop Cam";
      $("btnToggleCamSend").classList.remove("btn-primary");
      $("btnToggleCamSend").classList.add("btn-danger-ghost");
      updateMediaSendChip();

      let busy = false;
      camTimer = setInterval(() => {
        if (!camSending || busy || vid.readyState < 2) return;
        const vw = vid.videoWidth || w;
        const vh = vid.videoHeight || h;
        if (camOffCanvas.width !== vw || camOffCanvas.height !== vh) {
          camOffCanvas.width = vw; camOffCanvas.height = vh;
        }
        camOffCtx.drawImage(vid, 0, 0, vw, vh);
        busy = true;
        camOffCanvas.toBlob(async (blob) => {
          try {
            if (blob && camSending) {
              const ab = await blob.arrayBuffer();
              const out = new Uint8Array(1 + ab.byteLength);
              out[0] = 0x03;
              out.set(new Uint8Array(ab), 1);
              sendWSBinary(out.buffer);
            }
          } finally { busy = false; }
        }, "image/jpeg", 0.72);
      }, Math.round(1000 / fps));
      toast("Streaming camera over TLS 1.3");
    } catch (e) {
      toast("Camera access failed: " + e.message, "err");
    }
  }
  $("btnToggleCamSend").onclick = toggleCamSend;

  // Receive Remote Mic PCM Audio & Route to Chosen Output Device (incl. VB-Cable!)
  async function ensureRecvAudioCtx(sampleRate) {
    if (!recvAudioCtx || recvAudioCtx.sampleRate !== sampleRate) {
      if (recvAudioCtx) recvAudioCtx.close().catch(() => {});
      recvAudioCtx = new (window.AudioContext || window.webkitAudioContext)({ sampleRate });
      recvNextPlayTime = recvAudioCtx.currentTime;
      if (recvAudioSinkId && recvAudioCtx.setSinkId) {
        recvAudioCtx.setSinkId(recvAudioSinkId).catch(() => {});
      }
    }
    if (recvAudioCtx.state === "suspended") await recvAudioCtx.resume().catch(() => {});
  }

  async function handleIncomingMicPacket(buf) {
    if (buf.byteLength < 6) return;
    markRemoteMediaActive();
    const dv = new DataView(buf);
    const sampleRate = dv.getUint16(1) * 100 || 48000;
    const count = (buf.byteLength - 4) / 2;
    const floatData = new Float32Array(count);
    let peak = 0;
    for (let i = 0; i < count; i++) {
      const v = dv.getInt16(4 + i * 2, true) / 32768;
      floatData[i] = v;
      if (Math.abs(v) > peak) peak = Math.abs(v);
    }
    $("vuRecvFill").style.width = `${Math.min(100, Math.round(peak * 160))}%`;
    if (recvAudioMuted) return;

    await ensureRecvAudioCtx(sampleRate);
    const audioBuf = recvAudioCtx.createBuffer(1, count, sampleRate);
    audioBuf.copyToChannel(floatData, 0);
    const src = recvAudioCtx.createBufferSource();
    src.buffer = audioBuf;
    src.connect(recvAudioCtx.destination);
    const now = recvAudioCtx.currentTime;
    if (recvNextPlayTime < now || recvNextPlayTime > now + 0.12) {
      recvNextPlayTime = now + 0.015; // Tight 15ms jitter buffer
    }
    src.start(recvNextPlayTime);
    recvNextPlayTime += audioBuf.duration;
  }

  $("selAudioOut").onchange = async () => {
    recvAudioSinkId = $("selAudioOut").value;
    if (recvAudioCtx && recvAudioCtx.setSinkId) {
      try {
        await recvAudioCtx.setSinkId(recvAudioSinkId);
        toast("Routed incoming mic audio to selected output");
      } catch (e) {
        toast("Could not switch output device: " + e.message, "err");
      }
    }
  };

  $("btnMuteRecvAudio").onclick = () => {
    recvAudioMuted = !recvAudioMuted;
    $("btnMuteRecvAudio").textContent = recvAudioMuted ? "Audio: MUTED" : "Audio: ON";
    $("btnMuteRecvAudio").classList.toggle("btn-danger-ghost", recvAudioMuted);
  };

  async function handleIncomingCamPacket(bytes) {
    markRemoteMediaActive();
    if (recvCamDecoding) return;
    recvCamDecoding = true;
    try {
      const blob = new Blob([bytes.subarray(1)], { type: "image/jpeg" });
      const bmp = await createImageBitmap(blob);
      if (remoteCamCanvas.width !== bmp.width || remoteCamCanvas.height !== bmp.height) {
        remoteCamCanvas.width = bmp.width;
        remoteCamCanvas.height = bmp.height;
      }
      remoteCamCtx.drawImage(bmp, 0, 0);
      bmp.close();
      remoteCamCanvas.classList.remove("hidden");
      $("remoteCamEmpty").classList.add("hidden");
    } catch (_) {} finally { recvCamDecoding = false; }
  }

  $("btnMirrorCam").onclick = () => remoteCamCanvas.classList.toggle("mirrored");
  $("btnCopyObsUrl").onclick = () => {
    const u = state && state.self ? state.self.cameraStreamUrl : "";
    if (!u) return;
    navigator.clipboard.writeText(u).catch(() => {});
    toast("Copied MJPEG stream URL for OBS Virtual Camera / VLC");
  };

  // --- Differential State Refresh ---
  async function refreshState() {
    try {
      state = await api("/api/state");
      renderState();
    } catch (_) {}
  }

  function renderState() {
    if (!state) return;
    const self = state.self;
    $("selfName").textContent = self.deviceName;
    $("selfPin").textContent = self.pin;
    $("railPinVal").textContent = self.pin;
    $("selfIps").textContent = (self.localIps && self.localIps.length) ? self.localIps.join(", ") : "No Wi-Fi IP detected";
    $("selfFp").textContent = self.shortFingerprint;
    if (self.cameraStreamUrl) $("obsCamUrlBar").textContent = `OBS / VLC Virtual Cam Feed: ${self.cameraStreamUrl}`;

    if (document.activeElement !== $("inputDeviceName")) $("inputDeviceName").value = self.deviceName;
    if (document.activeElement !== $("inputReceiveFolder")) $("inputReceiveFolder").value = state.settings.receiveFolder;
    if ($("receiveFolderDisplay")) {
      $("receiveFolderDisplay").textContent = state.settings.receiveFolder || "Documents\\AetherDesk";
      $("receiveFolderDisplay").title = state.settings.receiveFolder || "";
    }

    const st = state.settings;
    if (!params.get("theme") && st.theme && document.documentElement.getAttribute("data-theme") !== st.theme) {
      applyTheme(st.theme, false);
    }
    const discOn = st.discoveryEnabled !== false;
    $("chkDiscoveryEnabled").checked = discOn;
    $("btnToggleDiscovery").classList.toggle("on", discOn);
    $("discoveryPillText").textContent = discOn ? "Discovery: ON" : "Discovery: OFF";
    $("btnScanLan").disabled = !discOn;
    $("selfDiscChip").className = discOn ? "chip chip-ok" : "chip";
    $("selfDiscChip").innerHTML = discOn ? `<span class="chip-dot"></span>Discoverable` : `Discovery OFF`;

    $("chkAllowControl").checked = st.allowRemoteControl;
    updateHostControlButton(st.allowRemoteControl);
    $("chkSyncClipText").checked = st.syncClipboardText;
    $("chkSyncClipImage").checked = st.syncClipboardImage;
    $("chkAllowFiles").checked = st.allowFileTransfer;
    const fam = st.fileAccessMode || "drop_only";
    if ($("selFileAccessMode") && document.activeElement !== $("selFileAccessMode")) {
      $("selFileAccessMode").value = fam;
    }
    if ($("sharedFoldersBox")) {
      $("sharedFoldersBox").classList.toggle("hidden", fam !== "folders");
    }
    renderSharedFolders();
    $("chkAllowMic").checked = st.allowMicBridge;
    $("chkAllowCam").checked = st.allowCameraBridge;
    $("chkUseDirectUDP").checked = st.useDirectUdp !== false;
    $("chkPreferH264").checked = st.preferH264 !== false;
    $("chkAutoAccept").checked = st.autoAcceptWithPin;
    $("clipSyncChip").textContent = (st.syncClipboardText || st.syncClipboardImage) ? "Auto-Sync ON" : "Auto-Sync OFF";

    if (state.activePeer && !activePeer && !reconnecting) setActivePeer(state.activePeer);

    renderPeers();
    renderIncomingSessions();
    renderTrustedDevices();
    renderClipboardHistory();
  }

  function renderPeers() {
    const discOn = !state || state.settings.discoveryEnabled !== false;
    const peers = discOn ? (state.discoveredPeers || []) : [];
    const navBadge = $("navPeerCount");
    navBadge.textContent = peers.length;
    navBadge.classList.toggle("hidden", peers.length === 0);
    $("scanStatus").textContent = !discOn ? "Discovery OFF" : (peers.length ? `${peers.length} found on LAN` : "Passive Listen");

    const sig = `${discOn}|` + JSON.stringify(peers.map((p) => [p.deviceId, p.deviceName, p.ip, p.port, p.trusted, p.shortFingerprint]));
    if (sig === lastPeersSig) return;
    lastPeersSig = sig;

    const list = $("peersList");
    if (!discOn) {
      list.innerHTML = `
        <div class="radar-empty">
          <div class="empty-title">LAN Discovery is Turned Off</div>
          <div class="empty-sub">No background broadcasting or scanning is running. Toggle <strong>Discovery: ON</strong> above or connect directly by IP below.</div>
        </div>`;
      return;
    }
    if (!peers.length) {
      list.innerHTML = `
        <div class="radar-empty">
          <div class="radar-rings">${SVG.radar}</div>
          <div class="empty-title">Listening for AetherDesk on LAN…</div>
          <div class="empty-sub">Run <code>AetherDesk.exe</code> on your other PC/laptop, or click <strong>Scan LAN</strong> to check ARP neighbors.</div>
        </div>`;
      return;
    }
    list.innerHTML = "";
    peers.forEach((p) => {
      const card = document.createElement("div");
      card.className = "peer-card";
      card.innerHTML = `
        <div class="peer-left">
          <div class="peer-avatar">${SVG.laptop}</div>
          <div class="peer-info">
            <div class="peer-name">
              <span>${escapeHtml(p.deviceName)}</span>
              ${p.trusted ? `<span class="chip chip-ok">Trusted</span>` : ""}
            </div>
            <div class="peer-meta mono">${escapeHtml(p.ip)}:${p.port} • TLS ${escapeHtml(p.shortFingerprint)}</div>
          </div>
        </div>
        <div class="peer-actions">
          <button class="btn btn-secondary btn-sm btn-peer-files" title="Connect for Files &amp; Drop only (no screen stream)">Files</button>
          <button class="btn btn-primary btn-sm btn-peer-connect">Connect</button>
        </div>
      `;
      card.querySelector(".btn-peer-files").onclick = () => openConnectModal(p, "files");
      card.querySelector(".btn-peer-connect").onclick = () => openConnectModal(p, "desktop");
      list.appendChild(card);
    });
  }

  function renderIncomingSessions() {
    const list = state.incomingSessions || [];
    $("incomingCount").textContent = list.length;
    const sig = JSON.stringify(list.map((s) => [s.sessionId, s.deviceName, s.remoteIp, s.streaming]));
    if (sig === lastIncomingSig) return;
    lastIncomingSig = sig;

    const el = $("incomingList");
    if (!list.length) { el.innerHTML = `<div class="empty-mini">No remote devices currently connected.</div>`; return; }
    el.innerHTML = "";
    list.forEach((s) => {
      const row = document.createElement("div");
      row.className = "mini-item";
      row.innerHTML = `
        <div>
          <strong>${escapeHtml(s.deviceName)}</strong>
          <span class="muted mono"> (${escapeHtml(s.remoteIp)})</span>
          ${s.streaming ? `<span class="chip chip-ok" style="margin-left:6px">Viewing</span>` : ""}
        </div>
        <div class="mini-actions">
          <button class="btn btn-secondary btn-sm btn-connect-back">View Back</button>
          <button class="btn btn-danger-ghost btn-sm btn-kick">Kick</button>
        </div>
      `;
      row.querySelector(".btn-connect-back").onclick = () => {
        openConnectModal({
          deviceId: s.deviceId, deviceName: s.deviceName, ip: s.remoteIp,
          port: state.self.servicePort || 47891, fingerprint: s.fingerprint || "",
          shortFingerprint: (s.fingerprint || "").slice(0, 16),
          trusted: (state.trustedDevices || []).some((td) => td.deviceId === s.deviceId),
        });
      };
      row.querySelector(".btn-kick").onclick = async () => {
        await api("/api/sessions/disconnect", { method: "POST", json: { sessionId: s.sessionId } });
        refreshState();
      };
      el.appendChild(row);
    });
  }

  function renderSharedFolders() {
    const el = $("sharedFoldersList");
    if (!el || !state) return;
    const list = state.settings.sharedFolders || [];
    const sig = JSON.stringify(list);
    if (sig === lastSharedFoldersSig) return;
    lastSharedFoldersSig = sig;
    if (!list.length) {
      el.innerHTML = `<div class="empty-mini">No folders shared yet. Click <strong>+ Add Folder…</strong> to expose a folder.</div>`;
      return;
    }
    el.innerHTML = "";
    list.forEach((folder) => {
      const row = document.createElement("div");
      row.className = "mini-item";
      row.innerHTML = `<span class="mono" style="font-size:11.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${escapeHtml(folder)}">${escapeHtml(folder)}</span><button class="btn btn-danger-ghost btn-xs">Remove</button>`;
      row.querySelector("button").onclick = async () => {
        await api("/api/shared-folders/remove", { method: "POST", json: { path: folder } });
        toast("Removed shared folder");
        refreshState();
      };
      el.appendChild(row);
    });
  }

  function renderTrustedDevices() {
    const list = state.trustedDevices || [];
    const sig = JSON.stringify(list.map((d) => [d.deviceId, d.name, d.fingerprint]));
    if (sig === lastTrustedSig) return;
    lastTrustedSig = sig;

    const el = $("trustedList");
    if (!list.length) { el.innerHTML = `<div class="empty-mini">No trusted devices yet.</div>`; return; }
    el.innerHTML = "";
    list.forEach((d) => {
      const row = document.createElement("div");
      row.className = "mini-item";
      row.innerHTML = `
        <div><strong>${escapeHtml(d.name)}</strong><div class="muted mono" style="font-size:11px">${escapeHtml(d.fingerprint.slice(0, 16))}…</div></div>
        <button class="btn btn-danger-ghost btn-sm">Revoke</button>
      `;
      row.querySelector("button").onclick = async () => {
        await api("/api/trusted/remove", { method: "POST", json: { deviceId: d.deviceId } });
        toast("Revoked trusted device");
        refreshState();
      };
      el.appendChild(row);
    });
  }

  function renderClipboardHistory() {
    const list = state.clipboardHistory || [];
    const sig = list.map((i) => i.id).join(",");
    if (sig === lastClipSig) return;
    lastClipSig = sig;

    const el = $("clipHistoryList");
    if (!list.length) { el.innerHTML = `<div class="empty-mini">Copy text or an image on either PC to see it here.</div>`; return; }
    el.innerHTML = "";
    list.forEach((item) => {
      const card = document.createElement("div");
      card.className = "clip-card";
      card.innerHTML = `<div class="clip-head"><span>${escapeHtml(item.fromDevice || "Local")} • ${new Date(item.timestamp).toLocaleTimeString()}</span><button class="btn btn-ghost btn-sm" style="padding:2px 9px">Copy</button></div>`;
      if (item.kind === "image" && item.pngBase64) {
        const img = document.createElement("img");
        img.className = "clip-img"; img.src = "data:image/png;base64," + item.pngBase64;
        card.appendChild(img);
      } else {
        const body = document.createElement("div");
        body.className = "clip-body"; body.textContent = item.text || "";
        card.appendChild(body);
      }
      card.querySelector("button").onclick = async () => {
        await api("/api/clipboard/apply", { method: "POST", json: item });
        toast("Copied to local clipboard");
      };
      el.appendChild(card);
    });
  }

  // --- Connect & Approval Modals ---
  function openConnectModal(peer, mode = "desktop") {
    pendingConnectTarget = peer;
    connectMode = mode || "desktop";
    $("modalPeerTitle").textContent = connectMode === "files" ? `File Transfer — ${peer.deviceName}` : `Connect to ${peer.deviceName}`;
    $("modalPeerMeta").textContent = `${peer.ip}:${peer.port}${peer.shortFingerprint ? " • TLS " + peer.shortFingerprint : ""}${connectMode === "files" ? " • Files Only" : ""}`;
    $("modalPinInput").value = "";
    $("modalStatus").classList.add("hidden");
    $("modalPinGroup").classList.toggle("hidden", !!peer.trusted);
    $("connectModal").classList.remove("hidden");
    if (peer.trusted) performConnect();
    else $("modalPinInput").focus();
  }

  function cancelConnectModal() {
    if (connectAbortCtrl) { connectAbortCtrl.abort(); connectAbortCtrl = null; }
    $("connectModal").classList.add("hidden");
    $("btnModalConfirm").disabled = false;
  }

  async function performConnect() {
    if (!pendingConnectTarget) return;
    const pin = $("modalPinInput").value.trim();
    if (!pendingConnectTarget.trusted && pin.length !== 6) {
      $("modalStatus").textContent = "Please enter the 6-digit PIN shown on the target PC.";
      $("modalStatus").classList.remove("hidden");
      return;
    }
    $("modalStatus").textContent = "Establishing encrypted TLS 1.3 tunnel…";
    $("modalStatus").classList.remove("hidden");
    $("btnModalConfirm").disabled = true;

    connectAbortCtrl = new AbortController();
    try {
      const res = await api("/api/connect", {
        method: "POST",
        signal: connectAbortCtrl.signal,
        json: { host: pendingConnectTarget.ip, port: pendingConnectTarget.port, pin, fingerprint: pendingConnectTarget.fingerprint || "" },
      });
      if (!res.ok) { $("modalStatus").textContent = res.error || "Connection failed"; return; }
      $("connectModal").classList.add("hidden");
      stopAutoReconnect();
      lastPeerActivity = performance.now();
      lastConnectParams = {
        deviceId: res.peer.deviceId,
        host: res.peer.host,
        port: res.peer.port,
        pin: pin,
        fingerprint: res.peer.fingerprint || "",
        deviceName: res.peer.deviceName,
      };
      setActivePeer(res.peer);
      if (connectMode === "files") {
        toast(`Connected to ${res.peer.deviceName} (Files Only — screen stream off)`);
        switchTab("files");
        loadRemoteDir("");
      } else {
        toast(`Connected to ${res.peer.deviceName}`);
        switchTab("screen");
      }
    } catch (e) {
      if (e.name !== "AbortError") $("modalStatus").textContent = e.message;
    } finally {
      connectAbortCtrl = null;
      $("btnModalConfirm").disabled = false;
    }
  }

  $("btnModalCancel").onclick = cancelConnectModal;
  $("btnModalConfirm").onclick = performConnect;
  $("modalPinInput").addEventListener("keydown", (e) => { if (e.key === "Enter") performConnect(); });

  function triggerManualConnect(mode = "desktop") {
    const host = $("manualHost").value.trim();
    const pin = $("manualPin").value.trim();
    if (!host) return toast("Enter an IP address first", "err");
    pendingConnectTarget = { ip: host, port: 47891, deviceName: host, fingerprint: "", trusted: false };
    $("modalPinInput").value = pin;
    openConnectModal(pendingConnectTarget, mode);
    if (pin.length === 6) performConnect();
  }
  $("btnManualConnect").onclick = () => triggerManualConnect("desktop");
  $("btnManualFiles").onclick = () => triggerManualConnect("files");
  $("manualHost").addEventListener("keydown", (e) => { if (e.key === "Enter") triggerManualConnect("desktop"); });
  $("manualPin").addEventListener("keydown", (e) => { if (e.key === "Enter") triggerManualConnect("desktop"); });

  function showApprovalModal(req) {
    pendingApprovalId = req.id;
    $("approvalTitle").textContent = `${req.deviceName} wants to connect`;
    $("approvalMeta").textContent = `IP ${req.remoteIp} • TLS ${req.shortFingerprint}`;
    $("approvalModal").classList.remove("hidden");
  }
  async function resolveApproval(allow, trust) {
    if (!pendingApprovalId) return;
    const id = pendingApprovalId; pendingApprovalId = null;
    $("approvalModal").classList.add("hidden");
    await api("/api/approval", { method: "POST", json: { id, allow, trust } });
    refreshState();
  }
  $("btnApproveDeny").onclick = () => resolveApproval(false, false);
  $("btnApproveOnce").onclick = () => resolveApproval(true, false);
  $("btnApproveTrust").onclick = () => resolveApproval(true, true);

  function showTransferOfferModal(req) {
    pendingOfferId = req.id;
    $("offerTitle").textContent = `${req.fromDevice} wants to send a file`;
    $("offerMeta").textContent = `${req.fileName} (${formatBytes(req.totalSize)}) • Saves to your Receive Folder`;
    $("transferOfferModal").classList.remove("hidden");
  }
  async function resolveTransferOffer(allow) {
    if (!pendingOfferId) return;
    const id = pendingOfferId;
    pendingOfferId = null;
    $("transferOfferModal").classList.add("hidden");
    await api("/api/transfer/decision", { method: "POST", json: { id, allow } }).catch(() => {});
    toast(allow ? "Accepted incoming file transfer" : "Declined incoming file transfer", allow ? "ok" : "err");
  }
  $("btnOfferDecline").onclick = () => resolveTransferOffer(false);
  $("btnOfferAccept").onclick = () => resolveTransferOffer(true);

  // --- Remote Desktop Input (Absolute + 120Hz Gaming Relative Pointer Lock!) ---
  function normalizedCoords(e) {
    const rect = canvas.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return null;
    return {
      nx: Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width)),
      ny: Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height)),
    };
  }

  function showFpsHud(html, durationMs = 4500) {
    $("fpsHudText").innerHTML = html;
    $("fpsHudPill").classList.remove("hidden");
    clearTimeout(fpsHudTimer);
    if (durationMs > 0) {
      fpsHudTimer = setTimeout(() => $("fpsHudPill").classList.add("hidden"), durationMs);
    }
  }

  async function lockSystemKeys() {
    if (navigator.keyboard && navigator.keyboard.lock) {
      try {
        await navigator.keyboard.lock(); // Captures Win, Alt+Tab, Escape, Ctrl+W, etc.
        keysLocked = true;
        $("btnKeyLock").classList.add("active-toggle");
        $("btnKeyLock").textContent = "Keys: LOCKED";
        return true;
      } catch (_) {}
    }
    return false;
  }

  function unlockSystemKeys() {
    if (navigator.keyboard && navigator.keyboard.unlock) {
      try { navigator.keyboard.unlock(); } catch (_) {}
    }
    keysLocked = false;
    $("btnKeyLock").classList.remove("active-toggle");
    $("btnKeyLock").textContent = "Keys Lock";
  }

  async function toggleKeyLock() {
    if (!activePeer || !controlEnabled) return toast("Connect with Remote Control enabled first", "err");
    if (keysLocked) {
      unlockSystemKeys();
      toast("System shortcuts restored to local PC");
      $("screenStage").focus();
      return;
    }
    const el = $("view-screen");
    if (!document.fullscreenElement) {
      try { await el.requestFullscreen(); } catch (_) {}
    }
    const ok = await lockSystemKeys();
    $("screenStage").focus();
    if (ok) {
      showFpsHud("System Keys Captured (Win, Alt+Tab, Esc → Remote PC) • Hold <strong>Esc</strong> to exit fullscreen", 4200);
    } else {
      toast("Fullscreen entered (Keyboard Lock requires Chromium/Edge fullscreen)", "err");
    }
  }
  $("btnKeyLock").onclick = () => { $("btnKeyLock").blur(); toggleKeyLock(); };

  async function enterFPSMode() {
    if (!activePeer || !controlEnabled) return toast("Connect with Remote Control enabled first", "err");
    const el = $("view-screen");
    if (!el.classList.contains("active")) switchTab("screen");
    if (!document.fullscreenElement) {
      try { await el.requestFullscreen(); } catch (_) {}
    }
    await lockSystemKeys();
    try {
      const p = canvas.requestPointerLock({ unadjustedMovement: true });
      if (p && p.catch) await p.catch(() => canvas.requestPointerLock());
    } catch (_) {
      try { canvas.requestPointerLock(); } catch (_) {}
    }
    fpsModeActive = true;
    $("btnFpsMouse").classList.add("active-toggle");
    $("btnFpsMouse").textContent = "FPS Mode: ON";
    $("screenStage").focus();
    showFpsHud("FPS Mode Active — Full Mouse &amp; Keyboard Synced • Press <strong>Esc + ~</strong> to Exit", 5000);
  }

  function exitFPSMode(silent = false) {
    fpsModeActive = false;
    heldKeysLocal.clear();
    releaseAllRemoteInputs();
    unlockSystemKeys();
    if (document.pointerLockElement === canvas) {
      try { document.exitPointerLock(); } catch (_) {}
    }
    $("btnFpsMouse").classList.remove("active-toggle");
    $("btnFpsMouse").textContent = "FPS Mode";
    $("fpsHudPill").classList.add("hidden");
    if (!silent) toast("Exited FPS Mode");
  }

  function toggleFPSMode() {
    if (fpsModeActive) exitFPSMode(false);
    else enterFPSMode();
  }
  $("btnFpsMouse").onclick = () => { $("btnFpsMouse").blur(); toggleFPSMode(); };

  document.addEventListener("pointerlockchange", () => {
    const locked = document.pointerLockElement === canvas;
    if (!locked && fpsModeActive) {
      exitFPSMode(true);
    } else if (locked && !fpsModeActive) {
      $("btnFpsMouse").classList.add("active-toggle");
      $("btnFpsMouse").textContent = "FPS Mode: ON";
    }
  });

  document.addEventListener("fullscreenchange", () => {
    if (document.fullscreenElement === $("view-screen")) {
      $("screenStage").focus();
    } else {
      if (fpsModeActive) exitFPSMode(true);
      else if (keysLocked) unlockSystemKeys();
    }
  });

  canvas.addEventListener("mousemove", (e) => {
    if (!activePeer || !controlEnabled) return;
    if (document.pointerLockElement === canvas) {
      if (e.movementX !== 0 || e.movementY !== 0) {
        sendWS("input_mouse_rel", { dx: e.movementX, dy: e.movementY });
      }
      return;
    }
    const now = performance.now();
    if (now - lastMouseMoveSent < 8) return; // 125Hz responsive polling
    lastMouseMoveSent = now;
    const c = normalizedCoords(e);
    if (c) sendWS("input_mouse_move", c);
  });

  canvas.addEventListener("mousedown", (e) => {
    if (!activePeer || !controlEnabled) return;
    e.preventDefault();
    $("screenStage").focus();
    mouseButtonsHeld.add(e.button);
    if (document.pointerLockElement === canvas) {
      sendWS("input_mouse_btn", { nx: -1, ny: -1, button: e.button, down: true });
    } else {
      const c = normalizedCoords(e);
      if (c) sendWS("input_mouse_btn", { ...c, button: e.button, down: true });
    }
  });

  window.addEventListener("mouseup", (e) => {
    if (!activePeer || !controlEnabled || !mouseButtonsHeld.has(e.button)) return;
    mouseButtonsHeld.delete(e.button);
    const c = document.pointerLockElement === canvas ? { nx: -1, ny: -1 } : (normalizedCoords(e) || { nx: -1, ny: -1 });
    sendWS("input_mouse_btn", { ...c, button: e.button, down: false });
  });

  canvas.addEventListener("contextmenu", (e) => e.preventDefault());
  canvas.addEventListener("wheel", (e) => {
    if (!activePeer || !controlEnabled) return;
    e.preventDefault();
    const mult = e.deltaMode === 1 ? 40 : 1.15;
    const clamp = (v) => Math.max(-360, Math.min(360, Math.round(v)));
    const dy = clamp(-e.deltaY * mult);
    const dx = clamp(e.deltaX * mult);
    if (dx !== 0 || dy !== 0) sendWS("input_mouse_wheel", { dx, dy });
  }, { passive: false });

  const forwardKey = (down) => (e) => {
    if (!down) heldKeysLocal.delete(e.code);
    if (fpsModeActive && down) return; // Already handled in top-level keydown (incl. Esc+~ exit!)
    if (!isRemoteKeyboardTarget()) return;
    e.preventDefault();
    sendWS("input_key", { code: e.code, down });
  };
  window.addEventListener("keydown", forwardKey(true));
  window.addEventListener("keyup", forwardKey(false));
  window.addEventListener("blur", () => {
    heldKeysLocal.clear();
    releaseAllRemoteInputs();
  });

  $("btnToggleStream").onclick = () => {
    $("btnToggleStream").blur();
    if (!activePeer) return;
    if (streamActive) stopStream();
    else startStream(true);
  };
  $("selMonitor").onchange = () => { $("selMonitor").blur(); if (streamActive) startStream(true); $("screenStage").focus(); };
  $("selQuality").onchange = () => { $("selQuality").blur(); if (streamActive) startStream(true); $("screenStage").focus(); };
  $("btnControlMode").onclick = () => {
    controlEnabled = !controlEnabled;
    if (!controlEnabled) releaseAllRemoteInputs();
    updateControlButton();
  };
  $("btnRemoteAudio").onclick = async () => {
    if (!activePeer) return;
    remoteAudioEnabled = !remoteAudioEnabled;
    updateRemoteAudioButton();
    if (remoteAudioEnabled) {
      // Unlock Web Audio inside user gesture so browser autoplay policy never blocks sound
      try {
        if (!sysAudioCtx) {
          sysAudioCtx = new (window.AudioContext || window.webkitAudioContext)({ sampleRate: 48000 });
          sysNextPlayTime = sysAudioCtx.currentTime;
        }
        if (sysAudioCtx.state === "suspended") await sysAudioCtx.resume();
      } catch (_) {}
      sendWS("audio_config", { enabled: true });
      toast(`Streaming remote system audio from ${activePeer.deviceName}`);
    } else {
      sendWS("audio_config", { enabled: false });
      if (sysAudioCtx) { sysAudioCtx.close().catch(() => {}); sysAudioCtx = null; sysNextPlayTime = 0; }
      toast("Remote system audio muted");
    }
  };
  $("btnHostToggleControl").onclick = toggleHostControl;
  $("btnFitMode").onclick = () => {
    fitMode = !fitMode;
    canvas.classList.toggle("fit", fitMode);
    $("btnFitMode").textContent = fitMode ? "Fit" : "1:1";
  };
  canvas.classList.add("fit");

  function toggleFullscreen() {
    const el = $("view-screen");
    if (!document.fullscreenElement) {
      if (!el.classList.contains("active")) switchTab("screen");
      el.requestFullscreen().then(() => $("screenStage").focus()).catch(() => {});
    } else document.exitFullscreen().catch(() => {});
  }
  $("btnFullscreen").onclick = () => { $("btnFullscreen").blur(); toggleFullscreen(); };

  function saveRemoteScreenshot() {
    if (!activePeer || canvas.classList.contains("hidden")) return toast("Connect to a remote screen first", "err");
    canvas.toBlob((blob) => {
      if (!blob) return;
      const a = document.createElement("a");
      a.href = URL.createObjectURL(blob);
      a.download = `AetherDesk-${activePeer.deviceName}-${new Date().toISOString().replace(/[:.]/g, "-").slice(0, 19)}.png`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 5000);
      toast("Saved remote screenshot");
    }, "image/png");
  }
  $("btnScreenshot").onclick = saveRemoteScreenshot;

  function sendRemoteCombo(codes) {
    if (!activePeer || !controlEnabled) return toast("Remote control not active", "err");
    sendWS("input_combo", { codes });
  }
  $("btnSpecialKeys").onclick = (e) => { e.stopPropagation(); $("specialKeysMenu").classList.toggle("hidden"); };
  $("specialKeysMenu").querySelectorAll("button").forEach((btn) => { btn.onclick = () => sendRemoteCombo(btn.dataset.combo.split(",")); });

  async function disconnectActivePeer() {
    lastConnectParams = null;
    stopAutoReconnect();
    if (!activePeer) return;
    releaseAllRemoteInputs();
    await api("/api/disconnect", { method: "POST" });
    setActivePeer(null);
    toast("Disconnected remote screen");
  }
  $("btnDisconnectPeer").onclick = disconnectActivePeer;

  $("btnScanLan").onclick = async () => {
    const btn = $("btnScanLan");
    btn.disabled = true;
    btn.textContent = "Scanning…";
    try {
      const res = await api("/api/scan", { method: "POST" });
      if (state && res.discoveredPeers) {
        state.discoveredPeers = res.discoveredPeers;
        renderPeers();
      }
      const n = (res.discoveredPeers || []).length;
      toast(n ? `Found ${n} device${n > 1 ? "s" : ""} on local Wi-Fi` : "Scan complete — no other AetherDesk devices found yet");
    } catch (e) {
      toast("Scan failed: " + e.message, "err");
    } finally {
      btn.disabled = false;
      btn.textContent = "Scan LAN";
    }
  };

  // --- Recursive File & Folder Drag-and-Drop ---
  async function extractDroppedItems(dataTransfer) {
    const results = [];
    const items = dataTransfer.items;
    if (items && items.length && items[0].webkitGetAsEntry) {
      const walk = async (entry, relDir) => {
        if (entry.isFile) {
          const file = await new Promise((res, rej) => entry.file(res, rej));
          results.push({ file, relDir });
        } else if (entry.isDirectory) {
          const reader = entry.createReader();
          const nextDir = relDir ? `${relDir}/${entry.name}` : entry.name;
          let batch;
          do {
            batch = await new Promise((res, rej) => reader.readEntries(res, rej));
            for (const child of batch) await walk(child, nextDir);
          } while (batch.length > 0);
        }
      };
      const entries = [];
      for (let i = 0; i < items.length; i++) {
        const entry = items[i].webkitGetAsEntry();
        if (entry) entries.push(entry);
      }
      for (const e of entries) await walk(e, "");
      if (results.length) return results;
    }
    Array.from(dataTransfer.files || []).forEach((file) => results.push({ file, relDir: "" }));
    return results;
  }

  let dragDepth = 0;
  $("screenStage").addEventListener("dragenter", (e) => { if (!activePeer) return; e.preventDefault(); dragDepth++; $("screenDropOverlay").classList.remove("hidden"); });
  $("screenStage").addEventListener("dragover", (e) => { if (activePeer) e.preventDefault(); });
  $("screenStage").addEventListener("dragleave", () => { dragDepth = Math.max(0, dragDepth - 1); if (dragDepth === 0) $("screenDropOverlay").classList.add("hidden"); });
  $("screenStage").addEventListener("drop", async (e) => {
    e.preventDefault(); dragDepth = 0; $("screenDropOverlay").classList.add("hidden");
    if (!activePeer) return;
    (await extractDroppedItems(e.dataTransfer)).forEach(({ file, relDir }) => uploadSingleFile(file, "", relDir));
  });

  const dz = $("fileDropZone");
  dz.onclick = () => $("filePicker").click();
  $("filePicker").onchange = (e) => { Array.from(e.target.files).forEach((file) => uploadSingleFile(file, currentRemotePath, "")); e.target.value = ""; };
  dz.addEventListener("dragover", (e) => { e.preventDefault(); dz.classList.add("dragover"); });
  dz.addEventListener("dragleave", () => dz.classList.remove("dragover"));
  dz.addEventListener("drop", async (e) => {
    e.preventDefault(); dz.classList.remove("dragover");
    (await extractDroppedItems(e.dataTransfer)).forEach(({ file, relDir }) => uploadSingleFile(file, currentRemotePath, relDir));
  });

  function updateTransferBadge() {
    const b = $("navTransferCount"); b.textContent = activeTransfers; b.classList.toggle("hidden", activeTransfers <= 0);
  }

  // --- BitTorrent / qBittorrent-Style Parallel Chunked File Transfer Engine ---
  const PIECE_SIZE = 4 * 1024 * 1024; // 4 MiB pieces
  const PIECE_CONCURRENCY = 4;        // 4 parallel TLS 1.3 streams
  const receiveCards = new Map();

  async function sha256Hex(arrayBuffer) {
    const digest = await crypto.subtle.digest("SHA-256", arrayBuffer);
    return Array.from(new Uint8Array(digest)).map((b) => b.toString(16).padStart(2, "0")).join("");
  }

  function formatETA(sec) {
    if (!isFinite(sec) || sec <= 0) return "--:--";
    const s = Math.round(sec);
    const m = Math.floor(s / 60);
    const h = Math.floor(m / 60);
    if (h > 0) return `${h}h ${String(m % 60).padStart(2, "0")}m`;
    return `${String(m).padStart(2, "0")}:${String(s % 60).padStart(2, "0")}`;
  }

  // Renders qBittorrent-style piece availability bar (0=pending, 1=active, 2=verified, 3=retry)
  function drawPieceMap(cvs, states) {
    const w = cvs.width || 300;
    const h = cvs.height || 10;
    const c = cvs.getContext("2d");
    c.clearRect(0, 0, w, h);
    const n = states.length;
    if (!n) return;
    const colors = ["rgba(148,163,184,0.16)", "#38bdf8", "#34d399", "#fbbf24"];
    if (n <= w) {
      const pw = w / n;
      for (let i = 0; i < n; i++) {
        c.fillStyle = colors[states[i]] || colors[0];
        c.fillRect(Math.floor(i * pw), 0, Math.max(1, Math.ceil(pw) - (n <= 80 ? 1 : 0)), h);
      }
    } else {
      for (let x = 0; x < w; x++) {
        const idx = Math.floor((x / w) * n);
        c.fillStyle = colors[states[idx]] || colors[0];
        c.fillRect(x, 0, 1, h);
      }
    }
  }

  function handleRemoteReceiveProgress(ev) {
    if (!ev || !ev.transferId) return;
    const list = $("transferList");
    if (list.querySelector(".empty-mini")) list.innerHTML = "";

    let card = receiveCards.get(ev.transferId);
    if (!card) {
      const row = document.createElement("div");
      row.className = "transfer-item";
      row.innerHTML = `
        <div class="transfer-top">
          <span class="transfer-name" title="${escapeHtml(ev.fileName)}">⬇ ${escapeHtml(ev.fileName)}</span>
          <span class="mono muted pct">0%</span>
        </div>
        <canvas class="piece-map" width="300" height="10"></canvas>
        <div class="transfer-meta mono">
          <span class="sub">From ${escapeHtml(ev.fromDevice || "Peer")} • ${formatBytes(ev.totalSize)}</span>
          <span class="pieces">0/${ev.totalPieces} pcs</span>
        </div>
      `;
      list.prepend(row);
      card = {
        row,
        cvs: row.querySelector("canvas"),
        states: new Uint8Array(Math.max(1, ev.totalPieces)),
        startTime: performance.now(),
      };
      receiveCards.set(ev.transferId, card);
    }

    if (ev.pieceIndex >= 0 && ev.pieceIndex < card.states.length) {
      card.states[ev.pieceIndex] = 2;
    }
    if (ev.state === "done") {
      card.states.fill(2);
      card.row.querySelector(".pct").textContent = "Verified ✓";
      card.row.querySelector(".pieces").textContent = `${ev.totalPieces}/${ev.totalPieces} pcs`;
      drawPieceMap(card.cvs, card.states);
      receiveCards.delete(ev.transferId);
      return;
    }
    if (ev.state === "cancelled") {
      card.row.querySelector(".pct").textContent = "Cancelled";
      receiveCards.delete(ev.transferId);
      return;
    }
    const pct = ev.totalPieces > 0 ? Math.round((ev.receivedCount / ev.totalPieces) * 100) : 0;
    const elapsed = Math.max(0.2, (performance.now() - card.startTime) / 1000);
    const mbps = (ev.receivedBytes / (1024 * 1024) / elapsed).toFixed(1);
    card.row.querySelector(".pct").textContent = `${pct}% • ${mbps} MB/s`;
    card.row.querySelector(".pieces").textContent = `${ev.receivedCount}/${ev.totalPieces} pcs`;
    drawPieceMap(card.cvs, card.states);
  }

  async function uploadSingleFile(file, destDir, relDir) {
    if (!activePeer) return toast("Connect to a device first to send files", "err");
    activeTransfers++; updateTransferBadge();

    const list = $("transferList");
    if (list.querySelector(".empty-mini")) list.innerHTML = "";

    const totalSize = file.size;
    const pieceSize = totalSize > 0 && totalSize < PIECE_SIZE ? totalSize : PIECE_SIZE;
    const totalPieces = totalSize === 0 ? 1 : Math.ceil(totalSize / pieceSize);

    // Deterministic ID enables instant resume if the same multi-GB file is re-dropped after a disconnect!
    const idSeed = new TextEncoder().encode(`${file.name}|${totalSize}|${file.lastModified}|${relDir || ""}`);
    const transferId = (await sha256Hex(idSeed)).slice(0, 24);

    const displayName = relDir ? `${relDir}/${file.name}` : file.name;
    const row = document.createElement("div");
    row.className = "transfer-item";
    row.innerHTML = `
      <div class="transfer-top">
        <span class="transfer-name" title="${escapeHtml(displayName)}">⬆ ${escapeHtml(displayName)}</span>
        <div class="transfer-controls">
          <button class="btn btn-secondary btn-xs btn-pause">Pause</button>
          <button class="btn btn-danger-ghost btn-xs btn-cancel">✕</button>
        </div>
      </div>
      <canvas class="piece-map" width="300" height="10"></canvas>
      <div class="transfer-meta mono">
        <span class="status">Initializing…</span>
        <span class="pieces">0/${totalPieces} pcs</span>
      </div>
    `;
    list.prepend(row);

    const cvs = row.querySelector("canvas");
    const statusEl = row.querySelector(".status");
    const piecesEl = row.querySelector(".pieces");
    const btnPause = row.querySelector(".btn-pause");
    const btnCancel = row.querySelector(".btn-cancel");

    const pieceStates = new Uint8Array(totalPieces); // 0=pending, 1=sending, 2=done, 3=retry
    drawPieceMap(cvs, pieceStates);

    let paused = false;
    let cancelled = false;
    let resumeResolvers = [];

    const waitIfPaused = () => {
      if (!paused) return Promise.resolve();
      return new Promise((res) => resumeResolvers.push(res));
    };

    btnPause.onclick = () => {
      paused = !paused;
      btnPause.textContent = paused ? "Resume" : "Pause";
      if (!paused) {
        resumeResolvers.forEach((r) => r());
        resumeResolvers = [];
      } else {
        statusEl.textContent = `Paused • ${verifiedCount}/${totalPieces} pcs`;
      }
    };

    btnCancel.onclick = async () => {
      cancelled = true;
      paused = false;
      resumeResolvers.forEach((r) => r());
      resumeResolvers = [];
      statusEl.textContent = "Cancelled";
      btnPause.disabled = true;
      btnCancel.disabled = true;
      await api(`/api/remote/transfer/cancel?id=${encodeURIComponent(transferId)}`, { method: "POST" }).catch(() => {});
    };

    let verifiedCount = 0;
    let bytesTransferredThisRun = 0;
    const runStart = performance.now();

    const updateUI = () => {
      drawPieceMap(cvs, pieceStates);
      const pct = Math.round((verifiedCount / totalPieces) * 100);
      const elapsed = Math.max(0.2, (performance.now() - runStart) / 1000);
      const bps = bytesTransferredThisRun / elapsed;
      const mbps = (bps / (1024 * 1024)).toFixed(1);
      const remBytes = Math.max(0, (totalPieces - verifiedCount) * pieceSize);
      const eta = bps > 0 ? formatETA(remBytes / bps) : "--:--";
      if (!paused && !cancelled) {
        statusEl.textContent = `${pct}% • ${mbps} MB/s • ETA ${eta}`;
      }
      piecesEl.textContent = `${verifiedCount}/${totalPieces} pcs`;
    };

    try {
      const initResp = await api("/api/remote/transfer/init", {
        method: "POST",
        json: {
          transferId,
          fileName: file.name,
          relPath: relDir || "",
          destDir: destDir || "",
          totalSize,
          pieceSize,
          totalPieces,
        },
      });

      const missingSet = new Set(initResp.missingPieces || []);
      for (let i = 0; i < totalPieces; i++) {
        if (!missingSet.has(i)) {
          pieceStates[i] = 2;
          verifiedCount++;
        }
      }
      if (initResp.resumed) {
        toast(`Resuming "${file.name}" from ${verifiedCount}/${totalPieces} verified pieces!`);
      }
      updateUI();

      const queue = (initResp.missingPieces || []).slice();
      let fatalErr = null;

      const sendPiece = async (idx) => {
        const start = idx * pieceSize;
        const end = Math.min(totalSize, start + pieceSize);
        const blob = file.slice(start, end);
        const buf = await blob.arrayBuffer();
        const hash = await sha256Hex(buf);

        for (let attempt = 1; attempt <= 5; attempt++) {
          if (cancelled) return;
          await waitIfPaused();
          if (cancelled) return;

          pieceStates[idx] = attempt === 1 ? 1 : 3;
          drawPieceMap(cvs, pieceStates);

          try {
            const res = await fetch(
              `/api/remote/transfer/piece?id=${encodeURIComponent(transferId)}&index=${idx}&sha256=${hash}&token=${encodeURIComponent(TOKEN)}`,
              {
                method: "POST",
                headers: { "X-Local-Token": TOKEN, "X-Piece-SHA256": hash },
                body: buf,
              }
            );
            if (!res.ok) throw new Error(await res.text());
            pieceStates[idx] = 2;
            verifiedCount++;
            bytesTransferredThisRun += buf.byteLength;
            updateUI();
            return;
          } catch (err) {
            if (attempt === 5) throw err;
            pieceStates[idx] = 3;
            drawPieceMap(cvs, pieceStates);
            await new Promise((r) => setTimeout(r, attempt * 1000));
          }
        }
      };

      const worker = async () => {
        while (!cancelled && !fatalErr && queue.length > 0) {
          await waitIfPaused();
          if (cancelled || fatalErr) return;
          const idx = queue.shift();
          if (idx === undefined) return;
          try {
            await sendPiece(idx);
          } catch (err) {
            fatalErr = err;
            return;
          }
        }
      };

      const workers = Array.from({ length: Math.min(PIECE_CONCURRENCY, Math.max(1, queue.length)) }, () => worker());
      await Promise.all(workers);

      if (cancelled) return;
      if (fatalErr) throw fatalErr;

      await api(`/api/remote/transfer/complete?id=${encodeURIComponent(transferId)}`, { method: "POST" });
      pieceStates.fill(2);
      drawPieceMap(cvs, pieceStates);
      const totalSec = Math.max(0.1, (performance.now() - runStart) / 1000);
      const avgMbps = (totalSize / (1024 * 1024) / totalSec).toFixed(1);
      statusEl.textContent = `Done ✓ (${formatBytes(totalSize)} • ${avgMbps} MB/s)`;
      piecesEl.textContent = `${totalPieces}/${totalPieces} pcs`;
      btnPause.classList.add("hidden");
      btnCancel.classList.add("hidden");
      toast(`Sent "${file.name}" (${totalPieces} verified chunks) to ${activePeer.deviceName}`);
      if (document.querySelector("#view-files.active")) loadRemoteDir(currentRemotePath);
    } catch (e) {
      if (!cancelled) {
        statusEl.textContent = `Error (re-drop to resume): ${e.message}`;
        toast(`Transfer paused/failed for "${file.name}" — re-drop to resume`, "err");
      }
    } finally {
      activeTransfers = Math.max(0, activeTransfers - 1);
      updateTransferBadge();
    }
  }

  // --- Remote File Explorer ---
  async function loadRemoteDir(path) {
    if (!activePeer) return;
    try {
      const resp = await api(`/api/remote/fs/list?path=${encodeURIComponent(path || "")}`);
      if (resp.error) {
        $("fsPathBar").textContent = "Restricted by Remote PC";
        $("fsShortcuts").innerHTML = "";
        $("fsList").innerHTML = `<div class="empty-mini" style="padding:14px;line-height:1.5">${escapeHtml(resp.error)}</div>`;
        return;
      }
      currentRemotePath = resp.path || "";
      currentParentPath = resp.parent || "";
      $("fsPathBar").textContent = currentRemotePath || "This PC (Logical Drives)";

      if (resp.shortcuts && resp.shortcuts.length) {
        const bar = $("fsShortcuts"); bar.innerHTML = "";
        const drivesBtn = document.createElement("button");
        drivesBtn.className = "shortcut-btn"; drivesBtn.textContent = "Drives"; drivesBtn.onclick = () => loadRemoteDir("");
        bar.appendChild(drivesBtn);
        resp.shortcuts.forEach((sc) => {
          const b = document.createElement("button");
          b.className = "shortcut-btn"; b.textContent = sc.name; b.onclick = () => loadRemoteDir(sc.path);
          bar.appendChild(b);
        });
      }

      const list = $("fsList"); list.innerHTML = "";
      if (!resp.entries || !resp.entries.length) { list.innerHTML = `<div class="empty-mini">Folder is empty.</div>`; return; }
      resp.entries.forEach((e) => {
        const row = document.createElement("div"); row.className = "fs-row";
        row.innerHTML = `<div class="fs-left">${e.isDir ? SVG.folder : SVG.file}<span class="fs-name">${escapeHtml(e.name)}</span></div><div class="fs-meta"><span class="mono">${e.isDir ? "" : formatBytes(e.size)}</span>${e.isDir ? "" : `<button class="btn btn-secondary btn-sm">Download</button>`}</div>`;
        if (e.isDir) row.onclick = () => loadRemoteDir(e.path);
        else row.querySelector("button").onclick = (ev) => { ev.stopPropagation(); window.open(`/api/remote/download?path=${encodeURIComponent(e.path)}&token=${encodeURIComponent(TOKEN)}`, "_blank"); };
        list.appendChild(row);
      });
    } catch (e) { toast(e.message, "err"); }
  }

  $("btnFsUp").onclick = () => { if (activePeer) loadRemoteDir(currentParentPath); };
  $("btnFsRefresh").onclick = () => { if (activePeer) loadRemoteDir(currentRemotePath); };
  $("btnFsNewFolder").onclick = () => {
    if (!activePeer || !currentRemotePath) return toast("Open a remote folder first", "err");
    openPromptModal("REMOTE FILE EXPLORER", "Create New Folder", `Create inside ${currentRemotePath}`, "Folder name", async (name) => {
      const sep = currentRemotePath.endsWith("\\") ? "" : "\\";
      const res = await api("/api/remote/fs/mkdir", { method: "POST", json: { path: currentRemotePath + sep + name } });
      if (!res.ok) return toast(res.error || "Could not create folder", "err");
      toast(`Created "${name}"`);
      loadRemoteDir(currentRemotePath);
    });
  };

  // --- Modals & Command Palette ---
  let promptHandler = null;
  function openPromptModal(eyebrow, title, desc, placeholder, onConfirm) {
    promptHandler = onConfirm;
    $("promptEyebrow").textContent = eyebrow; $("promptTitle").textContent = title;
    $("promptDesc").textContent = desc; $("promptInput").value = ""; $("promptInput").placeholder = placeholder;
    $("promptModal").classList.remove("hidden"); $("promptInput").focus();
  }
  function submitPromptModal() {
    const val = $("promptInput").value.trim(); $("promptModal").classList.add("hidden");
    if (val && promptHandler) promptHandler(val); promptHandler = null;
  }
  $("btnPromptCancel").onclick = () => $("promptModal").classList.add("hidden");
  $("btnPromptOK").onclick = submitPromptModal;
  $("promptInput").addEventListener("keydown", (e) => { if (e.key === "Enter") submitPromptModal(); });

  function openTypeTextModal() {
    if (!activePeer || !controlEnabled) return toast("Connect with Remote Control enabled first", "err");
    openPromptModal("REMOTE UNICODE INPUT", "Type Text on Remote PC", "Types text directly as Unicode keystrokes.", "Text to type…", (text) => {
      sendWS("input_text", { text }); toast("Sent text keystrokes");
    });
  }
  $("btnTypeText").onclick = openTypeTextModal;

  const baseCommands = [
    { label: "Switch to Devices & Discovery", kbd: "Ctrl+1", run: () => switchTab("devices") },
    { label: "Switch to Remote Screen", kbd: "Ctrl+2", run: () => switchTab("screen") },
    { label: "Switch to Files & Drop", kbd: "Ctrl+3", run: () => switchTab("files") },
    { label: "Switch to Mic & Camera Bridge", kbd: "Ctrl+4", run: () => switchTab("media") },
    { label: "Switch to Common Clipboard", kbd: "Ctrl+5", run: () => switchTab("clipboard") },
    { label: "Switch to Sync, Themes & Security", kbd: "Ctrl+6", run: () => switchTab("security") },
    { label: "Theme: Aether Midnight", kbd: "Theme", run: () => runAppAction("theme-midnight") },
    { label: "Theme: Ashen Dark", kbd: "Theme", run: () => runAppAction("theme-ashen") },
    { label: "Theme: Claude Warm Dark", kbd: "Theme", run: () => runAppAction("theme-claude-dark") },
    { label: "Theme: Claude Parchment Light", kbd: "Theme", run: () => runAppAction("theme-claude-light") },
    { label: "Toggle FPS Mode (Full Mouse + Keyboard Sync)", kbd: "Esc+~", run: toggleFPSMode },
    { label: "Capture System Keys (Win / Alt+Tab → Remote PC)", kbd: "", run: toggleKeyLock },
    { label: "Choose Save Folder for Received Files…", kbd: "", run: pickReceiveFolder },
    { label: "Host: Take Back / Toggle Remote Control", kbd: "Ctrl+Alt+P", run: toggleHostControl },
    { label: "Copy My 6-Digit Pair PIN", kbd: "Ctrl+Shift+P", run: copyOwnPIN },
    { label: "Open Local Received Files Folder", kbd: "Ctrl+O", run: () => runAppAction("open-received") },
    { label: "Save Remote Screenshot (PNG)", kbd: "Ctrl+S", run: saveRemoteScreenshot },
    { label: "Configure Windows LAN Firewall Rules", kbd: "", run: runFirewallHelper },
    { label: "Disconnect All Sessions (Kill Switch)", kbd: "Ctrl+Shift+D", run: triggerKillSwitch },
  ];

  function openCommandPalette() {
    $("cmdInput").value = ""; $("cmdModal").classList.remove("hidden"); renderCmdList(""); $("cmdInput").focus();
  }
  function renderCmdList(query) {
    const q = query.trim().toLowerCase();
    const dynamic = (state && state.discoveredPeers ? state.discoveredPeers : []).map((p) => ({
      label: `Connect to ${p.deviceName} (${p.ip})`, kbd: p.trusted ? "Trusted" : "PIN", run: () => openConnectModal(p),
    }));
    const all = [...dynamic, ...baseCommands].filter((c) => !q || c.label.toLowerCase().includes(q));
    const el = $("cmdList"); el.innerHTML = "";
    if (!all.length) { el.innerHTML = `<div class="empty-mini" style="padding:12px">No matching commands.</div>`; return; }
    all.forEach((cmd, idx) => {
      const btn = document.createElement("button");
      btn.className = "cmd-row" + (idx === 0 ? " selected" : "");
      btn.innerHTML = `<span>${escapeHtml(cmd.label)}</span>${cmd.kbd ? `<kbd>${escapeHtml(cmd.kbd)}</kbd>` : ""}`;
      btn.onclick = () => { $("cmdModal").classList.add("hidden"); cmd.run(); };
      el.appendChild(btn);
    });
  }
  $("btnOpenCmd").onclick = openCommandPalette;
  $("cmdInput").addEventListener("input", (e) => renderCmdList(e.target.value));
  $("cmdInput").addEventListener("keydown", (e) => { if (e.key === "Enter") { const first = $("cmdList").querySelector(".cmd-row"); if (first) first.click(); } });
  $("cmdModal").addEventListener("click", (e) => { if (e.target === $("cmdModal")) $("cmdModal").classList.add("hidden"); });

  function showInfoModal(eyebrow, title, html) {
    $("infoEyebrow").textContent = eyebrow; $("infoTitle").textContent = title; $("infoBody").innerHTML = html;
    $("infoModal").classList.remove("hidden");
  }
  $("btnInfoClose").onclick = () => $("infoModal").classList.add("hidden");

  function showDiagnosticsModal() {
    const ips = state && state.self.localIps.length ? state.self.localIps.join(", ") : "None detected";
    showInfoModal("DIAGNOSTICS", "Offline LAN & Firewall Status", `
      <div class="info-kv"><span>Local Wi-Fi IP(s)</span><strong class="mono">${escapeHtml(ips)}</strong></div>
      <div class="info-kv"><span>LAN Auto-Discovery</span><strong class="mono">UDP ${state ? state.self.discoveryPort : 47890}</strong></div>
      <div class="info-kv"><span>Encrypted TLS 1.3 Link</span><strong class="mono">TCP ${state ? state.self.servicePort : 47891}</strong></div>
      <div class="info-kv"><span>Internet Required</span><strong style="color:var(--ok)">No (100% Local LAN)</strong></div>
    `);
  }

  function showShortcutsModal() {
    showInfoModal("KEYBOARD SHORTCUTS", "Power-User Controls", `
      <div class="info-kv"><span>Command Palette</span><kbd>Ctrl + K</kbd></div>
      <div class="info-kv"><span>Switch Views (Devices → Security)</span><kbd>Ctrl + 1..6</kbd></div>
      <div class="info-kv"><span>Copy My Pair PIN</span><kbd>Ctrl + Shift + P</kbd></div>
      <div class="info-kv"><span>Open Received Files Folder</span><kbd>Ctrl + O</kbd></div>
      <div class="info-kv"><span>Save Remote Screenshot</span><kbd>Ctrl + S</kbd></div>
      <div class="info-kv"><span>Toggle Fullscreen</span><kbd>F11</kbd></div>
      <div class="info-kv"><span>Exit FPS Mode (Mouse + Keyboard Lock)</span><kbd>Esc + ~</kbd></div>
      <div class="info-kv"><span>Host Take Back / Toggle Control (Global)</span><kbd>Ctrl + Alt + P</kbd></div>
      <div class="info-kv"><span>Disconnect All Sessions</span><kbd>Ctrl + Shift + D</kbd></div>
    `);
  }

  function showAboutModal() {
    showInfoModal("ABOUT", `AetherDesk v${escapeHtml(state && state.app ? state.app.version : "2.0.0")}`, `
      <p>Single-executable local Wi-Fi desktop, gaming, audio, mic/camera, clipboard, and multi-GB file transfer workspace for Windows.</p>
      <div class="info-kv"><span>Control Plane Security</span><strong class="mono">TLS 1.3 + ECDSA P-256 (TOFU)</strong></div>
      <div class="info-kv"><span>Media Plane Transport</span><strong class="mono">Direct UDP + Instant PLI + ABR</strong></div>
      <div class="info-kv"><span>Video / Audio Codecs</span><strong class="mono">MF H.264 WebCodecs + 4:1 ADPCM</strong></div>
      <div class="info-kv"><span>Game Input Engine</span><strong class="mono">Hardware Scan Codes + 1ms Timer</strong></div>
    `);
  }

  // --- Utilities & Settings ---
  function copyOwnPIN() { if (!state) return; navigator.clipboard.writeText(state.self.pin).catch(() => {}); toast(`Pair PIN (${state.self.pin}) copied`); }
  async function rotateOwnPIN() { const res = await api("/api/pin/rotate", { method: "POST" }); $("selfPin").textContent = res.pin; $("railPinVal").textContent = res.pin; toast("Generated new 6-digit Pair PIN"); }
  async function triggerKillSwitch() {
    lastConnectParams = null;
    stopAutoReconnect();
    await api("/api/sessions/disconnect-all", { method: "POST" });
    setActivePeer(null);
    toast("All connections terminated", "err");
    refreshState();
  }
  async function runFirewallHelper() {
    toast("Opening Windows Firewall permission prompt…");
    const res = await api("/api/firewall", { method: "POST" });
    if (res.ok) toast("LAN Firewall rules configured!"); else toast(res.error || "Firewall prompt cancelled", "err");
  }

  $("btnCopyPin").onclick = copyOwnPIN;
  $("railPinCard").onclick = copyOwnPIN;
  $("btnRotatePin").onclick = rotateOwnPIN;
  $("btnCustomPin").onclick = () => {
    openPromptModal("SECURITY", "Set Custom 6-Digit PIN", "Choose your own 6-digit numeric pairing PIN.", "e.g. 246810", async (pin) => {
      if (!/^\d{6}$/.test(pin)) return toast("PIN must be exactly 6 digits", "err");
      const res = await api("/api/pin/set", { method: "POST", json: { pin } });
      $("selfPin").textContent = res.pin;
      $("railPinVal").textContent = res.pin;
      toast(`Custom PIN (${res.pin}) saved`);
    });
  };
  $("btnCopyIp").onclick = () => {
    const ip = state && state.self && state.self.localIps && state.self.localIps[0];
    if (!ip) return toast("No local IP detected", "err");
    navigator.clipboard.writeText(ip).catch(() => {});
    toast(`Copied local IP (${ip})`);
  };
  $("btnToggleDiscovery").onclick = async () => {
    if (!state) return;
    const nextVal = !(state.settings.discoveryEnabled !== false);
    $("chkDiscoveryEnabled").checked = nextVal;
    await saveSettings();
    toast(nextVal ? "LAN Discovery turned ON" : "LAN Discovery turned OFF (zero background traffic)");
  };
  $("btnKillSwitch").onclick = triggerKillSwitch;
  $("btnDiagnosticsQuick").onclick = runFirewallHelper;
  $("btnFirewallSettings").onclick = runFirewallHelper;

  $("btnSendClipText").onclick = async () => {
    const text = $("clipQuickText").value;
    if (!text.trim()) return;
    await api("/api/clipboard/send", { method: "POST", json: { text } });
    $("clipQuickText").value = ""; toast("Pushed to both clipboards");
  };
  async function pickReceiveFolder() {
    try {
      const res = await api("/api/pick-folder", { method: "POST", json: { apply: true, title: "Choose Where Incoming Files Are Saved" } });
      if (res.ok && res.path) {
        toast(`Incoming files will now save to: ${res.path}`);
        refreshState();
      } else if (!res.cancelled && res.error) {
        toast("Folder picker error: " + res.error, "err");
      }
    } catch (e) {
      toast("Folder picker failed: " + e.message, "err");
    }
  }
  $("btnPickReceiveFolder").onclick = pickReceiveFolder;
  $("btnBrowseRecFolder").onclick = pickReceiveFolder;
  $("btnOpenLocalReceived").onclick = () => api("/api/open-folder", { method: "POST", json: {} });
  $("btnOpenRecFolder").onclick = () => api("/api/open-folder", { method: "POST", json: {} });

  async function saveDeviceName() {
    const name = $("inputDeviceName").value.trim(); if (!name) return;
    await api("/api/device/name", { method: "POST", json: { name } });
    toast("Device name updated"); refreshState();
  }
  $("btnSaveName").onclick = saveDeviceName;
  $("inputDeviceName").addEventListener("keydown", (e) => { if (e.key === "Enter") saveDeviceName(); });

  async function saveSettings() {
    if (!state) return;
    const next = {
      ...state.settings,
      discoveryEnabled: $("chkDiscoveryEnabled").checked,
      allowRemoteControl: $("chkAllowControl").checked,
      syncClipboardText: $("chkSyncClipText").checked,
      syncClipboardImage: $("chkSyncClipImage").checked,
      syncClipboard: $("chkSyncClipText").checked || $("chkSyncClipImage").checked,
      allowFileTransfer: $("chkAllowFiles").checked,
      fileAccessMode: $("selFileAccessMode") ? $("selFileAccessMode").value : (state.settings.fileAccessMode || "drop_only"),
      sharedFolders: state.settings.sharedFolders || [],
      allowMicBridge: $("chkAllowMic").checked,
      allowCameraBridge: $("chkAllowCam").checked,
      useDirectUdp: $("chkUseDirectUDP").checked,
      preferH264: $("chkPreferH264").checked,
      autoAcceptWithPin: $("chkAutoAccept").checked,
      receiveFolder: $("inputReceiveFolder").value.trim() || state.settings.receiveFolder,
      theme: document.documentElement.getAttribute("data-theme") || "midnight",
    };
    await api("/api/settings", { method: "POST", json: next });
    toast("Sync & security preferences saved");
    refreshState();
  }
  ["chkDiscoveryEnabled", "chkAllowControl", "chkSyncClipText", "chkSyncClipImage", "chkAllowFiles", "selFileAccessMode", "chkAllowMic", "chkAllowCam", "chkUseDirectUDP", "chkPreferH264", "chkAutoAccept"].forEach((id) => {
    const el = $(id);
    if (el) el.addEventListener("change", saveSettings);
  });
  $("btnAddSharedFolder").onclick = async () => {
    try {
      const res = await api("/api/shared-folders/add", { method: "POST" });
      if (res.ok && res.path) {
        toast(`Shared folder added: ${res.path}`);
        refreshState();
      } else if (!res.cancelled && res.error) {
        toast(res.error, "err");
      }
    } catch (e) {
      toast("Could not add folder: " + e.message, "err");
    }
  };
  $("btnSaveRecFolder").onclick = saveSettings;

  function escapeHtml(s) {
    return String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }
  function formatBytes(b) {
    if (!b) return "0 B";
    const u = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(u.length - 1, Math.floor(Math.log(b) / Math.log(1024)));
    return (b / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 1) + " " + u[i];
  }

  setScreenControlsEnabled(false);
  const initTheme = params.get("theme");
  if (initTheme && THEMES.includes(initTheme)) applyTheme(initTheme, false);
  const initTab = params.get("tab");
  if (initTab && document.getElementById(`view-${initTab}`)) switchTab(initTab);
  connectLocalWS();
  refreshState();
  setInterval(refreshState, 3000);
})();
