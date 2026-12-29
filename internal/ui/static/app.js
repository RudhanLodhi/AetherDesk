(() => {
  const params = new URLSearchParams(window.location.search);
  const TOKEN = params.get("token") || "";
  const THEMES = ["midnight", "ashen", "claude-dark", "claude-light"];

  let ws = null;
  let state = null;
  let activePeer = null;
  let controlEnabled = true;
  let fitMode = true;
  let currentRemotePath = "";
  let currentParentPath = "";
  let pendingConnectTarget = null;
  let pendingApprovalId = null;
  let connectAbortCtrl = null;
  let activeTransfers = 0;

  // Differential DOM signatures (zero flicker!)
  let lastPeersSig = "";
  let lastIncomingSig = "";
  let lastTrustedSig = "";
  let lastClipSig = "";

  // Zero-queue frame dropper state
  let decodingVideo = false;
  let queuedVideoBuf = null;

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
    document.querySelectorAll(".nav-item").forEach((t) => t.classList.toggle("active", t.dataset.tab === tabName));
    document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === `view-${tabName}`));
    if (tabName === "screen" && activePeer) {
      startStream(true);
      $("screenStage").focus();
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
      case "toggle-fps-mouse": togglePointerLock(); break;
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

  window.addEventListener("keydown", (e) => {
    const inRemoteCanvas = (document.activeElement === $("screenStage") || document.pointerLockElement === canvas) && activePeer && controlEnabled;
    if (e.key === "Escape") {
      if (!$("cmdModal").classList.contains("hidden")) { $("cmdModal").classList.add("hidden"); return; }
      if (!$("infoModal").classList.contains("hidden")) { $("infoModal").classList.add("hidden"); return; }
      if (!$("promptModal").classList.contains("hidden")) { $("promptModal").classList.add("hidden"); return; }
      if (!$("connectModal").classList.contains("hidden")) { cancelConnectModal(); return; }
      closeAllMenus();
      return;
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
      if (activePeer && document.querySelector("#view-screen.active")) {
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
        return;
      }
      try {
        const msg = JSON.parse(ev.data);
        handleUIEvent(msg.type, msg.payload);
      } catch (_) {}
    };

    ws.onclose = () => setTimeout(connectLocalWS, 1500);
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
      case "peer_rtt":
        lastRttMs = payload.rttMs;
        lastPeerActivity = performance.now();
        $("unstableBanner").classList.add("hidden");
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

  // --- Zero-Queue Low-Latency Video Frame Renderer ---
  function handleIncomingVideoPacket(buf) {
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

  setInterval(() => {
    if (!activePeer || reconnecting) return;
    const now = performance.now();
    const elapsed = Math.max(0.2, (now - lastHudTime) / 1000);
    const fps = Math.round(frameCount / elapsed);
    const kbps = Math.round(bytesInSec / 1024 / elapsed);
    frameCount = 0; bytesInSec = 0; lastHudTime = now;
    const rtt = lastRttMs !== null ? `${lastRttMs} ms` : "— ms";
    const label = fps === 0 ? "Idle" : `${fps} FPS`;
    $("hudStats").textContent = `${label} • ${rtt} • ${kbps} KB/s`;

    // Show non-destructive "network hiccup" spinner if no pong/frame for 4.5s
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
    if (!reconnecting || !lastConnectParams) return;
    reconnectAttempt++;
    if (reconnectAttempt > MAX_RECONNECT_ATTEMPTS) {
      stopAutoReconnect();
      setActivePeer(null);
      toast(`Could not reconnect to ${lastConnectParams.deviceName}`, "err");
      lastConnectParams = null;
      return;
    }
    $("reconnectSub").textContent = `Attempt ${reconnectAttempt}/${MAX_RECONNECT_ATTEMPTS} • Waiting for ${lastConnectParams.deviceName} (${lastConnectParams.host})…`;

    // If router reassigned IP or peer moved interfaces, refresh IP by deviceId
    if (reconnectAttempt % 3 === 0) {
      try {
        const scan = await api("/api/scan", { method: "POST" });
        if (scan && scan.discoveredPeers) {
          const match = scan.discoveredPeers.find((p) => p.deviceId === lastConnectParams.deviceId);
          if (match) {
            lastConnectParams.host = match.ip;
            lastConnectParams.port = match.port;
          }
        }
      } catch (_) {}
    } else if (state && state.discoveredPeers && lastConnectParams.deviceId) {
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
        stopAutoReconnect();
        lastPeerActivity = performance.now();
        setActivePeer(res.peer);
        startStream(true);
        toast(`Reconnected to ${res.peer.deviceName}!`);
        return;
      }
    } catch (_) {}
    if (reconnecting) scheduleReconnectAttempt(2000);
  }

  $("btnRetryNow").onclick = () => { if (reconnecting) { clearTimeout(reconnectTimer); tryReconnectOnce(); } };
  $("btnCancelReconnect").onclick = () => {
    lastConnectParams = null;
    stopAutoReconnect();
    setActivePeer(null);
    toast("Reconnection cancelled");
  };

  function startStream(forceKeyframe = true) {
    if (!activePeer) return;
    const [q, fps, scale] = $("selQuality").value.split("|").map(Number);
    const monIdx = parseInt($("selMonitor").value || "0", 10);
    sendWS("stream_config", {
      streaming: true,
      monitorIndex: monIdx,
      quality: q,
      fps: fps,
      scalePct: scale || 100,
      forceKeyframe: forceKeyframe,
    });
  }

  function setScreenControlsEnabled(enabled) {
    ["selMonitor", "selQuality", "btnControlMode", "btnFpsMouse", "btnFitMode", "btnScreenshot", "btnTypeText", "btnSpecialKeys", "btnFullscreen", "btnDisconnectPeer"].forEach((id) => {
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
    } else {
      lastRttMs = null;
      if (document.pointerLockElement === canvas) document.exitPointerLock();
      $("connStatusPill").innerHTML = `<span class="pulse-dot offline"></span><span>LAN Ready</span>`;
      $("screenLiveDot").classList.add("hidden");
      $("screenPeerName").textContent = "Not Connected";
      canvas.classList.add("hidden");
      $("streamBanner").classList.add("hidden");
      $("screenPlaceholder").classList.remove("hidden");
      $("hudStats").textContent = "Idle • — ms • 0 KB/s";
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

    const st = state.settings;
    if (!params.get("theme") && st.theme && document.documentElement.getAttribute("data-theme") !== st.theme) {
      applyTheme(st.theme, false);
    }
    $("chkAllowControl").checked = st.allowRemoteControl;
    $("chkSyncClipText").checked = st.syncClipboardText;
    $("chkSyncClipImage").checked = st.syncClipboardImage;
    $("chkAllowFiles").checked = st.allowFileTransfer;
    $("chkAllowMic").checked = st.allowMicBridge;
    $("chkAllowCam").checked = st.allowCameraBridge;
    $("chkAutoAccept").checked = st.autoAcceptWithPin;
    $("clipSyncChip").textContent = (st.syncClipboardText || st.syncClipboardImage) ? "Auto-Sync ON" : "Auto-Sync OFF";

    if (state.activePeer && !activePeer && !reconnecting) setActivePeer(state.activePeer);

    renderPeers();
    renderIncomingSessions();
    renderTrustedDevices();
    renderClipboardHistory();
  }

  function renderPeers() {
    const peers = state.discoveredPeers || [];
    const navBadge = $("navPeerCount");
    navBadge.textContent = peers.length;
    navBadge.classList.toggle("hidden", peers.length === 0);
    $("scanStatus").textContent = peers.length ? `${peers.length} found on LAN` : "Scanning LAN…";

    const sig = JSON.stringify(peers.map((p) => [p.deviceId, p.deviceName, p.ip, p.port, p.trusted, p.shortFingerprint]));
    if (sig === lastPeersSig) return;
    lastPeersSig = sig;

    const list = $("peersList");
    if (!peers.length) {
      list.innerHTML = `
        <div class="radar-empty">
          <div class="radar-rings">${SVG.radar}</div>
          <div class="empty-title">Listening for AetherDesk on Wi-Fi…</div>
          <div class="empty-sub">Run <code>AetherDesk.exe</code> on your other PC or laptop. Devices appear here automatically — no internet required.</div>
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
        <button class="btn btn-primary btn-sm">Connect</button>
      `;
      card.querySelector("button").onclick = () => openConnectModal(p);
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
  function openConnectModal(peer) {
    pendingConnectTarget = peer;
    $("modalPeerTitle").textContent = `Connect to ${peer.deviceName}`;
    $("modalPeerMeta").textContent = `${peer.ip}:${peer.port}${peer.shortFingerprint ? " • TLS " + peer.shortFingerprint : ""}`;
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
      toast(`Connected to ${res.peer.deviceName}`);
      switchTab("screen");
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

  function triggerManualConnect() {
    const host = $("manualHost").value.trim();
    const pin = $("manualPin").value.trim();
    if (!host) return toast("Enter an IP address first", "err");
    pendingConnectTarget = { ip: host, port: 47891, deviceName: host, fingerprint: "", trusted: false };
    $("modalPinInput").value = pin;
    openConnectModal(pendingConnectTarget);
    if (pin.length === 6) performConnect();
  }
  $("btnManualConnect").onclick = triggerManualConnect;
  $("manualHost").addEventListener("keydown", (e) => { if (e.key === "Enter") triggerManualConnect(); });
  $("manualPin").addEventListener("keydown", (e) => { if (e.key === "Enter") triggerManualConnect(); });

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

  // --- Remote Desktop Input (Absolute + 120Hz Gaming Relative Pointer Lock!) ---
  function normalizedCoords(e) {
    const rect = canvas.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return null;
    return {
      nx: Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width)),
      ny: Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height)),
    };
  }

  function togglePointerLock() {
    if (!activePeer || !controlEnabled) return toast("Connect with Remote Control enabled first", "err");
    if (document.pointerLockElement === canvas) document.exitPointerLock();
    else canvas.requestPointerLock();
  }
  $("btnFpsMouse").onclick = togglePointerLock;
  document.addEventListener("pointerlockchange", () => {
    const locked = document.pointerLockElement === canvas;
    $("btnFpsMouse").classList.toggle("active-toggle", locked);
    $("btnFpsMouse").textContent = locked ? "FPS Lock: ON" : "FPS Mouse";
    if (locked) toast("3D Game Pointer Lock active — press Esc to release");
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
    if (!activePeer || !controlEnabled) return;
    if (document.activeElement !== $("screenStage") && document.pointerLockElement !== canvas) return;
    if (document.pointerLockElement === canvas && e.code === "Escape") return; // let browser exit lock
    e.preventDefault();
    sendWS("input_key", { code: e.code, down });
  };
  window.addEventListener("keydown", forwardKey(true));
  window.addEventListener("keyup", forwardKey(false));
  window.addEventListener("blur", releaseAllRemoteInputs);

  $("selMonitor").onchange = () => startStream(true);
  $("selQuality").onchange = () => startStream(true);
  $("btnControlMode").onclick = () => {
    controlEnabled = !controlEnabled;
    if (!controlEnabled) releaseAllRemoteInputs();
    updateControlButton();
  };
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
      el.requestFullscreen().catch(() => {});
    } else document.exitFullscreen().catch(() => {});
  }
  $("btnFullscreen").onclick = toggleFullscreen;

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

  function uploadSingleFile(file, destDir, relDir) {
    if (!activePeer) return toast("Connect to a device first to send files", "err");
    activeTransfers++; updateTransferBadge();
    const list = $("transferList");
    if (list.querySelector(".empty-mini")) list.innerHTML = "";
    const row = document.createElement("div");
    row.className = "transfer-item";
    const displayName = relDir ? `${relDir}/${file.name}` : file.name;
    row.innerHTML = `<div class="transfer-top"><span class="transfer-name" title="${escapeHtml(displayName)}">${escapeHtml(displayName)}</span><span class="mono muted pct">0%</span></div><div class="progress-track"><div class="progress-fill" style="width:0%"></div></div>`;
    list.prepend(row);

    const xhr = new XMLHttpRequest();
    xhr.open("POST", `/api/remote/upload?name=${encodeURIComponent(file.name)}&dest=${encodeURIComponent(destDir || "")}&rel=${encodeURIComponent(relDir || "")}&token=${encodeURIComponent(TOKEN)}`);
    xhr.setRequestHeader("X-Local-Token", TOKEN);
    const startTime = performance.now();
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable) {
        const pct = Math.round((ev.loaded / ev.total) * 100);
        const mbps = (ev.loaded / (1024 * 1024) / Math.max(0.1, (performance.now() - startTime) / 1000)).toFixed(1);
        row.querySelector(".pct").textContent = `${pct}% • ${mbps} MB/s`;
        row.querySelector(".progress-fill").style.width = `${pct}%`;
      }
    };
    const finish = () => { activeTransfers = Math.max(0, activeTransfers - 1); updateTransferBadge(); };
    xhr.onload = () => {
      finish();
      if (xhr.status === 200) {
        row.querySelector(".pct").textContent = "Verified ✓";
        row.querySelector(".progress-fill").style.width = "100%";
        row.querySelector(".progress-fill").style.background = "var(--ok)";
        toast(`Sent "${file.name}" to ${activePeer.deviceName}`);
        if (document.querySelector("#view-files.active")) loadRemoteDir(currentRemotePath);
      } else {
        row.querySelector(".pct").textContent = "Failed";
        row.querySelector(".progress-fill").style.background = "var(--danger)";
        toast(`Failed to send "${file.name}"`, "err");
      }
    };
    xhr.onerror = () => { finish(); row.querySelector(".pct").textContent = "Error"; row.querySelector(".progress-fill").style.background = "var(--danger)"; };
    xhr.send(file);
  }

  // --- Remote File Explorer ---
  async function loadRemoteDir(path) {
    if (!activePeer) return;
    try {
      const resp = await api(`/api/remote/fs/list?path=${encodeURIComponent(path || "")}`);
      if (resp.error) return toast(resp.error, "err");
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
    { label: "Toggle 3D Game Pointer Lock (FPS Mouse)", kbd: "", run: togglePointerLock },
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
      <div class="info-kv"><span>Disconnect All Sessions</span><kbd>Ctrl + Shift + D</kbd></div>
    `);
  }

  function showAboutModal() {
    showInfoModal("ABOUT", `AetherDesk v${escapeHtml(state && state.app ? state.app.version : "1.2.0")}`, `
      <p>Single-executable local Wi-Fi desktop, gaming, mic/camera, clipboard, and drag-and-drop workspace for Windows.</p>
      <div class="info-kv"><span>Transport Security</span><strong class="mono">TLS 1.3 + ECDSA P-256</strong></div>
      <div class="info-kv"><span>Video Pipeline</span><strong class="mono">Direct BGRA→YCbCr 8-Core Parallel</strong></div>
      <div class="info-kv"><span>Media Bridge</span><strong class="mono">48kHz PCM Mic + Live MJPEG Cam</strong></div>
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
  $("btnKillSwitch").onclick = triggerKillSwitch;
  $("btnDiagnosticsQuick").onclick = runFirewallHelper;
  $("btnFirewallSettings").onclick = runFirewallHelper;

  $("btnSendClipText").onclick = async () => {
    const text = $("clipQuickText").value;
    if (!text.trim()) return;
    await api("/api/clipboard/send", { method: "POST", json: { text } });
    $("clipQuickText").value = ""; toast("Pushed to both clipboards");
  };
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
      allowRemoteControl: $("chkAllowControl").checked,
      syncClipboardText: $("chkSyncClipText").checked,
      syncClipboardImage: $("chkSyncClipImage").checked,
      syncClipboard: $("chkSyncClipText").checked || $("chkSyncClipImage").checked,
      allowFileTransfer: $("chkAllowFiles").checked,
      allowMicBridge: $("chkAllowMic").checked,
      allowCameraBridge: $("chkAllowCam").checked,
      autoAcceptWithPin: $("chkAutoAccept").checked,
      receiveFolder: $("inputReceiveFolder").value.trim() || state.settings.receiveFolder,
      theme: document.documentElement.getAttribute("data-theme") || "midnight",
    };
    await api("/api/settings", { method: "POST", json: next });
    toast("Sync & security preferences saved");
    refreshState();
  }
  ["chkAllowControl", "chkSyncClipText", "chkSyncClipImage", "chkAllowFiles", "chkAllowMic", "chkAllowCam", "chkAutoAccept"].forEach((id) => {
    $(id).addEventListener("change", saveSettings);
  });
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
