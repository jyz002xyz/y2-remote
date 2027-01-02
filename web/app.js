// y2-remote client (phase 1a). No build step, no external dependencies (the terminal
// loads xterm.js from vendor/ when it is opened).
// Served only when logged in (without authentication, / is the login page).
'use strict';

(() => {
  // The files index.html loads before this one. A gateway older than this web page serves only the files it knows
  // (a fixed list), so a file added later is missing and the page would stay black without a word (2026-12-22): say so
  // and stop. Kept in the order of index.html
  const missing = ['Y2I18n', 'Y2Session', 'Y2KeyChars', 'Y2KeyInput', 'Y2SoftKeys', 'Y2Layout', 'Y2Clipboard', 'Y2Touch',
    'Y2Cursor', 'Y2Sdp', 'Y2Shortcuts', 'Y2AutoKbd', 'Y2TouchBar'].filter((k) => !window[k]);
  // On the practice page (its script tag is there) nothing may reach the host: without practice.js, do not connect
  const noPractice = !window.Y2Practice && document.querySelector('script[src$="/practice.js"]') !== null;
  if (missing.length > 0 || noPractice) {
    const ti = window.Y2I18n || { msg: (key, vars) => ({ key, vars }), text: (m) => m.key.replace('{missing}', m.vars.missing) };
    const m = ti.text(missing.length > 0
      ? ti.msg('This page could not load all of its files (missing: {missing}). The gateway is probably older than this web page: rebuild the gateway and restart it.', { missing: missing.join(', ') })
      : ti.msg('Practice could not start. Nothing was connected. Load the page again.', {}));
    if (missing.length > 0) console.error(`y2-remote: missing parts of the web page (${missing.join(', ')}): the gateway is probably older than the web page`);
    else console.error('y2-remote: practice.js did not run to its end; not connecting');
    const box = document.createElement('div');
    box.id = 'parts-missing';
    box.setAttribute('role', 'alert');
    box.textContent = m;
    document.body.appendChild(box);
    return;
  }
  const I = window.Y2I18n;
  const msg = I.msg;
  const $ = (id) => document.getElementById(id);
  const video = $('video');
  const sink = $('sink');
  const ui = {
    conn: $('st-conn'), fps: $('st-fps'), size: $('st-size'), drop: $('st-drop'),
    platform: $('st-platform'), focus: $('st-focus'), echo: $('st-echo'), sent: $('st-sent'),
    kbd: $('st-kbd'), tm: $('st-tm'), alert: $('st-alert'), layout: $('st-layout'), web: $('st-web'),
  };
  const tmRow = $('tm-row');
  const tmToggle = $('tm-toggle');
  const tmWarning = $('tm-warning');
  const kbdBtn = $('kbd-toggle');
  const reconnectBtn = $('reconnect');
  const zoomBtn = $('zoom-reset');
  let touchRec = null; // touch recognizer (created below; web/touch.js)
  let gestures = {};   // the gesture settings by host OS, only what differs from the defaults ("Gesture settings" below)
  let showShortcuts = () => {}; // draws the person's own buttons (set below)
  let autoKbd = { tap() {}, key() {}, field() {}, byHand() {}, typing() {}, again() {} }; // web/autokbd.js (set below)
  let autoAsk = () => {};
  let padReset = null; // forgets the fingers on the own keyboard and its trackpad (set below)
  let interrupted = false; // WebRTC lost the gateway for now ('disconnected'): the picture is old and input is not sent
  let pageZoomed = false; // the browser has zoomed the whole page: input is not sent (heldNow below)
  const lowlatBox = $('lowlat');
  const curRow = $('cur-row');
  const curBox = $('cur-local');
  const stCur = $('st-cur');
  const stPlay = $('st-play');
  // Box for the text being composed, notices, and the inactivity warning (2026-12-19)
  const preedit = $('preedit');
  const toast = $('toast');
  const idleWarnEl = $('idle-warn');
  const inputBlockedEl = $('input-blocked');
  const noVideoEl = $('no-video');
  let connectedAt = 0;       // performance.now() when the WebRTC connection first came up (0: not connected)
  let helperState = '';      // the gateway's report on the helper: 'up', 'down' ('' until the first report)
  let helperGone = 0;        // performance.now() when helperState became 'down'
  let noPicture = '';        // why the helper has no picture (no_picture; '': not told, or there is one)
  let imeAnchor = null;      // where the input field goes (normalized video coordinates {x, y}): the last click or tap; with a mouse, the host cursor
  let imePlaceQueued = false;
  let imeSinkPos = null;     // current position of the input field {left, top} (not moved while composing)
  const kf = { form: $('kf'), input: $('kf-input'), enter: $('kf-enter'), send: $('kf-send'), status: $('kf-status') };
  // #selftest: self-test that sends input automatically. #selftest-touch: only logs; the actions come from outside (DevTools Protocol)
  // Only when the gateway runs with -dev-selftest: both stay off, and the window functions of the self-test
  // (selftestSetup) do not exist, until /api/session says selftest (loadSession)
  let selftest = false;
  let selftestAuto = false;
  const selftestSetup = [];
  function enableSelftest() {
    if (selftest || !location.hash.startsWith('#selftest')) return;
    selftest = true;
    selftestAuto = location.hash === '#selftest';
    for (const f of selftestSetup) f();
  }

  // Static texts (data-i18n) in the current language
  I.apply();

  // The computer's sound (web/sound.js)
  const sound = window.Y2Sound.create({
    box: $('snd-on'), row: $('snd-row'), mark: $('st-sound'), note: $('st-snd'), msg, setText: I.setText,
    log: (s) => { if (selftest) console.log('SELFTEST sound ' + s); },
    send: (on) => {
      const c = ch.control;
      if (!c || c.readyState !== 'open') return false;
      c.send(JSON.stringify({ type: 'set_sound', active: on }));
      return true;
    },
  });
  $('st-sound').addEventListener('click', () => sound.stop());

  // The size of the computer's screen (web/fit.js)
  const fit = window.Y2Fit.create({
    select: $('fit-select'), row: $('fit-row'),
    // in the notebook layout, the most that the video may take (fitStage makes the stage lower for a wide screen)
    area: () => ({ w: window.innerWidth, h: nbActive ? nbActive.top.height : window.innerHeight }),
    typing: () => { // only a touch device has a keyboard that takes room
      const e = document.activeElement;
      return window.matchMedia('(pointer: coarse)').matches && !!e && (e.tagName === 'TEXTAREA' || e.tagName === 'INPUT');
    },
    held: () => pageZoomed, // a zoomed page may have another size
    log: (s) => { if (selftest) console.log('SELFTEST fit ' + s); },
    send: (width, height) => {
      const c = ch.control;
      if (!c || c.readyState !== 'open') return false;
      c.send(JSON.stringify({ type: 'set_screen', width, height }));
      return true;
    },
  });
  window.addEventListener('resize', () => fit.changed());

  // m is a message (Y2I18n.msg, shown again in the new language after a language change) or a plain string.
  // Every text of the elements below changes through here or I.setText (see Y2I18n.setText)
  function setStatus(el, m, cls) {
    I.setText(el, m);
    el.className = cls || '';
  }

  // compose builds a message from a template that is not translated itself (only its translatable parts in vars are)
  function compose(key, vars) {
    return { key, vars };
  }

  // ---------------- Connection ----------------

  let ws = null;
  let pc = null;
  let ch = {};          // DataChannels (motion / input / control)
  let inSeq = 0;        // sequence number of the input channel (from 1 for each PeerConnection)
  let retryTimer = null;
  let replaced = false; // replaced by another client: do not reconnect automatically
  let idleClosed = false; // disconnected for inactivity: do not reconnect automatically (the gateway ended the login session, so the "Reconnect" button goes back to the login page)
  // Screen sharing was stopped on the host from outside (capture_closed): the notice, kept until "Reconnect" is
  // pressed. Do not reconnect automatically (the user decides when to start sharing again)
  let captureClosed = null;
  let captureClosedReason = '';
  let imeNoticeShown = false; // whether "the host input source cannot be used" was shown on this connection (once per connection)
  let videoRejected = false;
  // Why this connection was started (when control opens, the gateway is told with client_event connect_* and records it
  // in the audit log). initial: page opened, retry: automatic reconnect after a disconnect, reconnect: the "Reconnect"
  // button, pageshow: the page came back
  let connectReason = 'initial';
  // The gateway sends its ICE candidates as they are gathered, and gathering starts before the answer is sent, so a
  // candidate can arrive before the answer. addIceCandidate fails without a remote description and the candidate would
  // be lost (ICE then stays in checking: seen in CI on 2026-12-19). Such candidates are held here and added after the
  // answer (onSignal)
  let earlyCandidates = [];

  setStatus(ui.conn, msg('Not connected'));

  // ---- The web version (2026-12-22) ----
  // The gateway sends a fingerprint of the web files it serves (web_version in /api/session). The page keeps the one it
  // was loaded with and shows it in the Status tab ("Page"). Reconnecting does not load the JavaScript again, so each
  // later connection asks again: if the server's files changed, the page is older than them and a notice asks for a
  // reload (once per new version)
  const WEB_VERSION_RE = /^[0-9a-f]{8}$/;
  let webLoaded = '';  // the version this page was loaded with
  let webNoticed = ''; // the newer version a notice was shown for
  let webFake = '';    // selftest: the version the server is taken to report on later connections
  function noteWebVersion(v, later) {
    if (later && webFake) v = webFake;
    if (typeof v !== 'string' || !WEB_VERSION_RE.test(v)) return;
    if (!webLoaded) {
      webLoaded = v;
      I.setText(ui.web, v);
      if (selftest) console.log('SELFTEST web version ' + v);
      return;
    }
    if (v === webLoaded) return;
    I.setText(ui.web, msg('{loaded} (server: {server})', { loaded: webLoaded, server: v }));
    ui.web.className = 'warn';
    if (webNoticed === v) return;
    webNoticed = v;
    showToast(msg('A newer page is available. Reload the page.'), 10000, 'web');
    if (selftest) console.log(`SELFTEST web version changed loaded=${webLoaded} server=${v}`);
  }
  async function checkWebVersion() {
    try {
      const r = await fetch('/api/session', { credentials: 'same-origin', headers: window.Y2Session.headers() });
      const s = await r.json();
      if (s.authenticated) noteWebVersion(s.web_version, true);
    } catch (_) { /* checked again on the next connection */ }
  }

  function connect(reason) {
    if (reason && reason !== 'initial') checkWebVersion();
    loadGestures();
    clearTimeout(retryTimer);
    retryTimer = null;
    teardown();
    connectReason = reason || 'initial';
    showTextMethod(null); // switching lasts only for the session; a new connection waits for the helper's notice
    setStatus(ui.conn, msg('Preparing the connection…'), 'warn');
    noteConnStep('signaling');
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    // Only the "Reconnect" button asks for sharing that was stopped on the host to start again (docs/IPC.md section 9.3)
    const query = [reason === 'reconnect' ? 'resume=1' : '', fit.query()].filter(Boolean).join('&');
    ws = new WebSocket(`${proto}//${location.host}/ws${query ? '?' + query : ''}`, window.Y2Session.wsProtocols());
    const sock = ws;
    if (twoNetworks) setTimeout(() => { if (sock.readyState === WebSocket.CONNECTING) giveUp(sock); }, MOVE_OPEN_MS);
    ws.onopen = () => {
      noteConnStep('signaling_open');
      return startPeer();
    };
    // Signaling messages are handled one at a time, in arrival order (an answer is applied before the candidates that
    // follow it). Candidates that arrive before the answer are held until it is applied (onSignal)
    let chain = Promise.resolve();
    earlyCandidates = [];
    ws.onmessage = (ev) => {
      const m = JSON.parse(ev.data);
      chain = chain.then(() => onSignal(m));
    };
    ws.onclose = async () => {
      noteConnStep('signaling_closed');
      if (!offlineSince) offlineSince = performance.now();
      teardown();
      if (idleClosed) {
        // The gateway also ended the login session, so "Reconnect" goes back to the login page (passkey)
        setStatus(ui.conn, msg('Disconnected because there was no activity ("Reconnect" logs in again with your passkey)'), 'bad');
        if (selftest) console.log('SELFTEST idle disconnected');
        return;
      }
      if (replaced) {
        setStatus(ui.conn, msg('Another client connected ("Reconnect" takes the connection back)'), 'bad');
        return;
      }
      if (captureClosed) {
        setStatus(ui.conn, captureClosed, 'bad');
        return;
      }
      if (!(await stillLoggedIn())) return;
      if (ws || retryTimer) return; // while waiting, another path (page shown again, the button) reconnected
      setStatus(ui.conn, msg('Disconnected (reconnecting in 2 s)'), 'bad');
      retryTimer = setTimeout(() => connect('retry'), 2000);
    };
  }

  // ---- Moving between networks ----
  // When the gateway listens on two networks (two_networks in /api/session; also-listen), this device may leave one and
  // reach the gateway through the other, under the same name. The old connection then never comes back, but the browser
  // takes long to give it up: about 30 s for WebRTC, and longer for the closing of a WebSocket that nobody answers. So
  // while the connection is interrupted, the page asks the gateway over HTTP; if that works and WebRTC stays
  // interrupted, it connects again
  const MOVE_ASK_MS = 3000;   // between questions, and how long the interruption must go on after an answer
  const MOVE_OPEN_MS = 8000;  // for opening a WebSocket (the name may still lead to the address in the other network)
  let terminal = null; // the terminal while it covers the page (web/terminal.js; "The terminal" below)
  let fieldBelow = null; // text_field while the terminal covers the page: the last one, for when it is closed
  let twoNetworks = false;
  let moveTimer = null;
  function giveUp(sock) { // as if the WebSocket had closed now
    const closed = sock && sock === ws && sock.onclose;
    if (!closed) return;
    sock.onclose = null;
    try { sock.close(4000, 'close_failed'); } catch (_) { /* not open yet: teardown closes it */ }
    closed();
  }
  function watchMove() {
    clearTimeout(moveTimer);
    if (!twoNetworks || !interrupted) return;
    const sock = ws;
    const same = () => interrupted && sock === ws;
    moveTimer = setTimeout(async () => {
      if (!same()) return;
      try {
        await fetch('/api/session', { credentials: 'same-origin', cache: 'no-store', headers: window.Y2Session.headers(), signal: AbortSignal.timeout(MOVE_ASK_MS) });
      } catch (_) {
        if (same()) watchMove();
        return;
      }
      if (!same()) return;
      moveTimer = setTimeout(() => {
        if (!same()) return;
        if (selftest) console.log('SELFTEST moved to another network');
        giveUp(sock);
      }, MOVE_ASK_MS);
    }, MOVE_ASK_MS);
  }

  // Go back to the login page. The page is chosen by the cookie alone, so the cookie is cleared first (otherwise a
  // cookie without its binding, e.g. after the device storage was cleared, would bring back this page)
  async function backToLogin() {
    try {
      await fetch('/api/logout', { method: 'POST', credentials: 'same-origin', headers: window.Y2Session.headers({ 'Content-Type': 'application/json' }), body: '{}' });
    } catch (_) { /* go to the login page anyway */ }
    window.Y2Session.clear();
    location.replace('/');
  }

  // Go back to the login page if the login session has expired
  async function stillLoggedIn() {
    try {
      const r = await fetch('/api/session', { credentials: 'same-origin', headers: window.Y2Session.headers(), signal: twoNetworks ? AbortSignal.timeout(MOVE_ASK_MS) : null });
      const s = await r.json();
      if (!s.authenticated) {
        await backToLogin();
        return false;
      }
      showSettingsTrial(s.settings_trial);
    } catch (_) { /* network failures are handled by reconnecting */ }
    return true;
  }

  // Close the connection. closeEvent is the reason when we disconnect ourselves (close_reconnect, close_pagehide,
  // close_logout). The reason reaches the gateway two ways: the control channel's client_event, and the WebSocket close
  // frame (code 4000, reason string). With a reason, the WebSocket is closed first and the PeerConnection afterwards
  // (if the DTLS close arrived first, the gateway would stop the session before reading the WebSocket close frame and
  // the reason would be lost). On page exit (pagehide) we do not wait
  function teardown(closeEvent) {
    releaseAll('disconnect');
    interrupted = false; // it belonged to the old connection
    hideIdleWarning();
    showInputBlocked(false);
    connectedAt = 0;
    helperState = ''; // the next connection gets its own report
    noPicture = '';
    coverPicture(0); // the next connection counts its frames from 0
    updateNoVideo(null);
    clip.detach(); // running transfers end; nothing partial is kept
    sound.closed();
    if (terminal) terminal.lost();
    showScene(null);
    if (closeEvent) sendClientEvent(closeEvent);
    if (ws) {
      ws.onclose = null;
      try {
        if (closeEvent) ws.close(4000, closeEvent); else ws.close();
      } catch (_) {
        ws.close();
      }
      ws = null;
    }
    if (pc) {
      const old = pc;
      pc = null;
      for (const c of Object.values(ch)) c.onmessage = null;
      old.onconnectionstatechange = null;
      old.ontrack = null;
      old.onicecandidate = null;
      if (closeEvent && closeEvent !== 'close_pagehide') setTimeout(() => old.close(), 300);
      else old.close();
    }
    ch = {};
  }

  // Tell the gateway about a client event (not sent when control is not open).
  // The gateway accepts only the fixed names (rtc.ClientEvents)
  function sendClientEvent(ev) {
    const c = ch.control;
    if (!c || c.readyState !== 'open') return false;
    c.send(JSON.stringify({ type: 'client_event', event: ev }));
    if (selftest) console.log('SELFTEST client_event ' + ev);
    return true;
  }

  function send(obj) {
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(obj));
  }

  // ---------------- Low-latency playback ----------------
  // Set the receiver's wait (RTCRtpReceiver.jitterBufferTarget) to 0, and offer the playout-delay extension so that the
  // gateway adds minimum and maximum 0 (Chrome then shows each decoded frame at once instead of waiting for smoothness).
  // When off, the extension is removed from the offer and jitterBufferTarget goes back to the browser default. Saved on
  // the device (default on)
  const LOWLAT_KEY = 'y2-remote.lowlatency';
  // Returns the value saved on the device ('1' / '0') as a boolean; null when not saved (the server default
  // client_defaults is used)
  function storedBool(key) {
    try {
      const v = localStorage.getItem(key);
      return v === null ? null : v !== '0';
    } catch (_) { return null; }
  }
  let lowLatency = storedBool(LOWLAT_KEY) ?? true;
  lowlatBox.checked = lowLatency;

  function applyJitterTarget(receiver) {
    if (!receiver || !('jitterBufferTarget' in receiver)) return false;
    try {
      receiver.jitterBufferTarget = lowLatency ? 0 : null; // null restores the browser default
      return true;
    } catch (e) {
      noteError('jitterBufferTarget', e);
      return false;
    }
  }

  // Remove the playout-delay extension (its a=extmap lines, matched by exact URI) from the offer. See web/sdp.js
  const stripPlayoutDelay = window.Y2Sdp.stripPlayoutDelay;

  // Show the playback state in Details (for checks on real devices)
  function showPlay() {
    if (!pc) { I.setText(stPlay, '–'); return; }
    const rd = pc.remoteDescription;
    const pd = !!(rd && window.Y2Sdp.hasPlayoutDelay(rd.sdp));
    const r = pc.getReceivers()[0];
    const jbt = r && 'jitterBufferTarget' in r ? r.jitterBufferTarget : undefined;
    const wait = jbt === undefined ? msg('unsupported') : (jbt === null ? msg('default') : jbt + 'ms');
    I.setText(stPlay, msg('playout-delay {pd}, wait {wait}', { pd: pd ? '0' : msg('none'), wait }));
    if (selftest) console.log(`SELFTEST play lowlat=${lowLatency ? 1 : 0} playout=${pd ? 1 : 0} jbt=${jbt === undefined ? 'na' : jbt}`);
  }

  lowlatBox.addEventListener('change', () => {
    lowLatency = lowlatBox.checked;
    try { localStorage.setItem(LOWLAT_KEY, lowLatency ? '1' : '0'); } catch (_) { /* keep working with the in-memory value */ }
    lowlatBox.blur();
    if (selftest) console.log('SELFTEST lowlat ' + (lowLatency ? 1 : 0));
    // playout-delay is negotiated when connecting, so re-establish the connection (not while sharing is stopped on the
    // host: "Reconnect" would start it again)
    if (!captureClosed) reconnectBtn.click();
  });

  async function startPeer() {
    resetCursor(); // the gateway sends the shape and drawing mode again when the control channel opens
    imeNoticeShown = false;
    videoRejected = false;
    lastDecoded = null;
    inSeq = 0;
    pc = new RTCPeerConnection({ iceServers: [] });
    const tr = pc.addTransceiver('video', { direction: 'recvonly' });
    applyJitterTarget(tr.receiver);
    // Prefer H.264 (Safari compatibility). Set only in browsers that support it
    if (tr.setCodecPreferences && window.RTCRtpReceiver && RTCRtpReceiver.getCapabilities) {
      const caps = RTCRtpReceiver.getCapabilities('video');
      if (caps) {
        const h264 = caps.codecs.filter((c) => c.mimeType.toLowerCase() === 'video/h264');
        if (h264.length) tr.setCodecPreferences(h264);
      }
    }

    sound.offer(pc);

    // motion: pointer movement only (ordered, no retransmission)
    // input: buttons, wheel, keys, committed text, release_all (reliable, ordered, with sequence numbers)
    ch.motion = pc.createDataChannel('motion', { ordered: true, maxRetransmits: 0 });
    ch.input = pc.createDataChannel('input', { ordered: true });
    ch.control = pc.createDataChannel('control', { ordered: true });
    ch.control.onmessage = (ev) => onControl(JSON.parse(ev.data));
    // cursor: host cursor state (gateway -> client only; ordered, no retransmission; added 2026-12-15)
    ch.cursor = pc.createDataChannel('cursor', { ordered: true, maxRetransmits: 0 });
    ch.cursor.onmessage = (ev) => onCursorState(JSON.parse(ev.data));
    // clipboard: clipboard sharing (reliable, ordered; JSON as text, chunks as binary; web/clipboard.js, docs/CLIPBOARD.md)
    ch.clipboard = pc.createDataChannel('clipboard', { ordered: true });
    clip.attach(ch.clipboard);
    ch.control.onopen = () => {
      sendClientEvent('connect_' + connectReason);
      flushErrorReports();
      requestKeyframe('connected'); // get a complete picture (IDR) right away even when joining mid-stream
      sound.opened();
      autoAsk(true);
      if (terminal) terminal.connected();
      if (selftestAuto) runSelftest();
    };
    for (const [name, c] of Object.entries(ch)) {
      c.addEventListener('open', () => { showSent(); if (selftest) console.log('SELFTEST channel open ' + name); });
      c.addEventListener('close', () => { showSent(); if (selftest) console.log('SELFTEST channel close ' + name); });
    }
    resetSent();

    pc.ontrack = (ev) => {
      if (ev.track.kind === 'audio') { sound.track(ev.track); return; }
      applyJitterTarget(ev.receiver);
      video.srcObject = ev.streams[0] || new MediaStream([ev.track]);
      video.play().catch(() => {});
      watchFrames();
    };
    pc.onicecandidate = (ev) => {
      if (ev.candidate) send({ type: 'candidate', candidate: ev.candidate.toJSON() });
    };
    pc.onconnectionstatechange = () => {
      const s = pc.connectionState;
      noteConnStep(s);
      setStatus(ui.conn, connLabel(s), s === 'connected' ? 'ok' : (s === 'failed' ? 'bad' : 'warn'));
      if (selftest) console.log('SELFTEST state=' + s);
      // While interrupted, input would wait in the browser and reach the host later, aimed at an old picture: it is
      // dropped instead, and the page says that there is no connection
      if (s === 'disconnected' && !interrupted) {
        interrupted = true;
        if (terminal) terminal.interrupted(true);
        clip.interrupted(true);
        updateNoVideo(null);
        watchMove();
      } else if (s === 'connected' && interrupted) {
        interrupted = false;
        if (terminal) terminal.interrupted(false);
        clip.interrupted(false);
        inputDirty = true; // releases that were dropped
        releaseAll('interrupted');
        updateNoVideo(null);
      }
      if (s === 'connected') {
        if (!connectedAt) connectedAt = performance.now();
        offlineSince = 0;
        const t = pc.getTransceivers()[0];
        if (t && t.currentDirection === 'stopped') {
          // H.264 could not be negotiated (e.g. Firefox without the OpenH264 plugin)
          setStatus(ui.fps, msg('No video: H.264 is not supported'), 'bad');
          videoRejected = true;
        }
      }
      // WebRTC failed: close the WebSocket (onclose reconnects after 2 seconds). The reason goes in the close frame
      if (s === 'failed' && ws) {
        if (twoNetworks) giveUp(ws); else ws.close(4000, 'close_failed');
      }
    };

    const offer = await pc.createOffer();
    await pc.setLocalDescription({ type: 'offer', sdp: window.Y2Sound.stereo(offer.sdp) });
    const sdp = pc.localDescription.sdp;
    send({ type: 'offer', sdp: lowLatency ? sdp : stripPlayoutDelay(sdp), input_hold: true });
  }

  // The last steps of connecting under their technical names, for "Save diagnostics" (the page shows plain words)
  const CONN_STEPS = 20; // as many as the gateway keeps
  let connSteps = [];
  function noteConnStep(state) {
    connSteps = [...connSteps, { at: Math.round(performance.now()), state }].slice(-CONN_STEPS);
  }

  // Text of the WebRTC connection state (unknown states are shown as they are)
  function connLabel(s) {
    switch (s) {
      case 'new': return msg('Preparing');
      case 'connecting': return msg('Connecting the video…');
      case 'connected': return msg('Connected');
      case 'disconnected': return msg('Interrupted');
      case 'failed': return msg('Failed');
      case 'closed': return msg('Closed');
      default: return s;
    }
  }

  async function addCandidate(c) {
    try {
      await pc.addIceCandidate(c);
    } catch (e) {
      console.error('adding an ICE candidate failed', String(e));
    }
  }

  async function onSignal(m) {
    try {
      if (m.type === 'answer') {
        await pc.setRemoteDescription({ type: 'answer', sdp: m.sdp });
        const held = earlyCandidates;
        earlyCandidates = [];
        if (selftest && held.length) console.log('SELFTEST candidates held until the answer: ' + held.length);
        for (const c of held) await addCandidate(c);
        showPlay();
      } else if (m.type === 'candidate' && m.candidate) {
        if (!pc || !pc.remoteDescription) earlyCandidates.push(m.candidate);
        else await addCandidate(m.candidate);
      } else if (m.type === 'error') {
        if (m.code === 'replaced') replaced = true;
        if (m.code === 'idle') idleClosed = true;
        if (m.code === 'unauthenticated') { location.replace('/'); return; }
        // The gateway's message (English) is the key, so a translation can be added to web/i18n/ja.js
        setStatus(ui.conn, typeof m.message === 'string' && m.message ? msg(m.message) : '', 'bad');
      }
    } catch (e) {
      console.error('signaling message handling failed', String(e));
    }
  }

  // ---------------- Notices from the gateway and the helper ----------------

  // The host keyboard layout (host_layout_info from /api/session and from the helper notice): the key input field and
  // the decision "key position or character" (Y2KeyInput.keyAsText) follow it. A configured host-layout that differs
  // from the layout found on the host is shown in the HUD and in the bar
  let layoutWarning = null;
  function applyHostLayout(info) {
    if (!info || typeof info !== 'object' || !window.Y2KeyInput) return;
    try { window.Y2KeyInput.setHostLayout(info.layout); } catch (_) { return; }
    const src = { config: msg('setting'), helper: msg('found on the host'), default: msg('default') }[info.source] || '';
    layoutWarning = null;
    if (info.mismatch) {
      layoutWarning = msg('Keyboard layout: the setting is {set} but the host uses {host}', { set: info.layout, host: info.detected });
    } else if (info.unsupported) {
      layoutWarning = msg('Keyboard layout: the host uses {host}, which is not supported (using {set})', { set: info.layout, host: info.detected });
    }
    setStatus(ui.layout, layoutWarning || compose('{layout} ({source})', { layout: info.layout, source: src }), layoutWarning ? 'bad' : 'ok');
    if (layoutWarning) {
      I.setText(ui.alert, layoutWarning);
      ui.alert.hidden = false;
    }
    if (selftest) console.log(`SELFTEST layout ${info.layout} source=${info.source} mismatch=${!!info.mismatch}`);
    if (keyrowReady) buildKeyrow(); // the input source key differs by layout (Windows)
  }

  function onControl(m) {
    if (m.type === 'helper') {
      clip.setByTap(m.copy_by_tap === true);
      barApps = m.connected === true && m.copy_by_tap === false;
      sound.available(m.connected && m.sound === true);
      fit.available(m.connected && m.fit_screen === true);
      $('nb-auto-row').hidden = !(m.connected && m.text_field === true);
      autoAsk(false);
      if (m.connected) {
        const keysWere = padHost();
        hostPlatform = typeof m.platform === 'string' ? m.platform : '';
        showGestures(); // the settings of this OS
        if (window.Y2KeyInput) window.Y2KeyInput.setHostPlatform(hostPlatform);
        hostSecureDesktop = Array.isArray(m.capabilities) && m.capabilities.includes('secure_desktop');
        if (helperState === 'down') awaitNewPicture();
        helperState = 'up';
        updateSummary();
        const caps = m.capabilities.length ? ` (${m.capabilities.join(', ')})` : '';
        setStatus(ui.platform, m.platform + caps, 'ok');
        ui.alert.hidden = !captureClosed; // the capture_closed notice stays until "Reconnect"
        applyHostLayout(m.host_layout_info);
        if (keyrowReady) buildKeyrow(); // labels for the host's OS (also when no layout came)
        showShortcuts();
        if (!$('tab-keymap').hidden) showKeyMap(); // those of this OS
        if (nbActive && keysWere && padHost() !== keysWere) guard.moved('all'); // other keys under the fingers now
      } else {
        // The gateway runs permanently (decided 2026-12-15), so a missing helper usually means that no headless session
        // is running on the host (for example, someone is logged in locally)
        setStatus(ui.platform, msg('Helper not connected (the headless session may not be running on the host)'), 'bad');
        // Show it in the bar too (visible even with Details closed)
        I.setText(ui.alert, captureClosed || msg('Helper not connected'));
        ui.alert.hidden = false;
        if (selftest) console.log('SELFTEST helper disconnected');
        showScene(null);
        showInputBlocked(false);
        if (helperState !== 'down') helperGone = performance.now();
        helperState = 'down'; // the middle of the screen says so after NO_VIDEO_MS (the bar above may be hidden)
        coverPicture(Infinity);
        updateSummary();
        resetCursor();
        I.setText(ui.size, '');
      }
    } else if (m.type === 'video_info') {
      // encoder is the encoder the helper uses (vah264lpenc or x264enc for helper-linux). Empty for the mock
      I.setText(ui.size, `${m.width}×${m.height}@${m.fps}` + (m.encoder ? ` ${m.encoder}` : ''));
      if (selftest) console.log('SELFTEST video_info ' + ui.size.textContent);
    } else if (m.type === 'sound_state') {
      sound.state(m.active === true);
      if (selftest) console.log('SELFTEST sound_state ' + (m.active === true));
    } else if (m.type === 'text_field') {
      if (selftest) console.log('SELFTEST text_field ' + (m.active === true));
      if (terminal) fieldBelow = m.active === true; // the keyboard of the screen stays as it is below the terminal
      else autoKbd.field(m.active === true);
    } else if (m.type === 'sound_slow') {
      sound.slow(m.slow === true);
    } else if (m.type === 'text_method') {
      showTextMethod(m);
    } else if (m.type === 'scroll_pref') {
      scrollNatural = m.natural === true;
      if (selftest) console.log('SELFTEST scroll_pref natural=' + scrollNatural);
    } else if (m.type === 'input_echo') {
      I.setText(ui.echo, '↩ ' + m.text);
      if (selftest) console.log('SELFTEST echo ' + m.text);
    } else if (m.type === 'ime_reverted') {
      onImeReverted();
    } else if (m.type === 'input_scene') {
      showScene(m.scene);
    } else if (m.type === 'secure_input_refused') {
      // Text that cannot be typed on the host's layout in a secure input scene: nothing of it was typed
      showToast(window.Y2KeyInput.refusedNotice(), REFUSED_NOTICE_MS, 'refused');
      if (selftest) console.log('SELFTEST secure_input_refused shown');
    } else if (m.type === 'text_undelivered') {
      // Committed text was dropped on the host: no text input has the focus there (the helper sends at most one per
      // second; nothing about the text)
      showToast(msg('No text input field is selected on the host, so the text could not be sent'), TOAST_MS, 'undelivered');
      if (selftest) console.log('SELFTEST text_undelivered shown');
    } else if (m.type === 'no_lock') {
      showNoLock(m.reason);
    } else if (m.type === 'input_hold') {
      onInputHold(m.id);
    } else if (m.type === 'input_dropped') {
      showToast(msg('The connection was interrupted. What you typed or clicked meanwhile was not sent'), TOAST_MS, 'dropped');
      if (selftest) console.log('SELFTEST input_dropped shown');
    } else if (m.type === 'terminal_dropped') {
      if (terminal) terminal.dropped();
    } else if (m.type === 'input_blocked') {
      showInputBlocked(m.active === true);
    } else if (m.type === 'no_picture') {
      noPicture = typeof m.reason === 'string' ? m.reason : ''; // shown by updateNoVideo
      if (selftest) console.log('SELFTEST no_picture ' + (noPicture || 'over'));
    } else if (m.type === 'capture_closed') {
      onCaptureClosed(m.reason);
    } else if (m.type === 'idle_warning') {
      showIdleWarning(m);
    } else if (m.type === 'idle_cleared') {
      hideIdleWarning();
      if (selftest) console.log('SELFTEST idle cleared');
    } else if (m.type === 'cursor_mode') {
      onCursorMode(m);
    } else if (m.type === 'cursor_shape') {
      onCursorShape(m);
    } else if (m.type === 'stats') {
      const n = m.video_dropped + m.motion_dropped + m.input_dropped + m.seq_errors;
      I.setText(ui.drop, n === 0 ? msg('none')
        : msg('video {video} / motion {motion} / input {input} / seq {seq}',
          { video: m.video_dropped, motion: m.motion_dropped, input: m.input_dropped, seq: m.seq_errors }));
      ui.drop.className = n === 0 ? '' : 'warn';
    }
  }

  // ---------------- Host cursor (drawn by web/cursor.js) ----------------
  // The Details setting "Draw the host cursor locally" (saved on the device; default on). When it differs from the
  // helper's drawing mode (cursor_mode), ask to switch (set_cursor_mode; does not disconnect). The display changes only
  // with the helper's notice (cursor_mode)

  const CURSOR_KEY = 'y2.cursorLocal';
  let cursorLocal = storedBool(CURSOR_KEY) ?? true;
  curBox.checked = cursorLocal;
  const hostCursor = window.Y2Cursor.create({
    video, overlay: $('host-cursor'),
    log: (s) => { if (selftest) console.log('SELFTEST ' + s); },
  });
  let cursorMode = null;   // { mode, modes } (the helper's notice)
  let cursorAsked = '';    // drawing mode requested on this connection (do not repeat the same request)
  const cursorShapeIds = new Set(); // for the self-test log
  let cursorSeen = { states: 0, host: 0 };

  function wantedCursorMode() { return cursorLocal ? 'client' : 'embedded'; }

  function onCursorMode(m) {
    cursorMode = m && typeof m.mode === 'string' && Array.isArray(m.modes) ? m : null;
    curRow.hidden = !cursorMode;
    if (!cursorMode) { hostCursor.setMode(null); return; }
    hostCursor.setMode(cursorMode.mode);
    const want = wantedCursorMode();
    const canSwitch = cursorMode.modes.includes(want);
    const shown = cursorMode.mode === 'client' ? msg('drawn locally') : msg('drawn into the video');
    const stuck = cursorMode.mode !== want && !canSwitch;
    // the state is shown only while it differs from the setting next to it
    I.setText(stCur, cursorMode.mode === want ? '' : stuck ? msg('{mode} (this host cannot switch)', { mode: shown }) : shown);
    stCur.className = stuck ? 'warn' : '';
    if (selftest) console.log(`SELFTEST cursor_mode ${cursorMode.mode} modes=${cursorMode.modes.join(',')} want=${want}`);
    if (cursorMode.mode !== want && canSwitch && cursorAsked !== want) requestCursorMode(want);
  }

  function requestCursorMode(mode) {
    const c = ch.control;
    if (!c || c.readyState !== 'open') return;
    cursorAsked = mode;
    c.send(JSON.stringify({ type: 'set_cursor_mode', mode }));
    if (selftest) console.log('SELFTEST cursor request ' + mode);
  }

  curBox.addEventListener('change', () => {
    cursorLocal = curBox.checked;
    curBox.blur(); // with the focus left here, Space on a physical keyboard would toggle the checkbox
    try { localStorage.setItem(CURSOR_KEY, cursorLocal ? '1' : '0'); } catch (_) { /* keep working with the in-memory value */ }
    cursorAsked = '';
    if (cursorMode) onCursorMode(cursorMode);
  });

  function onCursorShape(m) {
    if (!m || typeof m.id !== 'number' || typeof m.png !== 'string') return;
    hostCursor.shape(m);
    if (selftest && !cursorShapeIds.has(m.id)) {
      cursorShapeIds.add(m.id);
      console.log(`SELFTEST cursor_shape id=${m.id} size=${m.w}x${m.h} hot=${m.hx},${m.hy} png=${m.png.length}`);
    }
  }

  function onCursorState(s) {
    if (!s || typeof s.id !== 'number' || typeof s.x !== 'number' || typeof s.y !== 'number') return;
    hostCursor.state(s);
    if (s.host && lastPointerType === 'mouse' && s.x >= 0 && s.x <= 1 && s.y >= 0 && s.y <= 1) setImeAnchor(s.x, s.y);
    cursorSeen.states++;
    if (s.host) cursorSeen.host++;
    if (!selftest) return;
    if (cursorSeen.states === 1) console.log(`SELFTEST cursor_state first id=${s.id} known=${cursorShapeIds.has(s.id)}`);
    if (s.host && cursorSeen.host === 1) console.log(`SELFTEST cursor_state host id=${s.id} known=${cursorShapeIds.has(s.id)}`);
    if (!s.host && s.id !== 0 && !cursorSeen.local) {
      cursorSeen.local = true;
      console.log(`SELFTEST cursor_state local id=${s.id} x=${s.x.toFixed(3)} y=${s.y.toFixed(3)}`);
    }
  }

  function resetCursor() {
    hostCursor.reset();
    cursorShapeIds.clear();
    cursorAsked = '';
    cursorMode = null;
    curRow.hidden = true;
  }

  // ---------------- How committed text is entered ----------------
  // ibus: through the input method (default). clipboard: put it on the clipboard and paste it (it overwrites the
  // clipboard, so a warning is always shown). keyevent: direct input (the default on macOS and Windows). Switching is a
  // request to the helper; the display changes only with the helper's notice (text_method)

  const TM_NAMES = { ibus: 'IBus', keyevent: msg('Direct input'), clipboard: msg('Clipboard') };
  let textMethod = null; // { method, methods }

  // The method the button switches to: the clipboard, or from the clipboard the helper's own method
  function otherTextMethod(m) {
    if (m.method !== 'clipboard') return 'clipboard';
    return m.methods.includes('keyevent') ? 'keyevent' : 'ibus';
  }

  function showTextMethod(m) {
    textMethod = m && Array.isArray(m.methods) && TM_NAMES[m.method] ? m : null;
    tmRow.hidden = !textMethod;
    const clip = !!textMethod && textMethod.method === 'clipboard';
    tmWarning.hidden = !clip;
    if (!textMethod) return;
    const other = otherTextMethod(textMethod);
    const canSwitch = textMethod.methods.includes(other);
    const name = TM_NAMES[textMethod.method];
    setStatus(ui.tm, !canSwitch && clip ? msg('{name} (IBus is not available)', { name }) : name, clip ? 'warn' : '');
    tmToggle.disabled = !canSwitch;
    I.setText(tmToggle, canSwitch ? msg('Switch to {name}', { name: TM_NAMES[other] }) : msg('Cannot switch'));
    if (selftest) {
      console.log(`SELFTEST text_method ${textMethod.method} methods=${textMethod.methods.join(',')} ` +
        `button=${tmToggle.disabled ? 'disabled' : 'enabled'} warning=${tmWarning.hidden ? 'hidden' : 'visible'}`);
    }
  }

  function requestTextMethod(method) {
    const c = ch.control;
    if (!c || c.readyState !== 'open') return;
    c.send(JSON.stringify({ type: 'set_text_method', method }));
  }

  // Ask for a new picture (a keyframe, IDR). The gateway thins these out to at most one per 500 ms to the helper
  function requestKeyframe(reason) {
    const c = ch.control;
    if (!c || c.readyState !== 'open') return;
    c.send(JSON.stringify({ type: 'keyframe_request' }));
    if (selftest) console.log('SELFTEST keyframe_request reason=' + reason);
  }

  tmToggle.addEventListener('click', (ev) => {
    ev.stopPropagation();
    tmToggle.blur(); // with the focus left on the button, Space or Enter on a physical keyboard would press it
    if (!textMethod || tmToggle.disabled) return;
    requestTextMethod(otherTextMethod(textMethod));
  });

  // ---------------- Received fps ----------------

  // The status line's short summary after the connection state: frame rate and host OS (the numbers are in the
  // Status tab, opened by pressing the line)
  const stSum = $('st-sum');
  const OS_NAMES = { windows: 'Windows', macos: 'macOS', linux: 'Linux' };
  let sumFps = null;
  function updateSummary() {
    const parts = [];
    if (pc && sumFps !== null) parts.push(Math.round(sumFps) + ' fps');
    if (helperState === 'up' && hostPlatform) parts.push(OS_NAMES[window.Y2SoftKeys.osOf(hostPlatform)]);
    I.setText(stSum, parts.join(' \u00b7 ')); // middle dots between; style.css puts one before it on the same line
  }

  let lastDecoded = null;
  let lastTs = 0;
  setInterval(async () => {
    if (!pc) { I.setText(ui.fps, '– fps'); sumFps = null; updateSummary(); updateNoVideo(null); return; }
    if (videoRejected) return;
    const stats = await pc.getStats();
    let decoded = null;
    stats.forEach((r) => {
      if (r.type === 'inbound-rtp' && r.kind === 'video') {
        const d = r.framesDecoded || 0;
        decoded = d;
        if (lastDecoded !== null && r.timestamp > lastTs) {
          const fps = (d - lastDecoded) * 1000 / (r.timestamp - lastTs);
          I.setText(ui.fps, fps.toFixed(1) + ' fps');
          sumFps = fps;
          updateSummary();
          if (selftest) console.log(`SELFTEST fps=${fps.toFixed(1)} decoded=${d} size=${video.videoWidth}x${video.videoHeight} codec=${codecOf(stats, r)}`);
        }
        lastDecoded = d;
        lastTs = r.timestamp;
      }
    });
    if (pc) {
      showNewPicture(decoded);
      updateNoVideo(decoded);
    }
  }, 1000);

  function codecOf(stats, r) {
    const c = r.codecId && stats.get(r.codecId);
    return c ? c.mimeType : '?';
  }

  // ---------------- input channel (with sequence numbers) ----------------

  let inputDirty = false; // whether input was sent since the last release_all
  let holds = 0; // how many times the gateway held the input (input_hold)
  let zoomHolds = 0; // how many times a zoomed page stopped it, or let it go on (holdForZoom)

  // input_hold: the gateway noticed an interruption (this page may not have) and discards input until it reads this
  // answer. The input channel is ordered, so what was sent before the answer counts as old. Everything starts over as
  // after an interruption noticed here. The answer does not go through sendInput: it has to be sent in every state
  function onInputHold(id) {
    holds++; // a password being sent stops, as its first part is lost
    clip.interrupted(true); // a transfer goes on, but its paste key is left to the user
    clip.interrupted(interrupted);
    inputDirty = true;
    releaseAll('input held');
    // The terminal's channel has an order of its own
    const tc = ch.terminal, resume = () => tc.send(JSON.stringify({ type: 'resume', id }));
    if (tc && tc.readyState === 'open') resume();
    else if (tc && tc.readyState === 'connecting') tc.addEventListener('open', resume, { once: true });
    const c = ch.input;
    if (!c || c.readyState !== 'open') return; // the gateway closes the connection when no answer comes
    c.send(JSON.stringify({ t: 'resume', id, seq: ++inSeq }));
    if (selftest) console.log('SELFTEST input_hold answered id=' + id);
  }

  function sendInput(obj) {
    const zoomed = obj.t !== 'release_all' && heldNow();
    if (interrupted || zoomed) {
      if (zoomed) heldSkipped = true;
      countSent('input', obj.t, false);
      return false;
    }
    // a reading being composed is committed before other input (before this one is numbered, so the order holds)
    if (jaHook) jaHook.beforeInput(obj);
    const c = ch.input;
    if (!c || c.readyState !== 'open') {
      countSent('input', obj.t, false);
      return false;
    }
    obj.seq = ++inSeq; // number only what is actually sent (no gaps)
    if (sugOnInput) sugOnInput(obj);
    c.send(JSON.stringify(obj));
    if ('x' in obj) sentAt = [obj.x, obj.y]; // a button or the wheel: the host moves the pointer there first
    countSent('input', obj.t, true);
    if (obj.t !== 'release_all') inputDirty = true;
    return true;
  }

  // ---------------- Field sent as keystrokes (for passwords; decided 2026-12-15) ----------------
  // Conversion and sending are in web/keyinput.js. Only KEY is sent, never committed text (TEXT). src is
  // 'keyfield.start' for the first key of one submission and 'keyfield' for the rest (the gateway does not write this
  // path even to the -debug log and records only the number of submissions in the audit log; not the number of
  // characters or keys; 2026-12-18). The content is shown neither in the console nor on screen

  let kfBusy = false;
  kf.form.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    if (kfBusy) { kf.input.value = ''; return; }
    if (heldNow()) {
      kf.input.value = '';
      setStatus(kf.status, msg('Not sent: the page is zoomed'), 'bad');
      return;
    }
    kfBusy = true;
    kf.send.disabled = true;
    releaseAll('keyfield'); // release keys still held down (Shift and so on) first
    let r;
    let first = true;
    const holdsBefore = holds, zoomsBefore = zoomHolds;
    const zoomed = () => pageZoomed || zoomHolds !== zoomsBefore;
    try {
      r = await window.Y2KeyInput.submit(kf.input, kf.enter.checked, (k) => {
        // (a Shift held for the next character was released then: going on would type another password)
        if (holds !== holdsBefore || zoomed()) return false;
        const ok = sendInput({ t: 'key', code: k.code, down: k.down, mods: k.mods, src: first ? 'keyfield.start' : 'keyfield' });
        if (ok) first = false;
        return ok;
      });
    } finally {
      kf.input.value = '';
      kfBusy = false;
      kf.send.disabled = false;
    }
    if (r.aborted) releaseAll('keyfield aborted');
    setStatus(kf.status, r.aborted && zoomed() ? msg('The page was zoomed while sending (only part of the input was sent)') : r.text, r.kind);
    if (selftest) console.log('SELFTEST keyfield ' + r.kind);
  });

  // ---------------- Sent counts (for troubleshooting) ----------------

  // Per channel: messages sent, messages not sent because the channel was not open, and the kind of the last input sent
  const sent = { motion: 0, input: 0, motionSkipped: 0, inputSkipped: 0, last: '–', error: '' };
  let sentTimer = 0;

  function resetSent() {
    Object.assign(sent, { motion: 0, input: 0, motionSkipped: 0, inputSkipped: 0, last: '–' }); // keep the exception record
    showSent();
  }

  function countSent(chName, kind, ok) {
    if (ok) {
      sent[chName]++;
      if (chName === 'input') sent.last = kind; // motion is frequent, so it is not counted as "last"
    } else {
      sent[chName + 'Skipped']++;
    }
    if (selftest && ok && chName === 'input') console.log(`SELFTEST sent input ${kind} seq=${inSeq}`);
    if (!sentTimer) sentTimer = setTimeout(() => { sentTimer = 0; showSent(); }, 100);
  }

  function chState(name) {
    const c = ch[name];
    if (!c) return msg('(none)');
    return c.readyState === 'open' ? '' : msg('({state})', { state: c.readyState });
  }

  function showSent() {
    const parts = [
      compose('motion {motion}{motionState} / input {input}{inputState}',
        { motion: sent.motion, motionState: chState('motion'), input: sent.input, inputState: chState('input') }),
      msg('last {kind}', { kind: sent.last }),
    ];
    const skipped = sent.motionSkipped + sent.inputSkipped;
    if (skipped) parts.push(msg('unsent {motion}/{input}', { motion: sent.motionSkipped, input: sent.inputSkipped }));
    if (sent.error) parts.push(msg('exception {error}', { error: sent.error }));
    const vars = {};
    parts.forEach((p, i) => { vars['p' + i] = p; });
    I.setText(ui.sent, compose(parts.map((_, i) => `{p${i}}`).join(' \u00b7 '), vars)); // separated by middle dots
    ui.sent.className = skipped || sent.error ? 'warn' : '';
  }

  function noteError(what, e) {
    sent.error = `${what}: ${(e && e.name) || e}`;
    console.warn('exception in input handling', what, e);
    if (selftest) console.log('SELFTEST error ' + sent.error);
    showSent();
    reportError(what, e);
  }

  // Send the exception's name (NotFoundError and so on) and where it happened to the gateway over the control channel,
  // which logs it (for finding the cause of tap problems). Only alphanumeric names are sent (not the message text).
  // A few reports from before the channel opens are kept
  const ERROR_TOKEN = /^[A-Za-z][A-Za-z0-9]{0,31}$/;
  const pendingErrors = [];

  function reportError(what, e) {
    const name = e && typeof e.name === 'string' && /^[A-Za-z][A-Za-z0-9]{0,47}$/.test(e.name) ? e.name : 'Unknown';
    const where = ERROR_TOKEN.test(what) ? what : 'other';
    const report = { type: 'client_error', where, name };
    const c = ch.control;
    if (c && c.readyState === 'open') c.send(JSON.stringify(report));
    else if (pendingErrors.length < 8) pendingErrors.push(report);
  }

  function flushErrorReports() {
    while (pendingErrors.length && ch.control && ch.control.readyState === 'open') {
      ch.control.send(JSON.stringify(pendingErrors.shift()));
    }
  }
  window.addEventListener('error', (ev) => noteError('script', ev.error || ev.message));
  window.addEventListener('unhandledrejection', (ev) => noteError('promise', ev.reason));

  // Against stuck keys: release everything held down, and send release_all to the gateway and the helper too.
  // Also resets the touch recognizer (touch.js) (keepTouch when called from the recognizer's own reset notice)
  function releaseAll(reason, keepTouch) {
    pressed.clear();
    // The key row's modifiers turn off as well (release_all releases the locked ones on the host)
    if (softMods && softMods.clear()) {
      showModStates();
      if (selftest) console.log('SELFTEST keyrow modifiers cleared reason=' + reason);
    }
    ptr.b = 0;
    activePointer = null;
    if (!keepTouch && touchRec) touchRec.reset();
    if (!keepTouch && padReset) padReset(); // a key held there would go on repeating if its lift never arrives
    ptr.wx = 0;
    ptr.wy = 0;
    if (!inputDirty) return;
    inputDirty = false;
    if (sendInput({ t: 'release_all' }) && selftest) console.log('SELFTEST release_all sent reason=' + reason);
  }

  // ---------------- Pointer ----------------

  const ptr = { x: 0.5, y: 0.5, b: 0, wx: 0, wy: 0, moved: false };

  // Normalized coordinates relative to the video area without the object-fit: contain letterbox
  function normalize(clientX, clientY) {
    const r = video.getBoundingClientRect();
    const vw = video.videoWidth || r.width;
    const vh = video.videoHeight || r.height;
    const scale = Math.min(r.width / vw, r.height / vh);
    const cw = vw * scale, chh = vh * scale;
    const ox = r.left + (r.width - cw) / 2, oy = r.top + (r.height - chh) / 2;
    const clamp = (v) => Math.min(1, Math.max(0, v));
    return [clamp((clientX - ox) / cw), clamp((clientY - oy) / chh)];
  }

  const clamp16 = (v) => Math.max(-32768, Math.min(32767, Math.trunc(v)));

  // Motion is sent at once if MOTION_MIN_MS has passed since the previous send; otherwise the last position is sent at
  // that time (batching per animation frame waits 8 ms on average and up to 17 ms before sending; measured 2026-12-15).
  // To stay under the gateway's limit (motion 240 per second, burst of 1 second), send at most 200 per second.
  // The wheel is batched per requestAnimationFrame (which also picks up any motion not yet sent)
  const MOTION_MIN_MS = 5;
  let lastMotionAt = -Infinity;
  let motionTimer = 0;
  let sentAt = [ptr.x, ptr.y]; // where the host's pointer is; not where a touch in a zoomed page was (holdForZoom)

  function sendMotionNow() {
    if (motionTimer) { clearTimeout(motionTimer); motionTimer = 0; }
    if (!ptr.moved) return;
    ptr.moved = false;
    lastMotionAt = performance.now();
    const c = ch.motion;
    if (c && c.readyState === 'open' && !interrupted && !heldNow()) {
      c.send(JSON.stringify({ x: ptr.x, y: ptr.y }));
      sentAt = [ptr.x, ptr.y];
      countSent('motion', 'motion', true);
    } else {
      countSent('motion', 'motion', false);
    }
  }

  function sendMotionSoon() {
    if (motionTimer) return; // already scheduled (the last position is sent at that time)
    const wait = lastMotionAt + MOTION_MIN_MS - performance.now();
    if (wait <= 0) sendMotionNow();
    else motionTimer = setTimeout(sendMotionNow, wait);
  }

  function flushMotion() {
    if (!motionTimer) sendMotionNow(); // if scheduled, it is sent at that time (to stay under 200 per second)
    const dx = clamp16(ptr.wx), dy = clamp16(ptr.wy);
    if (dx !== 0 || dy !== 0) {
      ptr.wx -= dx; // carry the remainder over to the next frame
      ptr.wy -= dy;
      sendInput({ t: 'wheel', x: ptr.x, y: ptr.y, dx, dy });
    }
  }

  (function loop() {
    requestAnimationFrame(loop); // first: an exception below must not end the loop, or scrolling would stop for good
    flushMotion();
  })();

  function updatePos(ev) {
    [ptr.x, ptr.y] = normalize(ev.clientX, ev.clientY);
  }

  // Button changes are sent at once on the input channel together with the coordinates
  let clickedElsewhere = null; // set with the own keyboard
  let pressedAt = null; // where the left button went down
  function sendButtons(b) {
    if (b === ptr.b) return;
    if (b) autoKbd.tap();
    if (b && clickedElsewhere) clickedElsewhere();
    if (b === 1) pressedAt = { x: ptr.x, y: ptr.y };
    else if (barSelect && pressedAt) { barSelect(!b && Math.hypot(ptr.x - pressedAt.x, ptr.y - pressedAt.y) > 0.01); pressedAt = null; } // a drag
    ptr.b = b;
    sendInput({ t: 'button', x: ptr.x, y: ptr.y, b });
  }

  // Work out the buttons held down. PointerEvent.buttons varies between browsers and input devices (some
  // implementations report 0 on pointerdown for touch or pen), and relying on it would lose presses.
  // So decide from the event type: a touch or pen in contact is the left button; a mouse pointerdown with 0 is
  // completed from button.
  const BUTTON_BITS = [1, 4, 2, 8, 16]; // PointerEvent.button (0 left, 1 middle, 2 right, 3 back, 4 forward) -> buttons bit
  let activePointer = null;             // pointer held down (only one pen is handled; touch is handled by touchRec)
  let heldButtons = 0;                  // of the mouse, down in a zoomed page: no press for the computer, until they are lifted

  function buttonsOf(ev) {
    let b = ev.buttons & 0x1f;
    if (ev.pointerType === 'mouse') {
      if (ev.type === 'pointerdown' && b === 0) b = BUTTON_BITS[ev.button] || 1;
      if (heldNow()) heldButtons = b & ~ptr.b; // (what was down before is released in holdForZoom, if it is a zoom)
      else if (ev.type === 'pointerdown') heldButtons = 0; // the first button: none was down before
      else heldButtons &= b;
      return b & ~heldButtons;
    }
    if (ev.type === 'pointerup' || ev.type === 'pointercancel') return 0;
    return ev.pointerId === activePointer ? (b || 1) : 0;
  }

  // An exception must not stop input from being sent. Its details are shown in the HUD (for troubleshooting on real devices)
  function attempt(what, fn) {
    try {
      fn();
    } catch (e) {
      noteError(what, e);
    }
  }

  video.addEventListener('pointermove', (ev) => {
    if (ev.pointerType === 'touch') {
      for (const e of (ev.getCoalescedEvents ? ev.getCoalescedEvents() : [])) touchRec.move(ev.pointerId, e.clientX, e.clientY);
      touchRec.move(ev.pointerId, ev.clientX, ev.clientY);
      return;
    }
    if (activePointer !== null && ev.pointerType !== 'mouse' && ev.pointerId !== activePointer) return;
    updatePos(ev);
    hostCursor.local(ptr.x, ptr.y, ev.pointerType);
    if (ev.pointerType === 'mouse') { lastPointerType = 'mouse'; setImeAnchor(ptr.x, ptr.y); }
    ptr.moved = true;
    sendButtons(buttonsOf(ev)); // for changes that only arrive with move (mouse buttons, pen buttons and so on)
    sendMotionSoon();
  });
  // Mouse movement is also taken from pointerrawupdate (Chrome; delivered without aligning to animation frames) and sent
  // at once. pointermove is aligned to animation frames, so with it alone sending waits 8-12 ms on average (measured
  // 2026-12-15). Browsers without it (Safari) never fire this event (pointermove sends instead)
  if ('onpointerrawupdate' in window) {
    video.addEventListener('pointerrawupdate', (ev) => {
      if (ev.pointerType !== 'mouse') return;
      updatePos(ev);
      hostCursor.local(ptr.x, ptr.y, 'mouse');
      lastPointerType = 'mouse';
      setImeAnchor(ptr.x, ptr.y);
      ptr.moved = true;
      sendMotionSoon();
    });
  }
  video.addEventListener('pointerdown', (ev) => {
    ev.preventDefault();
    if (selftest) console.log(`SELFTEST pointer ${ev.type} type=${ev.pointerType} id=${ev.pointerId} buttons=${ev.buttons} active=${activePointer}`);
    if (ev.pointerType === 'touch') {
      // Touch goes to the recognizer (turned into clicks, drags, right clicks, scrolling, zoom and so on; web/touch.js)
      attempt('setPointerCapture', () => video.setPointerCapture(ev.pointerId));
      touchRec.down(ev.pointerId, ev.clientX, ev.clientY, ev.isPrimary, ev.timeStamp);
      return;
    }
    if (ev.pointerType !== 'mouse') {
      if (activePointer !== null && ev.pointerId !== activePointer) {
        // isPrimary means no other finger is touching the screen. If a tracked finger is still left, its
        // pointerup/pointercancel was missed (switching apps and so on), so reset tracking and use this finger
        if (!ev.isPrimary) return; // ignore the second and later fingers
        releaseAll('stale pointer');
        if (selftest) console.log('SELFTEST pointer reset reason=stale pointer');
      }
      activePointer = ev.pointerId;
    }
    // Send first (the press arrives even if the following code throws)
    updatePos(ev);
    sendButtons(buttonsOf(ev));
    lastPointerType = ev.pointerType;
    attempt('ime', () => setImeAnchor(ptr.x, ptr.y));
    attempt('hostCursor', () => hostCursor.local(ptr.x, ptr.y, ev.pointerType));
    attempt('setPointerCapture', () => video.setPointerCapture(ev.pointerId));
    // A mouse focuses the input field on press (for the IME of a PC keyboard). Touch and pen do not: the software
    // keyboard would open on every tap and get in the way (checked on an iPhone 2026-12-15).
    // To type text, press the "Keyboard" button. Physical keyboard keys are sent even without the focus (onDocKey)
    if (ev.pointerType === 'mouse') attempt('focus', activateInput);
  });

  // pointerup/pointercancel are taken on window so that a release outside the video is caught even when capture fails
  function onPointerEnd(ev) {
    // A finger on the HUD grip is not a video action (the grip already stops propagation; this is a safety net)
    if (ev.target && ev.target.id === 'hud-grip') return;
    if (selftest) console.log(`SELFTEST pointer ${ev.type} type=${ev.pointerType} id=${ev.pointerId} active=${activePointer} target=${ev.target.id || ev.target.tagName}`);
    if (ev.pointerType === 'touch') {
      if (ev.type === 'pointercancel') touchRec.cancel(ev.pointerId); // cancel coordinates are unreliable
      else touchRec.up(ev.pointerId, ev.clientX, ev.clientY, ev.timeStamp);
      return;
    }
    if (ev.pointerType !== 'mouse') {
      if (ev.pointerId !== activePointer) return;
      activePointer = null;
    }
    if (ev.type === 'pointerup' && ev.target === video) updatePos(ev); // cancel coordinates are unreliable (sometimes 0,0)
    sendButtons(buttonsOf(ev));
  }
  window.addEventListener('pointerup', onPointerEnd);
  window.addEventListener('pointercancel', onPointerEnd);

  // ---------------- Touch actions (output of the web/touch.js recognizer) ----------------

  // Two-finger scroll amount: moving 100 px on the host screen is one notch (120). Same conversion as the mouse wheel (100 browser px)
  const SCROLL_PER_HOST_PX = 1.2;
  // The host touchpad's "natural scrolling" (reported by the helper with scroll_pref). true when not reported
  // (this is touching and moving the screen, so by default the content follows the finger)
  let scrollNatural = true;

  // How many host screen px one CSS px on screen is (including zoom and object-fit scaling)
  function hostPxPerCssPx() {
    const r = video.getBoundingClientRect();
    const vw = video.videoWidth || r.width, vh = video.videoHeight || r.height;
    const shown = Math.min(r.width / vw, r.height / vh) * vw;
    return shown > 0 ? vw / shown : 1;
  }

  function onTouchAction(a) {
    switch (a.t) {
      case 'button':
        [ptr.x, ptr.y] = normalize(a.x, a.y);
        sendButtons(a.b);
        if (a.b) { lastPointerType = 'touch'; setImeAnchor(ptr.x, ptr.y); } // position of the tap or long press
        attempt('hostCursor', () => hostCursor.local(ptr.x, ptr.y, 'touch'));
        if (selftest) console.log(`SELFTEST touch button b=${a.b}`);
        break;
      case 'move':
        [ptr.x, ptr.y] = normalize(a.x, a.y);
        attempt('hostCursor', () => hostCursor.local(ptr.x, ptr.y, 'touch'));
        ptr.moved = true;
        sendMotionSoon();
        break;
      case 'scroll': {
        // Fingers moving up (dy < 0) move the content up with natural scrolling = scroll down (wheel dy > 0)
        const k = hostPxPerCssPx() * SCROLL_PER_HOST_PX * scrollFactor();
        [ptr.x, ptr.y] = normalize(a.x, a.y);
        ptr.wx += a.dx * k;
        ptr.wy += a.dy * k;
        break;
      }
      case 'gesture': // a gesture set to something other than a click
        runGesture(a.action);
        break;
      case 'viewStart':
        viewBase = { ...view };
        break;
      case 'view':
        applyGestureView(a);
        break;
      case 'reset':
        releaseAll(a.reason, true);
        if (selftest) console.log('SELFTEST pointer reset reason=' + a.reason);
        break;
      default:
    }
  }

  touchRec = window.Y2Touch.createRecognizer({ emit: (a) => attempt('touch', () => onTouchAction(a)), pref: gesturePref,
    rest: (set, fn, ms) => window.Y2SoftKeys.pressTimer(set, fn, () => performance.now(), ms) });

  // ---------------- Video zoom (client side only; nothing is sent to the host) ----------------
  // #video gets a transform (translate and scale, origin at the top left). normalize uses getBoundingClientRect, so the
  // coordinate conversion includes zoom and pan (normalized coordinates relative to the transformed rectangle)
  const ZOOM_MAX = 5;
  const view = { s: 1, tx: 0, ty: 0 };
  let viewBase = { ...view };

  function clampView() {
    const W = video.clientWidth, H = video.clientHeight;
    view.s = Math.min(ZOOM_MAX, Math.max(1, view.s));
    // Limit the pan so that the area outside the zoomed video (nothing) never shows
    view.tx = Math.min(0, Math.max(W - W * view.s, view.tx));
    view.ty = Math.min(0, Math.max(H - H * view.s, view.ty));
  }

  function applyView() {
    clampView();
    video.style.transform = view.s === 1 ? '' : `translate(${view.tx}px, ${view.ty}px) scale(${view.s})`;
    zoomBtn.hidden = view.s === 1;
    I.setText(zoomBtn, msg('Fit ({percent}%)', { percent: Math.round(view.s * 100) }));
    hostCursor.relayout(); // zoom changes the displayed size and position
    queueImePlace();
    if (selftest) console.log(`SELFTEST zoom s=${view.s.toFixed(3)} tx=${view.tx.toFixed(1)} ty=${view.ty.toFixed(1)}`);
  }

  // Pinch: the video point under the fingers' center at the start stays under the current center (moving the center pans too)
  function applyGestureView(a) {
    const s = Math.min(ZOOM_MAX, Math.max(1, viewBase.s * a.ratio));
    const px = (a.cx0 - viewBase.tx) / viewBase.s, py = (a.cy0 - viewBase.ty) / viewBase.s;
    view.s = s;
    view.tx = a.cx0 + a.dx - px * s;
    view.ty = a.cy0 + a.dy - py * s;
    applyView();
  }

  zoomBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    zoomBtn.blur();
    Object.assign(view, { s: 1, tx: 0, ty: 0 });
    applyView();
  });
  window.addEventListener('resize', () => { if (view.s !== 1) applyView(); });
  // Stop Safari on iOS from zooming the whole page (gestures). The video zoom is handled above
  for (const t of ['gesturestart', 'gesturechange', 'gestureend']) {
    document.addEventListener(t, (ev) => ev.preventDefault(), { passive: false });
  }
  // If the page is zoomed all the same (Safari did it for three fingers with one of them in the panel), nobody could undo
  // it, because the page takes the pinch too. So a button is shown in the visible part. It opens the page anew, and the
  // connection starts again. Nothing gentler helped in Safari: not limits in the viewport meta element, not the focus in a
  // field with large text. After a reload() the page is zoomed again
  const pageFit = $('page-fit');
  let fitAsked = 0, fitTimer = 0; // when it was pressed once although a terminal would end with the page
  const fitPlace = () => window.Y2Layout.pageFitPlace(window.visualViewport, document.documentElement.clientWidth, pageFit.hidden);
  function showPageFit() {
    const p = fitPlace();
    const ends = !!(terminal && terminal.ends()); // (without tmux on the host)
    if (!p || !ends) fitAsked = 0;
    pageFit.hidden = !p;
    if (p) pageFit.style.transform = `translate(${p.left}px, ${p.top}px) scale(${p.scale})`;
    $('page-fit-note').hidden = !ends || !!fitAsked;
    $('page-fit-sure').hidden = !fitAsked;
    holdForZoom(!!p);
  }
  let fitQueued = false;
  function showPageFitSoon() {
    if (fitQueued) return;
    fitQueued = true;
    requestAnimationFrame(() => { fitQueued = false; showPageFit(); });
  }
  // In Safari a tap in a zoomed page is not where the finger is: the pointer came out to the left and above it. So while the
  // page is zoomed, neither the pointer nor the keys reach the computer (sendInput, sendMotionNow) or the terminal.
  // heldNow looks at the zoom itself: the browser may tell about it only later (resize, scroll). It only stops the input.
  // The rest is for the next frame (holdForZoom), not for the middle of whatever sends the input; and while the device is
  // turned, the two widths may change one after the other, which is no zoom
  let heldSkipped = false; // something was not sent, maybe the end of a press
  function heldNow() {
    if (!pageZoomed && !fitPlace()) return false;
    pageZoomed = true;
    showPageFitSoon(); // while it is zoomed too: should the browser not tell about the end, the next input finds it
    return true;
  }
  // holdForZoom: what is held down is released. At the start of the page nothing was sent yet, and there is nothing to release.
  // heldHook (set below, once the parts that it uses are there): a paste that is under way leaves its key to the user, and
  // a reading composed meanwhile is dropped, so that nothing of it arrives later
  let zoomHeld = false, heldHook = null;
  function holdForZoom(on) {
    pageZoomed = on;
    const skipped = heldSkipped;
    heldSkipped = false;
    if (on === zoomHeld) {
      if (!on && heldHook) heldHook(null); // it was no zoom
      if (!on && skipped) {
        zoomHolds++;
        releaseAll('page zoom');
        if (sugOnInput) sugOnInput({}); // a key of the word may be missing
      }
      return;
    }
    zoomHeld = on;
    zoomHolds++;
    clearTimeout(motionTimer); // a position from the zoomed page is the wrong one
    motionTimer = 0;
    ptr.moved = false;
    heldButtons |= ptr.b;
    if (!on) { // the next click of the trackpad is where the pointer was left
      [ptr.x, ptr.y] = sentAt;
      attempt('hostCursor', () => hostCursor.local(ptr.x, ptr.y, lastPointerType));
    }
    if (inputDirty || !on) releaseAll('page zoom');
    if (heldHook) heldHook(on);
    if (selftest) console.log('SELFTEST page zoom input ' + (on ? 'held' : 'goes on'));
  }
  // The button comes up by itself, maybe under a finger that types: it takes a second press, for a while, to end a
  // terminal. That is at least a second later: whoever goes on typing there has to read it first
  function fitSure() {
    if (!(terminal && terminal.ends())) return true;
    const now = performance.now();
    if (fitAsked) return now - fitAsked >= 1000;
    fitAsked = now;
    clearTimeout(fitTimer);
    fitTimer = setTimeout(() => { fitAsked = 0; showPageFit(); }, 5000);
    showPageFit();
    return false;
  }
  if (window.visualViewport) {
    const later = () => { heldNow(); showPageFitSoon(); };
    for (const t of ['resize', 'scroll']) window.visualViewport.addEventListener(t, later);
    for (const t of ['resize', 'pageshow']) window.addEventListener(t, later);
    showPageFit(); // after a reload() the page is zoomed from the start
  }
  for (const t of ['pointerdown', 'mousedown']) pageFit.addEventListener(t, (ev) => { ev.preventDefault(); ev.stopPropagation(); }); // the focus stays
  pageFit.addEventListener('click', (ev) => {
    ev.stopPropagation();
    if (!fitSure()) return;
    const u = new URL(window.location.href);
    u.hash = ''; // with it, the page would not be loaded
    window.location.replace(u.href);
  });
  video.addEventListener('contextmenu', (ev) => ev.preventDefault());
  video.addEventListener('wheel', (ev) => {
    ev.preventDefault();
    const unit = ev.deltaMode === 1 ? 40 : (ev.deltaMode === 2 ? 800 : 1);
    // 100 px is about one notch (120)
    ptr.wx += ev.deltaX * unit * 1.2;
    ptr.wy += ev.deltaY * unit * 1.2;
    updatePos(ev);
  }, { passive: false });

  // ---------------- HUD placement and opening Details ----------------
  // Normally only the bar (connection status and the most used buttons). "Details" opens all items (the open/closed state
  // is saved on the device). The place depends on whether the space around the video (object-fit: contain) fits the HUD:
  //   below: when there is space above and below the video (portrait and so on). The HUD goes at the bottom and the
  //          bottom of #stage moves up by the HUD's height (the video width is set by the screen width, so the video
  //          does not get smaller). If Details do not fit, only Details float over the video
  //   side: when there is space left and right of the video (landscape and so on). The HUD goes down the right edge and
  //         the right edge of #stage moves left by the HUD's width
  //   overlay: when neither fits. The bar (and open Details) go over the top right of the video
  // Taps on the area the HUD covers go to the HUD; everything else goes to the video (the host)
  const stage = $('stage');
  const hud = $('hud');
  const hudBar = $('hud-bar');
  const hudWarn = $('hud-warn'), hudStatus = $('hud-status');
  const hudDetails = $('hud-details');
  const moreBtn = $('hud-more');
  const HUD_KEY = 'y2-remote.hud.details';
  let hudState = '';
  // Key row (web/softkeys.js; built and handled in "Key row" below). Declared here because layoutHud places it
  const keyrow = $('keyrow');
  const keyrowBox = $('keyrow-on');
  const KEYROW_KEY = 'y2.keyrow';
  let keyrowOn = false;   // "Key row: also without the keyboard" (saved on the device)
  let softMods = null;    // modifier state machine of the current row (Y2SoftKeys.createMods)
  let keyrowReady = false; // the "Key row" section below has run (buildKeyrow can be called)
  // Notebook layout (Duo stage 2; built and handled in "Notebook layout" below). Declared here because layoutHud uses it
  const nbEl = $('nb');
  let nbReady = false;  // the "Notebook layout" section has run
  let nbOn = false;     // the HUD switch (saved on the device)
  let nbRatio = 0.55;   // the video's share of the height with the switch
  let nbActive = null;  // the split in use ({ top, bottom, source }) or null
  const sugEl = $('nb-sug'); // the strip of word suggestions (E1; "Word suggestions" below)
  let sugOnInput = null;    // set there: told of every input sent (anything not from the own keyboard ends the word)
  let jaHook = null;        // the Japanese input (J1; "Japanese input" below), once it is set up
  let barRefresh = null;    // redraws the touch bar ("Touch bar" below)
  let barDead = () => false; // set there: other things have just come into the strip, a tap is not meant for them
  let barApps = false;      // the buttons that switch between programs: not with helper-trust = low (copy_by_tap tells), nor before it is known
  let barSelect = null;     // told whether something was probably just selected on the host
  let sugRefresh = null;    // set there: redraws the strip (the layout, the scene or the modifiers changed)

  function savedDetailsOpen() {
    try { return localStorage.getItem(HUD_KEY) === '1'; } catch (_) { return false; }
  }

  // ---- Tabs of the panel (one shown at a time; the last one is saved on the device) ----
  const TAB_KEY = 'y2-remote.hud.tab';
  const TABS = ['status', 'input', 'transfer', 'settings'];
  const tabBtns = {}, tabPanels = {};
  for (const t of TABS) { tabBtns[t] = $('tab-btn-' + t); tabPanels[t] = $('tab-' + t); }
  const clipOpen = $('clip-open');
  const clipRowEl = $('clip-row');
  let hudTab = 'status'; // the tab shown
  let wantTab = 'status'; // the tab chosen last (saved); shown when it can be (Transfer only with clipboard sharing)
  try { const t = localStorage.getItem(TAB_KEY); if (TABS.includes(t)) wantTab = t; } catch (_) { /* first tab */ }

  // A tab can be shown when its button is (Transfer: once clipboard sharing is on)
  function tabUsable(t) { return !tabBtns[t].hidden; }

  function showTab(t, save) {
    $('tab-gestures').hidden = true; // it stands in for the Settings tab ("Gesture settings" below)
    $('tab-buttons').hidden = true; // so does this one ("Shortcut buttons" below)
    $('tab-keymap').hidden = true;  // and this one ("Special keys" below)
    if (save) wantTab = t;
    if (!tabUsable(t)) t = 'status';
    hudTab = t;
    for (const k of TABS) {
      const on = k === t;
      tabPanels[k].hidden = !on;
      tabBtns[k].setAttribute('aria-selected', String(on));
      tabBtns[k].tabIndex = on ? 0 : -1;
    }
    clipOpen.setAttribute('aria-expanded', String(!hudDetails.hidden && t === 'transfer'));
    if (save) {
      try { localStorage.setItem(TAB_KEY, t); } catch (_) { /* kept in memory only */ }
    }
    if (selftest) console.log(`SELFTEST hud tab=${t}${save ? ' saved' : ''}`);
    queueLayout();
  }

  // Transfer appears with clipboard sharing (the clipboard row is shown once the server policy came)
  function syncTabs() {
    const clip = !clipRowEl.hidden;
    if (tabBtns.transfer.hidden === clip) {
      tabBtns.transfer.hidden = !clip;
      clipOpen.hidden = !clip;
      showTab(wantTab, false); // back to Status without sharing; to Transfer when it was the last one chosen
    }
  }

  // Opens the panel on tab t, or closes it when it is already open on t (the status line, "Clipboard")
  function toggleTab(t) {
    if (!hudDetails.hidden && hudTab === t) {
      setDetailsOpen(false, true);
      return;
    }
    showTab(t, true);
    if (hudDetails.hidden) setDetailsOpen(true, true);
  }

  // Like the "…" button, the tabs, the status line and "Clipboard" do not move the focus when pressed (the software
  // keyboard stays open)
  for (const el of [...Object.values(tabBtns), $('st-line'), clipOpen]) {
    for (const t of ['pointerdown', 'mousedown']) el.addEventListener(t, (ev) => ev.preventDefault());
  }
  for (const t of TABS) {
    tabBtns[t].addEventListener('click', (ev) => { ev.stopPropagation(); showTab(t, true); tabBtns[t].blur(); });
  }
  // Arrow keys move between the tabs (the tab list pattern)
  $('hud-tabs').addEventListener('keydown', (ev) => {
    if (ev.key !== 'ArrowLeft' && ev.key !== 'ArrowRight') return;
    const shown = TABS.filter(tabUsable);
    const i = shown.indexOf(hudTab);
    const t = shown[(i + (ev.key === 'ArrowRight' ? 1 : shown.length - 1)) % shown.length];
    showTab(t, true);
    tabBtns[t].focus();
    ev.preventDefault();
    ev.stopPropagation();
  });
  // A row cut off with "…" (the host's capabilities, the input hint and so on) shows its whole text when pressed: it
  // wraps until pressed again or another row is pressed (one row at a time, so that the tab still fits)
  for (const panel of Object.values(tabPanels)) {
    panel.addEventListener('click', (ev) => {
      if (ev.target.closest('button, input, select, label, a, form')) return;
      const row = ev.target.closest('.tab > div');
      if (!row || row.parentNode !== panel || row.classList.contains('clip') || row.classList.contains('acts')) return;
      const open = row.classList.contains('open');
      if (!open && row.scrollWidth <= row.clientWidth + 1) return; // not cut off
      for (const r of panel.querySelectorAll(':scope > div.open')) r.classList.remove('open');
      row.classList.toggle('open', !open);
      if (selftest) console.log(`SELFTEST hud row ${open ? 'closed' : 'opened'}`);
      queueLayout();
    });
  }
  $('st-line').addEventListener('click', (ev) => { ev.stopPropagation(); toggleTab('status'); $('st-line').blur(); });
  clipOpen.addEventListener('click', (ev) => { ev.stopPropagation(); toggleTab('transfer'); clipOpen.blur(); });

  function setDetailsOpen(open, save) {
    hudDetails.hidden = !open;
    moreBtn.setAttribute('aria-expanded', String(open));
    clipOpen.setAttribute('aria-expanded', String(open && hudTab === 'transfer'));
    // The label does not change (so the bar width does not change). The button color (aria-expanded) shows it is open
    let saved = '';
    if (save) {
      try {
        localStorage.setItem(HUD_KEY, open ? '1' : '0');
        saved = ' saved=' + localStorage.getItem(HUD_KEY);
      } catch (_) {
        saved = ' saved=failed'; // cannot be saved in private browsing and the like (opening and closing still works)
      }
    }
    if (selftest) console.log(`SELFTEST hud details=${open ? 'open' : 'closed'}${save ? saved : ' (restored)'}`);
    layoutHud();
    markMore();
  }

  function videoAspect() {
    return video.videoWidth && video.videoHeight ? video.videoWidth / video.videoHeight : 16 / 9;
  }

  // ---- Position chosen by the user (dragging the grip) ----
  // Kept per orientation as "fraction of the movable range" (fx, fy: 0 to 1). Being fractions, the position stays inside
  // the screen when the screen size or the HUD size (Details open or closed) changes (0 and 1 stay snapped to the edge).
  // Saved in the device storage (localStorage). If reading or writing fails, the in-memory value is used while the page is open
  const POS_KEY = 'y2-remote.hud.pos.';
  const SNAP_PX = 16; // closer to an edge than this snaps to the edge
  const hudGrip = $('hud-grip');
  const hudReset = $('hud-reset');
  const hudPos = {}; // orientation -> {fx, fy} (null is automatic placement)

  function hudOrient() { return window.innerWidth > window.innerHeight ? 'landscape' : 'portrait'; }
  function clamp01(v) { return Math.min(1, Math.max(0, v)); }

  function loadHudPos(o) {
    if (o in hudPos) return hudPos[o];
    let p = null;
    try {
      const v = JSON.parse(localStorage.getItem(POS_KEY + o) || 'null');
      if (v && Number.isFinite(v.fx) && Number.isFinite(v.fy)) p = { fx: clamp01(v.fx), fy: clamp01(v.fy) };
    } catch (_) { /* unreadable: automatic placement */ }
    hudPos[o] = p;
    return p;
  }

  function saveHudPos(o) {
    try {
      if (hudPos[o]) localStorage.setItem(POS_KEY + o, JSON.stringify(hudPos[o]));
      else localStorage.removeItem(POS_KEY + o);
      return 'ok';
    } catch (_) {
      return 'failed'; // private browsing and the like. The position is kept in memory
    }
  }

  // The range of the top-left corner, from where the HUD can go (the screen minus the safe areas) and the HUD's current size
  function hudBounds() {
    const cs = getComputedStyle(document.documentElement);
    const sa = (n) => parseFloat(cs.getPropertyValue('--y2-sa-' + n)) || 0;
    const w = hud.offsetWidth, h = hud.offsetHeight;
    const x0 = sa('left'), y0 = sa('top');
    const x1 = Math.max(x0, window.innerWidth - sa('right') - w), y1 = Math.max(y0, window.innerHeight - sa('bottom') - h);
    return { x0, y0, x1, y1 };
  }

  // F1: whether the software keyboard is open (input field focused and the visible area clearly shorter; web/layout.js)
  // The visible area. Self-test only: __y2SelftestKeyboard replaces it with a shorter one, as an iOS keyboard does
  // (headless Chrome has no software keyboard)
  let fakeViewport = null;
  function visibleArea() { return fakeViewport || window.visualViewport; }

  function keyboardOpen() {
    return window.Y2Layout.keyboardOpen(document.activeElement === sink, window.innerHeight, visibleArea());
  }

  // Where the key row goes: right above the software keyboard (outside the HUD) while it is open; under the HUD bar
  // when "also without the keyboard" is on; hidden while the key-input field has the focus
  function placeKeyrow(kb) {
    // In the notebook layout the own keyboard has every key of the row
    const show = !!softMods && document.activeElement !== kf.input && (kb || (keyrowOn && !nbActive));
    if (kb) {
      if (keyrow.parentNode !== document.body) document.body.appendChild(keyrow);
      keyrow.classList.add('docked');
    } else {
      if (keyrow.previousElementSibling !== hudBar) hudBar.after(keyrow);
      keyrow.classList.remove('docked');
      for (const p of ['left', 'top', 'width']) keyrow.style[p] = '';
    }
    keyrow.hidden = !show;
  }

  // F1 layout: the video, the HUD bar and the key row inside the visible area (window.visualViewport)
  function layoutKeyboard() {
    const open = !hudDetails.hidden;
    hud.dataset.layout = 'kbd';
    hud.classList.toggle('details-float', open); // Details float above the bar (they do not count in its height)
    hud.style.maxHeight = '';
    hudDetails.style.maxHeight = '';
    const rowH = keyrow.hidden ? 0 : keyrow.offsetHeight;
    const p = window.Y2Layout.keyboardLayout(visibleArea(), rowH, hud.offsetHeight);
    stage.style.left = p.stage.left + 'px';
    stage.style.top = p.stage.top + 'px';
    stage.style.width = p.stage.width + 'px';
    stage.style.height = p.stage.height + 'px';
    stage.style.right = 'auto';
    stage.style.bottom = 'auto';
    hud.style.left = p.bar.left + 'px';
    hud.style.top = p.bar.top + 'px';
    hud.style.width = p.bar.width + 'px';
    hud.style.maxHeight = p.bar.height + 'px';
    hudDetails.style.maxHeight = p.stage.height + 'px';
    if (!keyrow.hidden) {
      keyrow.style.left = p.row.left + 'px';
      keyrow.style.top = p.row.top + 'px';
      keyrow.style.width = p.row.width + 'px';
    }
    const state = `layout=kbd details=${open ? 'open' : 'closed'} stage=${p.stage.width}x${p.stage.height}+${p.stage.top} row=${p.row.height}`;
    if (state !== hudState) {
      hudState = state;
      if (view.s !== 1) applyView();
      if (selftest) console.log('SELFTEST hud ' + state);
    }
  }

  // Undo what layoutKeyboard set (the other layouts use only bottom and right of #stage and left and top of the HUD)
  function leaveKeyboardLayout() {
    for (const p of ['left', 'top', 'width', 'height', 'right', 'bottom']) stage.style[p] = '';
    hud.style.width = '';
    hud.style.maxHeight = '';
    hudDetails.style.maxHeight = '';
  }

  // Places the HUD. That measures the panel without its limits, or takes it away for a moment, and with it goes how far it
  // was scrolled: put back here, unless another tab is shown now, which starts at its top
  let hudLaidTab = null; // the tab shown the last time
  function layoutHud() {
    const tops = [hud, hudDetails].map((e) => e.scrollTop);
    placeHud();
    const tab = hudDetails.hidden ? null : hudDetails.querySelector('.tab:not([hidden])');
    if (tab !== hudLaidTab) tops.fill(0);
    hudLaidTab = tab;
    holdBar();
    [hud, hudDetails].forEach((e, i) => { if (e.scrollTop !== tops[i]) e.scrollTop = tops[i]; });
  }

  // The bar and, in it, the warning and the status line below it stay at the top of the HUD while it scrolls (style.css).
  // Where these two would leave less than one row of buttons, the status line goes up behind the warning, and the warning
  // only where less than 24 px would be left (a button can still be pressed there). Where the bar
  // would leave less than a few rows of the panel, it goes up as far as needed, but does not take these two with it
  function holdBar() {
    // Lets the end of e come to lie at most at this height of the HUD. top counts from inside the HUD's padding
    const hold = (e, end) => {
      const top = end - e.offsetHeight - 6 + 'px';
      if (e.style.top !== top) e.style.top = top;
      return end;
    };
    const h = hud.clientHeight, warnH = hudWarn.offsetHeight;
    hold(hudWarn, Math.min(warnH, h - 24));
    const notes = hold(hudStatus, Math.min(warnH + hudStatus.offsetHeight, Math.max(warnH, h - 34), h - 24));
    const bar = hold(hudBar, Math.min(hudBar.offsetHeight, Math.max(notes, h - 124)));
    // What gets the focus must not come to lie under them
    const pad = Math.max(0, /^(free|overlay)$/.test(hud.dataset.layout) ? bar : notes) + 'px';
    if (hud.style.scrollPaddingTop !== pad) hud.style.scrollPaddingTop = pad;
  }

  function placeHud() {
    const kb = keyboardOpen();
    // The notebook layout (split screen) unless the iOS keyboard is open (it is switched to from the own keyboard;
    // then F1 applies until it closes)
    const split = !kb && nbReady ? notebookSplit() : null;
    if (nbReady) showNotebook(split);
    placeKeyrow(kb);
    if (kb) {
      layoutKeyboard();
      return;
    }
    if (split) {
      layoutNotebook(split);
      return;
    }
    if (hud.dataset.layout === 'kbd' || hud.dataset.layout === 'notebook') leaveKeyboardLayout();
    const W = window.innerWidth, H = window.innerHeight, a = videoAspect();
    const open = !hudDetails.hidden;
    const pos = loadHudPos(hudOrient());
    hudReset.disabled = !loadHudPos('portrait') && !loadHudPos('landscape');
    if (pos) {
      // Put it where it was moved. The video uses the whole screen and the HUD overlaps it (taps on the overlap go to the HUD)
      hud.classList.remove('details-float');
      hud.dataset.layout = 'free';
      stage.style.bottom = '';
      stage.style.right = '';
      const b = hudBounds();
      const left = Math.round(b.x0 + (b.x1 - b.x0) * pos.fx), top = Math.round(b.y0 + (b.y1 - b.y0) * pos.fy);
      hud.style.left = left + 'px';
      hud.style.top = top + 'px';
      const state = `layout=free pos=${left},${top} size=${hud.offsetWidth}x${hud.offsetHeight} details=${open ? 'open' : 'closed'} stage=${W}x${H}`;
      if (state !== hudState) {
        const stageChanged = !hudState.startsWith('layout=free ') || !hudState.endsWith(`stage=${W}x${H}`);
        hudState = state;
        if (stageChanged && view.s !== 1) applyView();
        if (selftest && !hudDragging) console.log('SELFTEST hud ' + state);
      }
      return;
    }
    hud.style.left = '';
    hud.style.top = '';
    // Measure the HUD for each placement (with Details, and the bar only)
    hud.classList.remove('details-float');
    hud.dataset.layout = 'below';
    const fullH = hud.offsetHeight;
    hudDetails.hidden = true;
    const barH = hud.offsetHeight;
    hud.dataset.layout = 'side';
    const colW = hud.offsetWidth;
    hudDetails.hidden = !open;

    let mode = 'overlay', float = false, bottom = 0, right = 0;
    if (W / a + fullH <= H) {
      mode = 'below'; bottom = fullH;
    } else if (W / a + barH <= H) {
      mode = 'below'; bottom = barH; float = open;
    } else if (H * a + colW <= W) {
      mode = 'side'; right = colW; float = open;
    }
    hud.dataset.layout = mode;
    hud.classList.toggle('details-float', float);
    stage.style.bottom = bottom ? bottom + 'px' : '';
    stage.style.right = right ? right + 'px' : '';
    const state = `layout=${mode} details=${open ? 'open' : 'closed'}${float ? ' float' : ''} stage=${W - right}x${H - bottom}`;
    if (state !== hudState) {
      hudState = state;
      if (view.s !== 1) applyView(); // the video area changed, so limit the zoom pan again
      if (selftest) console.log('SELFTEST hud ' + state);
    }
  }

  // "More below" hint. The HUD (or the floating Details) scrolls when it does not fit, and iOS shows no scroll bar, so
  // a cut-off panel looked complete (the clipboard's "To this device" row below the edge was missed on a phone held
  // sideways). The class only draws an inset shadow at the bottom edge, so it does not change the size of anything
  function markMore() {
    for (const el of [hud, hudDetails]) {
      el.classList.toggle('more-below', el.scrollHeight - el.scrollTop - el.clientHeight > 4);
    }
  }
  hud.addEventListener('scroll', markMore, { passive: true });
  hudDetails.addEventListener('scroll', markMore, { passive: true });

  // Re-place the HUD when its content (connection status text, warnings and so on) changes size (batched to the next frame)
  let layoutQueued = false;
  function queueLayout() {
    if (layoutQueued) return;
    layoutQueued = true;
    requestAnimationFrame(() => {
      layoutQueued = false;
      syncTabs();
      layoutHud();
      placeToast(); // the keyboard opened or closed, the HUD moved
      placeAsk(null);
      markMore();
      queueImePlace(); // when the HUD moves or resizes, move the input field to a place that does not overlap it
    });
  }
  if (window.ResizeObserver) {
    const ro = new ResizeObserver(queueLayout);
    ro.observe(hudBar);
    ro.observe(hudDetails);
    // The rows too: when the panel floats, its box keeps its maximum height while a row appears inside (the clipboard
    // row after the server policy), and only the rows' sizes change
    for (const panel of Object.values(tabPanels)) {
      ro.observe(panel);
      for (const row of panel.children) ro.observe(row);
    }
    ro.observe(keyrow);
  }
  showTab(wantTab, false);
  // F1: the software keyboard opening or closing changes the visual viewport (and the focus of the input field); the
  // key row also hides while the key-input field has the focus
  if (window.visualViewport) {
    window.visualViewport.addEventListener('resize', queueLayout);
    window.visualViewport.addEventListener('scroll', queueLayout);
  }
  for (const el of [sink, kf.input]) {
    el.addEventListener('focus', queueLayout);
    el.addEventListener('blur', queueLayout);
  }
  window.addEventListener('resize', queueLayout);
  window.addEventListener('orientationchange', queueLayout);
  video.addEventListener('loadedmetadata', queueLayout);
  video.addEventListener('resize', queueLayout); // the video resolution changed
  // When the displayed video size changes (HUD placement, window, resolution), rebuild the cursor at the new size
  if (window.ResizeObserver) new ResizeObserver(() => hostCursor.relayout()).observe(video);
  video.addEventListener('resize', () => hostCursor.relayout());

  // ---- Dragging the grip ----
  // A finger (or mouse or pen) on the grip goes neither to the video touch recognizer nor to the host: the grip is
  // outside #video, so no video pointer events fire, and pointerup/pointercancel stop propagating here (they do not
  // reach onPointerEnd on window; if they did, the grip's are ignored)
  let hudDragging = false;
  let drag = null; // {id, dx, dy}: the dragging finger and the offset from the finger to the HUD's top left

  function moveHudTo(x, y) {
    const o = hudOrient(), b = hudBounds();
    let left = Math.min(b.x1, Math.max(b.x0, x)), top = Math.min(b.y1, Math.max(b.y0, y));
    if (left - b.x0 < SNAP_PX) left = b.x0; else if (b.x1 - left < SNAP_PX) left = b.x1;
    if (top - b.y0 < SNAP_PX) top = b.y0; else if (b.y1 - top < SNAP_PX) top = b.y1;
    hudPos[o] = {
      fx: b.x1 > b.x0 ? (left - b.x0) / (b.x1 - b.x0) : 0,
      fy: b.y1 > b.y0 ? (top - b.y0) / (b.y1 - b.y0) : 0,
    };
    layoutHud();
  }

  hudGrip.addEventListener('pointerdown', (ev) => {
    ev.preventDefault(); // do not move the focus (keep the software keyboard open) or start a selection
    ev.stopPropagation();
    if (drag) return; // ignore a second finger
    // while the software keyboard is open the bar stays above it (F1); in the notebook layout, above the own keyboard
    if (hud.dataset.layout === 'kbd' || hud.dataset.layout === 'notebook') return;
    const r = hud.getBoundingClientRect();
    // Start moving only after the finger moved DRAG_START_PX or more (just touching the grip keeps automatic placement)
    drag = { id: ev.pointerId, x0: ev.clientX, y0: ev.clientY, dx: ev.clientX - r.left, dy: ev.clientY - r.top, moving: false };
    hud.classList.add('dragging');
    attempt('setPointerCapture', () => hudGrip.setPointerCapture(ev.pointerId));
    if (selftest) console.log(`SELFTEST hud grip down type=${ev.pointerType}`);
  });
  const DRAG_START_PX = 4;
  function dragTo(ev) {
    if (!drag.moving) {
      if (Math.hypot(ev.clientX - drag.x0, ev.clientY - drag.y0) < DRAG_START_PX) return;
      drag.moving = true;
      hudDragging = true;
      if (selftest) console.log('SELFTEST hud drag start');
    }
    moveHudTo(ev.clientX - drag.dx, ev.clientY - drag.dy);
    queueImePlace();
  }
  hudGrip.addEventListener('pointermove', (ev) => {
    ev.stopPropagation();
    if (!drag || ev.pointerId !== drag.id) return;
    ev.preventDefault();
    dragTo(ev);
  });
  function endHudDrag(ev) {
    ev.stopPropagation();
    if (!drag || ev.pointerId !== drag.id) return;
    if (ev.type === 'pointerup') dragTo(ev);
    const moved = drag.moving;
    drag = null;
    hudDragging = false;
    hud.classList.remove('dragging');
    if (!moved) return;
    const o = hudOrient(), saved = saveHudPos(o);
    hudState = ''; // log the final position again
    layoutHud();
    if (selftest) console.log(`SELFTEST hud drag end orient=${o} saved=${saved}`);
  }
  hudGrip.addEventListener('pointerup', endHudDrag);
  hudGrip.addEventListener('pointercancel', endHudDrag);
  hudGrip.addEventListener('lostpointercapture', (ev) => { if (drag && ev.pointerId === drag.id) endHudDrag(ev); });

  // "Reset HUD position": clear the saved positions of both orientations and return to automatic placement
  for (const t of ['pointerdown', 'mousedown']) hudReset.addEventListener(t, (ev) => ev.preventDefault());
  hudReset.addEventListener('click', (ev) => {
    ev.stopPropagation();
    hudReset.blur();
    const res = [];
    for (const o of ['portrait', 'landscape']) {
      hudPos[o] = null;
      res.push(`${o}=${saveHudPos(o)}`);
    }
    layoutHud();
    if (selftest) console.log(`SELFTEST hud pos reset ${res.join(' ')}`);
  });

  // The "Details" button: do not move the focus when pressed (keep the software keyboard open)
  for (const t of ['pointerdown', 'mousedown']) moreBtn.addEventListener(t, (ev) => ev.preventDefault());
  moreBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    moreBtn.blur();
    setDetailsOpen(hudDetails.hidden, true);
  });
  setDetailsOpen(savedDetailsOpen(), false);

  // ---------------- Keyboard and text ----------------

  const CODE_RE = /^[A-Z][A-Za-z0-9]{0,31}$/;
  const pressed = new Set();
  const TEXT_MAX = 1024; // limit in UTF-8 bytes (IPC v1)

  function mods(ev) {
    return (ev.shiftKey ? 1 : 0) | (ev.ctrlKey ? 2 : 0) | (ev.altKey ? 4 : 0) |
      (ev.metaKey ? 8 : 0) | (ev.getModifierState && ev.getModifierState('CapsLock') ? 16 : 0);
  }

  // src is the event the input came from (keydown, beforeinput.insertText, compositionend and so on).
  // It is logged only with the gateway's -debug (for troubleshooting the text input paths; it is not carried over IPC)
  function sendKey(code, down, m, src) {
    if (!sendInput({ t: 'key', code, down, mods: m, src })) return false;
    if (down) pressed.add(code); else pressed.delete(code);
    return true;
  }

  // Control characters other than newline and tab are not sent (the gateway rejects them as well)
  function sendText(s, src) {
    s = s.replace(/[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g, '');
    if (!s) return;
    const enc = new TextEncoder();
    let chunk = '';
    for (const chr of s) {
      if (enc.encode(chunk + chr).length > TEXT_MAX) { sendInput({ t: 'text', text: chunk, src }); chunk = ''; }
      chunk += chr;
    }
    if (chunk) sendInput({ t: 'text', text: chunk, src });
  }

  function activateInput() {
    if (document.activeElement !== sink) sink.focus({ preventScroll: true });
  }

  function showFocus() {
    const on = document.activeElement === sink;
    document.body.classList.toggle('input-active', on);
    setStatus(ui.focus, on ? msg('Active (sending the software keyboard and IME)')
      : msg('Physical keyboard is sent. For text input, use "Keyboard"'), on ? 'ok' : '');
    showKeyboardButton();
  }
  function showKeyboardButton() {
    const on = document.activeElement === sink || !!nbActive;
    I.setText(kbdBtn, on ? msg('Close keyboard') : msg('Keyboard'));
    kbdBtn.setAttribute('aria-pressed', String(on));
  }
  showFocus();
  sink.addEventListener('focus', showFocus);
  sink.addEventListener('blur', () => {
    releaseAll('blur');
    showFocus();
    attempt('preedit', () => showPreedit('')); // losing the focus ends composition (safety net where compositionend does not come)
  });
  sink.addEventListener('focus', () => attempt('ime', placeIme));

  function openIosKeyboard() {
    kbdBtn.blur();
    noteKeyboard('ios');
    attempt('focus', activateInput);
  }

  // The "Keyboard" button opens the keyboard used last: the own one, or (at first, and where the own one has no room)
  // the device's, by focusing the input field. Pressed again it closes the one that is open.
  // The default action of pointerdown/mousedown is stopped so that pressing the button does not take the focus away from
  // the input field. For environments where it is lost anyway, open or close according to the state when the press began
  let kbdWasOpen = false;
  for (const t of ['pointerdown', 'mousedown']) {
    kbdBtn.addEventListener(t, (ev) => {
      if (t === 'pointerdown') kbdWasOpen = document.activeElement === sink;
      ev.preventDefault();
    });
  }
  kbdBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    const open = ev.detail === 0 ? document.activeElement === sink : kbdWasOpen; // detail 0 is a click from the keyboard and the like
    if (open) sink.blur();
    else if (nbActive) setOwnKeyboard(false);
    else if (kbLast !== 'own' || !openOwnKeyboard()) openIosKeyboard();
    if (selftest) console.log('SELFTEST keyboard ' + (document.activeElement === sink ? 'open' : 'closed'));
  });

  // ---- When the page is hidden or shown again ----
  // Hidden: reset held input and finger tracking (releaseAll sends release_all only when input was sent).
  // Shown again: reset once more (in case something was missed while hidden), restart video that Safari paused, and ask
  // for a new picture
  // Hiding and showing the page are also reported to the gateway with client_event (page_hidden / page_visible)
  // (to tell the reason for a later disconnect; it appears as last_client_event of client_disconnected in the audit log)
  function onHidden(reason) {
    releaseAll(reason);
    if (selftest) console.log('SELFTEST pointer reset reason=' + reason);
    if (reason === 'visibilitychange hidden') sendClientEvent('page_hidden');
  }

  function onVisible(reason) {
    releaseAll(reason);
    if (selftest) console.log('SELFTEST pointer reset reason=' + reason);
    // A connection closed on page exit (pagehide) is re-established when the page comes back from the back/forward
    // cache (pageshow). Not on a visibilitychange that arrives during exit (after pagehide)
    if (pageGone) return;
    if (!ws && !retryTimer && !replaced && !idleClosed && !captureClosed) {
      connect('pageshow');
      return;
    }
    sendClientEvent('page_visible');
    if (video.srcObject) video.play().catch(() => {});
    requestKeyframe(reason);
  }

  let pageGone = false; // after pagehide, do not connect until pageshow
  window.addEventListener('blur', () => onHidden('window blur'));
  // Page exit (closing the tab, going to another page, entering the back/forward cache): close the connection and report why
  window.addEventListener('pagehide', () => {
    pageGone = true;
    onHidden('pagehide');
    sound.stop(); // off again also when the page comes back from the back/forward cache
    teardown('close_pagehide');
  });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') onHidden('visibilitychange hidden');
    else onVisible('visibilitychange visible');
  });
  window.addEventListener('pageshow', (ev) => {
    if (!ev.persisted) return;
    pageGone = false;
    onVisible('pageshow');
  });
  // If the video is paused while shown (Safari power saving and the like), play it again
  video.addEventListener('pause', () => {
    if (document.visibilityState === 'visible' && video.srcObject) video.play().catch(() => {});
  });

  // ---- Keeping the input field's content ----
  // The input field always holds "one zero-width space + the caret at the end".
  // - When empty, Backspace on the iOS software keyboard sometimes fires no beforeinput/input
  // - Typed characters do not accumulate in the field, so autocorrect and predictive text have nothing to replace
  const SENTINEL = '\u200b';
  let composing = false;

  function resetSink() {
    if (composing) return; // touching it while composing breaks the IME
    if (sink.value !== SENTINEL) sink.value = SENTINEL;
    try { sink.setSelectionRange(1, 1); } catch (_) { /* before focus and the like */ }
  }
  sink.addEventListener('focus', resetSink);

  // ---- Input diagnostics (2026-12-22) ----
  // The last DIAG_EVENTS keyboard and input events are kept in memory: their kind, code, a key's name only when it
  // names a key (Shift, Process; never a character), the IME flags, the input type, how many characters they carried
  // (never the characters) and what the page did with them (the Keys row's text, in English). "Save diagnostics" in
  // the Status tab sends them to the gateway, which keeps them for the owner's checks (POST /api/diag; the gateway
  // cleans them again). Events in the key-input field or while the host shows a secure scene keep only their kind
  const DIAG_EVENTS = 30; // as many as the gateway keeps (diag.MaxEvents)
  let diagEvents = [];
  let diagLast = null;
  const diagNote = $('diag-note'); // the person's own words for it, kept with it at the host and nowhere else
  function diagRecord(ev) {
    if (terminal) { diagLast = null; return; } // passwords are typed there, and it is not the input of the screen
    if (ev.target === diagNote) { diagLast = null; return; } // it would push out what the note is about
    const target = ev.target === sink ? 'sink' : ev.target === kf.input ? 'keyfield' : 'other';
    const secure = typeof scene === 'string' && scene !== 'normal';
    const r = { at: Math.round(performance.now()), type: ev.type, target, secure };
    if (!secure && target !== 'keyfield') {
      if (typeof ev.code === 'string') r.code = ev.code;
      if (typeof ev.key === 'string' && ev.key.length > 1 && /^[A-Z][A-Za-z0-9]+$/.test(ev.key)) r.key = ev.key;
      if (ev.isComposing) r.composing = true;
      if (ev.keyCode === 229) r.k229 = true;
      if (typeof ev.inputType === 'string') r.input_type = ev.inputType;
      if (typeof ev.data === 'string') r.data_len = [...ev.data].length;
    }
    diagEvents.push(r);
    if (diagEvents.length > DIAG_EVENTS) diagEvents = diagEvents.slice(-DIAG_EVENTS);
    diagLast = r;
  }
  for (const t of ['keydown', 'keyup', 'beforeinput', 'input', 'compositionstart', 'compositionupdate', 'compositionend']) {
    document.addEventListener(t, (ev) => attempt('diag', () => diagRecord(ev)), true); // before the handlers below
  }
  // The page's geometry (J-c, 2026-12-22): sizes and states only, to see how much room the iOS keyboard leaves on a
  // folded iPhone Duo. kind 'now', or 'keyboard' for the last moment the iOS keyboard was open (pressing "Save
  // diagnostics" may close it first)
  function diagView(kind) {
    const vv = window.visualViewport;
    const scale = vv && vv.scale > 0 ? vv.scale : 1;
    const rect = (el) => {
      if (!el || el.hidden || el.getClientRects().length === 0) return null;
      const b = el.getBoundingClientRect();
      return { l: b.left, t: b.top, w: b.width, h: b.height };
    };
    const segs = window.viewport && window.viewport.segments ? Array.from(window.viewport.segments).slice(0, 4) : [];
    const a = document.activeElement;
    const focus = a === sink ? 'sink' : a === kf.input ? 'keyfield' : a && a !== document.body ? 'other' : 'none';
    const parts = [];
    for (const [name, el] of [['stage', stage], ['bar', hud], ['strip', sugEl], ['keyboard', $('nb-kbd')], ['pad', $('nb-pad')], ['row', keyrow]]) {
      const r = rect(el);
      if (r) parts.push({ name, ...r });
    }
    // the picture itself inside the stage (the stage minus the black bands; at the host screen's aspect)
    const st = rect(stage);
    if (st && st.w > 0 && st.h > 0) {
      const a = videoAspect();
      const w = Math.min(st.w, st.h * a), h = w / a;
      parts.push({ name: 'video', l: st.l + (st.w - w) / 2, t: st.t + (st.h - h) / 2, w, h });
    }
    // the split in use: the top and the bottom part
    if (nbActive) {
      parts.push({ name: 'top', l: 0, t: nbActive.top.top, w: window.innerWidth, h: nbActive.top.height });
      parts.push({ name: 'bottom', l: 0, t: nbActive.bottom.top, w: window.innerWidth, h: nbActive.bottom.height });
    }
    const cs = getComputedStyle(document.documentElement);
    const sa = (n) => parseFloat(cs.getPropertyValue('--y2-sa-' + n)) || 0;
    return {
      kind, at: Math.round(performance.now()), inner_w: window.innerWidth, inner_h: window.innerHeight,
      vv_w: vv ? vv.width : 0, vv_h: vv ? vv.height : 0, vv_top: vv ? vv.offsetTop : 0, vv_scale: scale,
      keyboard_h: vv ? Math.max(0, window.innerHeight - vv.height * scale) : 0,
      segments: segs.map((s) => ({ l: s.left, t: s.top, w: s.width, h: s.height })),
      posture: navigator.devicePosture && navigator.devicePosture.type ? navigator.devicePosture.type : '',
      orientation: window.innerWidth > window.innerHeight ? 'landscape' : 'portrait',
      notebook: nbActive ? nbActive.source : '', layout: hud.dataset.layout || '', focus, parts,
      safe_area: { t: sa('top'), r: sa('right'), b: sa('bottom'), l: sa('left') },
    };
  }
  // The last view while the iOS keyboard was open (the input field focused and the visible area clearly shorter)
  let diagKbView = null;
  function noteKbView() {
    if (document.activeElement === sink && window.Y2Layout.keyboardOpen(true, window.innerHeight, window.visualViewport)) diagKbView = diagView('keyboard');
  }
  if (window.visualViewport) {
    window.visualViewport.addEventListener('resize', () => setTimeout(noteKbView, 0));
    window.visualViewport.addEventListener('scroll', () => setTimeout(noteKbView, 0));
  }
  document.addEventListener('focusin', () => setTimeout(noteKbView, 300));

  // (once: not again before the answer came, and not for ever without one)
  let noteSaving = false, noteTouched = false;
  async function saveDiagnostics() {
    if (noteSaving) return;
    noteKbView();
    const body = {
      page: { web: webLoaded, platform: hostPlatform, layout: window.Y2KeyInput.hostLayout(), user_agent: navigator.userAgent.slice(0, 200) },
      events: diagEvents,
      views: [diagView('now'), diagKbView].filter(Boolean),
      connection: connSteps,
      after_slide: afterNotes,
      note: diagNote.value,
    };
    noteSaving = true;
    noteTouched = false;
    try {
      const r = await fetch('/api/diag', { method: 'POST', credentials: 'same-origin', headers: window.Y2Session.headers({ 'Content-Type': 'application/json' }), body: JSON.stringify(body), signal: AbortSignal.timeout(10000) });
      const res = await r.json();
      if (!r.ok || !res.ok) throw new Error(res.error || String(r.status));
      if (diagNote.value === body.note) { diagNote.value = ''; if (!noteTouched) noteLeave(); }
      showToast(msg('Diagnostics saved ({count} events)', { count: res.events }), 4000, 'diag');
      if (selftest) console.log('SELFTEST diag saved events=' + res.events);
    } catch (e) {
      showToast(msg('Could not save the diagnostics'), 4000, 'diag');
      if (selftest) console.log('SELFTEST diag failed ' + e);
    } finally {
      noteSaving = false;
    }
  }
  // pressing it keeps the focus where it is (the iOS keyboard stays open for the 'now' view)
  $('diag-save').addEventListener('pointerdown', (ev) => ev.preventDefault());
  $('diag-save').addEventListener('click', (ev) => { ev.stopPropagation(); saveDiagnostics(); });
  // Enter saves. When the note is saved, with Enter or with the button, and its field still empty a moment later, the field
  // is left: what is typed next is meant for the host and must not become a note. Not at once, and not while the key is
  // held, or a second Enter would go to the host; and not when the person went on there since it was sent. A note that
  // could not be saved stays, and so does the focus
  let noteEnter = false, noteTimer = 0;
  function noteLeave() {
    clearTimeout(noteTimer);
    noteTimer = setTimeout(() => {
      noteTimer = 0;
      if (noteEnter) noteLeave();
      else if (!diagNote.value && document.activeElement === diagNote) diagNote.blur();
    }, 500);
  }
  diagNote.addEventListener('keydown', (ev) => {
    if (ev.key !== 'Enter' || ev.isComposing || ev.keyCode === 229 || ev.repeat) return;
    noteEnter = true;
    if (!noteTimer || diagNote.value) saveDiagnostics();
  });
  for (const t of ['focus', 'pointerdown', 'input']) diagNote.addEventListener(t, () => { noteTouched = true; clearTimeout(noteTimer); noteTimer = 0; });
  for (const t of ['keyup', 'blur']) diagNote.addEventListener(t, (ev) => { if (t === 'blur' || ev.key === 'Enter') noteEnter = false; });

  // Show the kinds of the last KEY_EVENTS_SHOWN keyboard events in the HUD, oldest first (for troubleshooting on real
  // devices, e.g. "keydown Digit2 (composing) → beforeinput insertText" in a nested client; never the typed characters).
  // desc is a message or a plain string; the selftest log is English
  const KEY_EVENTS_SHOWN = 3;
  let keyEvents = [];
  function showKeyEvents() {
    ui.kbd.textContent = keyEvents.length ? keyEvents.map((d) => I.text(d)).join(' → ') : '–';
  }
  function noteKeyEvent(desc) {
    if (diagLast && !diagLast.result && !diagLast.secure && diagLast.target !== 'keyfield') diagLast.result = I.text(desc, true).slice(0, 120);
    // On the lock screen or in a password field the row says only that a key event came, not which key
    if (scene !== 'normal') desc = I.text(desc, true).split(' ')[0];
    keyEvents.push(desc);
    if (keyEvents.length > KEY_EVENTS_SHOWN) keyEvents = keyEvents.slice(-KEY_EVENTS_SHOWN);
    showKeyEvents();
    if (selftest) console.log('SELFTEST kbd ' + I.text(desc, true));
  }
  I.onChange(showKeyEvents);

  // ---- Physical keys (those with event.code) ----
  function onKey(ev, down) {
    // Not sent while the IME is composing (including keyCode 229). The committed text is sent on compositionend
    if (ev.isComposing || ev.keyCode === 229) {
      noteKeyEvent(msg('{type} (composing)', { type: ev.type }));
      return;
    }
    // Keys with an empty code (the iPhone software keyboard and the like) are not sent as KEY. Characters and editing
    // actions are handled in beforeinput
    if (!CODE_RE.test(ev.code)) {
      noteKeyEvent(msg('{type} (no code)', { type: ev.type }));
      return;
    }
    // Ctrl+V / Cmd+V / Ctrl+Shift+V with clipboard sharing: the key is not sent and its default action is kept, so that
    // the browser fires the paste event; the content goes to the host first and the paste key follows
    // (web/clipboard.js; Ctrl+Shift+V sends Ctrl+Shift+V, the terminals' paste key)
    const pasteKind = pasteShortcut(ev);
    if (pasteKind) {
      if (down) armPasteFallback(pasteKind);
      noteKeyEvent(msg('{type} {code} (paste: clipboard sharing)', { type: ev.type, code: ev.code }));
      return;
    }
    ev.preventDefault(); // stop the default text input (no beforeinput follows), so nothing is sent twice
    // Modifiers of the key row that are on (or a key pressed with them, not released yet): the key goes as it is, with
    // them around it (not as a character)
    if (softMods && !(ev.code in window.Y2SoftKeys.MOD_BITS) &&
        ((down && softMods.active()) || softMods.pendingCode() === ev.code)) {
      noteKeyEvent(msg('{type} {code} (with the key row modifiers)', { type: ev.type, code: ev.code }));
      sendSoft(down ? softMods.keyDown(ev.code) : softMods.keyUp(ev.code), down ? 'keydown' : 'keyup');
      return;
    }
    // A key whose position does not type the same character on the host's layout (the iPhone software keyboard sends
    // "@" as Digit2 without Shift; a physical keyboard with another layout) is sent as the character itself
    // (Y2KeyInput.keyAsText; docs/ARCHITECTURE.md "Keys or characters"). Its release is not sent (the press was not)
    if (down && window.Y2KeyInput) {
      const ch = window.Y2KeyInput.keyAsText(ev);
      if (ch !== null) {
        noteKeyEvent(msg('{type} {code} (sent as a character)', { type: ev.type, code: ev.code }));
        sendText(ch, 'keydown.text');
        return;
      }
    }
    // A release is sent only for keys whose press we sent. With the iOS Japanese keyboard, the release of a press made
    // during composition (not sent) sometimes arrives after composition ends, as code=ShiftLeft and the like (checked
    // on a real device 2026-12-14)
    if (!down && !pressed.has(ev.code)) {
      noteKeyEvent(msg('keyup {code} (not sent: its keydown was not sent)', { code: ev.code }));
      return;
    }
    noteKeyEvent(`${ev.type} ${ev.code}`);
    if (down && ev.repeat && !pressed.has(ev.code)) return;
    sendKey(ev.code, down, mods(ev), down ? 'keydown' : 'keyup');
  }
  sink.addEventListener('keydown', (ev) => onKey(ev, true));
  sink.addEventListener('keyup', (ev) => onKey(ev, false));

  // Physical keyboard while the input field has no focus (on touch devices without the software keyboard open)
  // (an iPad Magic Keyboard, or a PC after clicking the HUD, and so on). Only keys with a code are sent.
  // Keys aimed at text fields or buttons (the keystroke field, Space on a button and so on) are not sent.
  // IME composition (Japanese and so on) needs the input field, so focus it with the "Keyboard" button first
  function onDocKey(ev, down) {
    const t = ev.target;
    if (t === sink) return; // keys in the input field are handled above
    if (t && t !== document.body && t !== document.documentElement && t !== video) return;
    if (down) autoKbd.key(); // a physical keyboard: the device's own one types into the input field
    onKey(ev, down);
  }
  document.addEventListener('keydown', (ev) => onDocKey(ev, true));
  document.addEventListener('keyup', (ev) => onDocKey(ev, false));

  // ---- IMEs (Japanese and so on) ----
  let heldText = ''; // 'zoom': the page was zoomed while this text was composed, none of it is sent; 'maybe': the next frame says it (heldHook)
  sink.addEventListener('compositionstart', () => {
    composing = true;
    heldText = zoomHeld ? 'zoom' : heldNow() ? 'maybe' : '';
    noteKeyEvent('compositionstart');
    // The key row's modifiers do not apply to text being composed (it is committed as text)
    if (softMods && softMods.active()) {
      softMods.dropOnce();
      showModStates();
      showToast(window.Y2SoftKeys.notices.composing(), TOAST_MS, 'softkey');
      if (selftest) console.log('SELFTEST keyrow composing notice');
    }
  });
  // Show the text being composed in the box at the input field (plan A; the content is neither sent to the gateway nor logged)
  sink.addEventListener('compositionupdate', (ev) => attempt('preedit', () => showPreedit(ev.data || '')));
  sink.addEventListener('compositionend', (ev) => {
    composing = false;
    attempt('preedit', () => showPreedit(''));
    noteKeyEvent('compositionend');
    // (the zoom may be found only now: then sendText would drop the text without a word)
    if (ev.data && !heldText && !heldNow()) sendText(ev.data, 'compositionend');
    else if (ev.data) {
      showToast(msg('Not sent: the page was zoomed'), TOAST_MS, 'zoom');
      if (selftest) console.log('SELFTEST composed text not sent: zoom');
    }
    // Safari sometimes fires input after compositionend, so restore the field in the next task
    setTimeout(resetSink, 0);
  });

  // ---- Input without a code (software keyboards, dictation, predictive candidates and so on) ----
  function tapKey(code, src) {
    if (softMods && softMods.active()) { // with the key row's modifiers (Option+Backspace and the like)
      sendSoft(softMods.press(code, false), src);
      return;
    }
    sendKey(code, true, 0, src);
    sendKey(code, false, 0, src);
  }

  // A character from the iOS keyboard while the key row's modifiers are on: the key at its position on the host's
  // layout, with them (Ctrl + "c"). One that has no key there (kana and the like, several characters) is not sent
  function softChar(text, src) {
    const SK = window.Y2SoftKeys;
    const k = SK.charKey(text, window.Y2KeyInput.hostLayout(), window.Y2KeyInput.charToKey);
    if (!k) {
      softMods.dropOnce();
      showModStates();
      showToast(SK.notices.notCombinable(), TOAST_MS, 'softkey');
      if (selftest) console.log('SELFTEST keyrow not combinable');
      return;
    }
    sendSoft(softMods.press(k.code, k.shift), src);
  }

  // Whether the target range of the replacement is empty (an insertion at the caret)
  function isPlainInsert(ev) {
    const ranges = ev.getTargetRanges ? ev.getTargetRanges() : [];
    return ranges.every((r) => r.collapsed);
  }

  sink.addEventListener('beforeinput', (ev) => {
    const it = ev.inputType;
    noteKeyEvent(`beforeinput ${it}`);
    if (composing || ev.isComposing) return; // actions during composition are left to the IME
    const text = ev.data ?? (ev.dataTransfer && ev.dataTransfer.getData('text/plain')) ?? '';
    const src = /^[a-z][A-Za-z]{0,39}$/.test(it) ? 'beforeinput.' + it : 'beforeinput';
    switch (it) {
      case 'insertText':
        ev.preventDefault();
        if (text && softMods && softMods.active()) softChar(text, src);
        else if (text) sendText(text, src);
        break;
      case 'insertReplacementText':
        // Replacement by predictive candidates or autocorrect. Sent as an insertion only when the replaced range is
        // empty. With a range (replacing characters already sent) it would diverge from the remote, so it is not sent
        ev.preventDefault();
        if (text && isPlainInsert(ev)) sendText(text, src);
        else noteKeyEvent(msg('beforeinput insertReplacementText (replacements are not sent)'));
        break;
      case 'insertLineBreak':
      case 'insertParagraph':
        ev.preventDefault();
        tapKey('Enter', src);
        break;
      case 'deleteContentBackward':
      case 'deleteWordBackward':
      case 'deleteSoftLineBackward':
      case 'deleteHardLineBackward':
        // Deleting a word or line is also a single Backspace (word boundaries on the remote side are unknown)
        ev.preventDefault();
        tapKey('Backspace', src);
        break;
      case 'deleteContentForward':
      case 'deleteWordForward':
        ev.preventDefault();
        tapKey('Delete', src);
        break;
      case 'insertFromPaste':
      case 'insertFromDrop':
        ev.preventDefault();
        if (text) sendText(text, src);
        break;
      case 'insertCompositionText':
      case 'deleteCompositionText':
      case 'insertFromComposition':
        // Composition progress and commit. The committed text is sent on compositionend, so nothing happens here
        break;
      default:
        // Undo, formatting and other actions that cannot be sent to the remote are ignored
        ev.preventDefault();
    }
  });

  // Safety net when beforeinput could not be cancelled: restore the field unless composing.
  // For environments without beforeinput, insertText alone is also sent here
  const hasBeforeInput = 'onbeforeinput' in sink;
  sink.addEventListener('input', (ev) => {
    noteKeyEvent(`input ${ev.inputType || ''}`.trim());
    if (composing || ev.isComposing) return;
    if (!hasBeforeInput && ev.inputType === 'insertText' && ev.data) sendText(ev.data, 'input.insertText');
    resetSink();
  });

  // ---------------- Japanese input: input field position and the text being composed (2026-12-19; plans A and B) ----------------
  // The local IME's candidate window appears at the caret of the focused input field (#sink). The input field is put a
  // little below the last click or tap (with a mouse, the host cursor position), and the text being composed is shown in
  // a box (#preedit) at the same place. The place is chosen inside the screen (including the visible area narrowed by
  // the software keyboard) so that it does not overlap the HUD.
  // While composing, the input field does not move (so the candidate window does not jump)
  const IME_GAP = 6;     // between the anchor point and the box
  const IME_MARGIN = 4;  // from the screen edge
  let lastPointerType = '';

  function setImeAnchor(x, y) {
    imeAnchor = { x, y };
    queueImePlace();
  }

  function queueImePlace() {
    if (imePlaceQueued) return;
    imePlaceQueued = true;
    requestAnimationFrame(() => {
      imePlaceQueued = false;
      attempt('ime', placeIme);
    });
  }

  // Screen coordinates of the anchor point (matching the displayed video including zoom and the object-fit
  // letterbox; the inverse of normalize)
  function imeAnchorPoint() {
    const a = imeAnchor || { x: 0.5, y: 0.5 };
    const r = video.getBoundingClientRect();
    const vw = video.videoWidth || r.width, vh = video.videoHeight || r.height;
    const scale = Math.min(r.width / vw, r.height / vh) || 1;
    const cw = vw * scale, chh = vh * scale;
    return [r.left + (r.width - cw) / 2 + a.x * cw, r.top + (r.height - chh) / 2 + a.y * chh];
  }

  // Where it can go (the visible area; on iOS the visualViewport, which shrinks by the software keyboard)
  function imeBounds() {
    const v = window.visualViewport;
    const l = v ? v.offsetLeft : 0, t = v ? v.offsetTop : 0;
    const w = v ? v.width : window.innerWidth, h = v ? v.height : window.innerHeight;
    return { l: l + IME_MARGIN, t: t + IME_MARGIN, r: l + w - IME_MARGIN, b: t + h - IME_MARGIN };
  }

  function overlaps(a, b) {
    return a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;
  }

  function clampRect(left, top, w, h, bd) {
    left = Math.max(bd.l, Math.min(left, bd.r - w));
    top = Math.max(bd.t, Math.min(top, bd.b - h));
    return { left, top, right: left + w, bottom: top + h };
  }

  // Decide where the input field and the box go. While composing, the input field stays and only the box is kept on screen
  function placeIme() {
    const bd = imeBounds();
    const h = preedit.offsetHeight || 24;
    const w = preedit.hidden ? Math.min(160, bd.r - bd.l) : preedit.offsetWidth; // when empty, allow for the width of a short word
    if (!composing || !imeSinkPos) {
      const [ax, ay] = imeAnchorPoint();
      const hr = hud.getBoundingClientRect();
      const hudRect = { left: hr.left, top: hr.top, right: hr.right, bottom: hr.bottom };
      // Look for a place that does not overlap the HUD, below the anchor first, then above. If both overlap, put it
      // above the HUD (when the HUD is in the lower half) or below it
      let pos = null;
      for (const top of [ay + IME_GAP, ay - IME_GAP - h]) {
        const c = clampRect(ax, top, w, h, bd);
        if (!overlaps(c, hudRect)) { pos = c; break; }
      }
      if (!pos) {
        const above = (hudRect.top + hudRect.bottom) / 2 > (bd.t + bd.b) / 2;
        pos = clampRect(ax, above ? hudRect.top - IME_GAP - h : hudRect.bottom + IME_GAP, w, h, bd);
      }
      imeSinkPos = { left: Math.round(pos.left), top: Math.round(pos.top) };
      sink.style.left = imeSinkPos.left + 'px';
      sink.style.top = imeSinkPos.top + 'px';
      sink.style.bottom = 'auto';
    }
    if (!preedit.hidden) {
      const c = clampRect(imeSinkPos.left, imeSinkPos.top, w, h, bd);
      preedit.style.left = Math.round(c.left) + 'px';
      preedit.style.top = Math.round(c.top) + 'px';
      preedit.scrollLeft = preedit.scrollWidth; // when long, show the end (where typing happens)
    }
  }

  function showPreedit(text) {
    const was = !preedit.hidden;
    preedit.textContent = text;
    preedit.hidden = !text;
    if (text) placeIme();
    if (!selftest) return;
    if (text) console.log(`SELFTEST ime preedit len=${[...text].length}`); // never the content
    else if (was) console.log('SELFTEST ime preedit hidden');
  }

  if (window.visualViewport) {
    window.visualViewport.addEventListener('resize', queueImePlace);
    window.visualViewport.addEventListener('scroll', queueImePlace);
  }
  window.addEventListener('resize', queueImePlace);
  video.addEventListener('resize', queueImePlace);
  queueImePlace();

  // ---- Notices (disappear after a few seconds) ----
  const TOAST_MS = 6000;
  let toastTimer = 0;
  let toastText = '', toastCount = 0;
  // Notices are outside the HUD (placeToast). The same notice again while it is shown is counted (×2) instead of stacked.
  // Where the notice goes (2026-12-22, M-11: with the iOS keyboard open it was at the top of the video, far from the key
  // row being pressed, and was not noticed). Inside the visible area, never over the HUD or the key row:
  //   - keyboard open (F1 layout): right above the HUD bar, at the bottom of the video, next to what is being pressed
  //   - otherwise: at the top edge of the visible area (below the safe area); under the HUD if the HUD is up there
  const NOTICE_GAP = 8;
  function placeToast() {
    if (toast.hidden) return;
    const v = visibleArea();
    const vTop = v ? Math.round(v.offsetTop) : 0;
    const vBottom = v ? vTop + Math.round(v.height) : window.innerHeight;
    const h = toast.offsetHeight;
    if (hud.dataset.layout === 'kbd' || hud.dataset.layout === 'notebook') {
      // above the floating details too, when they are open (in the notebook layout: at the bottom of the video, above
      // the bar and the own keyboard)
      const barTop = Math.min(...[hud, hudDetails].filter((e) => !e.hidden && e.getClientRects().length > 0)
        .map((e) => e.getBoundingClientRect().top));
      toast.style.top = Math.max(vTop + NOTICE_GAP, Math.round(barTop) - h - NOTICE_GAP) + 'px';
      return;
    }
    toast.style.top = `calc(${vTop + NOTICE_GAP}px + env(safe-area-inset-top))`;
    const t = toast.getBoundingClientRect();
    const avoid = [hud, keyrow].filter((e) => !e.hidden && e.getClientRects().length > 0).map((e) => e.getBoundingClientRect());
    for (const r of avoid) {
      if (r.left < t.right && t.left < r.right && r.top < t.bottom && t.top < r.bottom) {
        // Under it when there is room, else above it
        const below = Math.round(r.bottom) + NOTICE_GAP;
        toast.style.top = (below + h <= vBottom ? below : Math.max(vTop, Math.round(r.top) - h - NOTICE_GAP)) + 'px';
        break;
      }
    }
  }
  // What to press while the browser asks about the clipboard, and "Try again" (web/clipboard.js, askPlace). target (one of
  // the two, just shown) goes away from point, where the button was pressed, and clear of the HUD, the key row, the own
  // keyboard and notices. Without target (the layout changed) they move only when something covers them or they are
  // outside the visible area: a button that moves while it is pressed gets no click
  const askPoints = new Map();
  function placeAsk(target, point) {
    if (target) askPoints.set(target, point);
    const shown = (el) => !el.hidden && el.getClientRects().length > 0;
    const box = (el) => { const b = el.getBoundingClientRect(); return { l: b.left, t: b.top, r: b.right, b: b.bottom }; };
    const v = visibleArea();
    const css = getComputedStyle(document.documentElement);
    const inset = (side) => parseFloat(css.getPropertyValue('--y2-sa-' + side)) || 0;
    const w = window.innerWidth, h = window.innerHeight;
    const vl = v ? v.offsetLeft : 0, vt = v ? v.offsetTop : 0;
    const area = { l: Math.max(vl, inset('left')), t: Math.max(vt, inset('top')),
      r: Math.min(v ? vl + v.width : w, w - inset('right')), b: Math.min(v ? vt + v.height : h, h - inset('bottom')) };
    const avoid = [hud, hudDetails, keyrow, nbEl, toast].filter(shown).map(box);
    for (const el of [$('clip-ask'), $('clip-hint')]) { // the hint stays clear of the message with "Try again"
      if (!shown(el)) continue;
      const b = box(el);
      const bad = b.l < area.l || b.t < area.t || b.r > area.r || b.b > area.b ||
        avoid.some((o) => b.l < o.r && o.l < b.r && b.t < o.b && o.t < b.b);
      if (el === target || (!target && bad)) {
        const p = window.Y2Clipboard.askPlace({ w: el.offsetWidth, h: el.offsetHeight }, area, askPoints.get(el), avoid, el.id === 'clip-hint');
        el.style.left = p.left + 'px';
        el.style.top = p.top + 'px';
      }
      avoid.push(box(el));
    }
  }
  function showToast(m, ms, tag) {
    const text = I.text(m);
    toastCount = !toast.hidden && text === toastText ? toastCount + 1 : 1;
    toastText = text;
    I.setText(toast, m); // keeps a message bound (translated again when the language changes)
    if (toastCount > 1) toast.dataset.count = '×' + toastCount; // drawn after the text (style.css)
    else delete toast.dataset.count;
    toast.hidden = false;
    placeToast(); // measured while shown (in the same frame, so it is not drawn elsewhere first)
    placeAsk(null);
    if (selftest && toastCount > 1) console.log(`SELFTEST notice repeated ${tag} count=${toastCount}`);
    // The self-test measures how long it is shown with the page's clock (not affected by the test side's waits)
    if (selftest) toast.dataset.shownAt = String(performance.now());
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toast.hidden = true;
      if (selftest) console.log('SELFTEST notice hidden ' + tag);
    }, ms || TOAST_MS);
  }

  // The host's input source (IBus global engine) was changed from outside and the helper switched it back (ime_reverted).
  // Shown once per connection
  const IME_NOTICE_MS = 6000;
  function onImeReverted() {
    if (imeNoticeShown) {
      if (selftest) console.log('SELFTEST notice ime ignored');
      return;
    }
    imeNoticeShown = true;
    showToast(msg('The host input source cannot be used. Use the IME on this device to convert and commit Japanese text'), IME_NOTICE_MS, 'ime');
    if (selftest) console.log('SELFTEST notice ime shown');
  }

  // The host is set to lock the desktop after use, and cannot (no_lock): whoever uses it has to do it
  function showNoLock(reason) {
    showToast(reason === 'failed'
      ? msg('The computer could not lock itself after the last use. Lock it yourself when you are done')
      : msg('The computer will not lock itself after use this time. Lock it yourself when you are done'), 10000, 'nolock');
    if (selftest) console.log('SELFTEST no_lock ' + reason);
  }

  // ---- An old picture is not left on the screen ----
  // When sharing is stopped, the helper leaves or the connection ends, the video element would keep the last frame, which
  // may show what must not stay visible. It is covered until a new frame has been decoded: more than coverFrames frames
  // on this connection (Infinity: not until the helper is back and the frames so far were counted, awaitNewPicture)
  let coverFrames = 0;
  let newPictureSince = 0; // when the helper came back on this connection (0: it did not leave)
  function coverPicture(frames) {
    coverFrames = frames;
    if (!frames) newPictureSince = 0;
    if (video.classList.contains('covered')) return;
    video.classList.add('covered');
    if (selftest) console.log('SELFTEST picture covered');
  }

  async function decodedFrames(p) {
    let n = 0;
    (await p.getStats()).forEach((r) => { if (r.type === 'inbound-rtp' && r.kind === 'video') n = r.framesDecoded || 0; });
    return n;
  }

  async function awaitNewPicture() {
    const p = pc;
    if (!p) return;
    newPictureSince = performance.now();
    const n = await decodedFrames(p);
    if (p !== pc || helperState !== 'up' || captureClosed) return;
    coverFrames = n;
    watchFrames();
  }

  function showNewPicture(decoded) {
    if (captureClosed || helperState !== 'up' || !(decoded > coverFrames) || !video.classList.contains('covered')) return;
    video.classList.remove('covered');
    if (selftest) console.log('SELFTEST picture shown');
  }

  // Uncover at the first new frame instead of at the next check of the statistics (once a second)
  let watching = false;
  function watchFrames() {
    if (watching || !video.requestVideoFrameCallback) return;
    watching = true;
    video.requestVideoFrameCallback(async () => {
      watching = false;
      const p = pc;
      if (!p || !video.classList.contains('covered')) return;
      const n = await decodedFrames(p).catch(() => 0);
      if (p === pc) showNewPicture(n);
      if (video.classList.contains('covered')) watchFrames();
    });
  }

  // ---- No picture, and why (checked with the received-fps statistics every second) ----
  // decoded: frames decoded on this connection (null: not known). Not connected: the reason why this page does not
  // connect by itself, or 'offline' when connecting again has not worked for NO_VIDEO_MS. Otherwise
  // Y2KeyInput.noVideoNotice
  let offlineSince = 0; // performance.now() when the connection was lost (0: connected, or not tried yet)
  function updateNoVideo(decoded) {
    const K = window.Y2KeyInput, now = performance.now();
    let kind;
    if (!captureClosed && idleClosed) kind = 'idle';
    else if (!captureClosed && replaced) kind = 'replaced';
    else if (!captureClosed && interrupted) kind = 'offline';
    else if (!captureClosed && !connectedAt) kind = offlineSince && now - offlineSince >= K.NO_VIDEO_MS ? 'offline' : null;
    else {
      const fresh = decoded > coverFrames ? decoded : (video.classList.contains('covered') ? 0 : decoded);
      kind = K.noVideoNotice(helperState === 'up' ? Math.max(connectedAt, newPictureSince) : connectedAt, now, fresh, helperState, captureClosed, scene, noPicture, helperGone);
    }
    showNoVideo(kind);
  }

  let noVideoKind = null, noVideoText = null;
  function showNoVideo(kind) {
    let text = null;
    switch (kind) {
      case 'stopped': text = captureClosed; break;
      case 'screen': text = msg('No picture from the computer: its screen may be off, screen recording may not be allowed, or capturing failed. Check the computer, then press "Reconnect"'); break;
      case 'permission': text = msg('No picture from the computer: screen recording is not allowed there. Allow it in the computer\'s privacy settings, then press "Reconnect"'); break;
      case 'display_off': text = msg('No picture from the computer: its screen is off. Moving the pointer or pressing a key here may turn it on'); break;
      case 'failed': text = msg('No picture from the computer: capturing its screen failed. y2-remote tries again; if that does not help, look at its log on the computer'); break;
      case 'locked': text = msg('No picture from the computer: it is locked. Unlock it at the computer, then press "Reconnect"'); break;
      case 'helper': text = msg('No picture: y2-remote is not running on the computer (its helper is not connected)'); break;
      case 'offline': text = msg('Not connected to the computer. Trying again; the picture comes back when the connection does'); break;
      case 'replaced': text = msg('Another client connected ("Reconnect" takes the connection back)'); break;
      case 'idle': text = msg('Disconnected because there was no activity ("Reconnect" logs in again with your passkey)'); break;
      default:
    }
    if (kind === noVideoKind && (kind !== 'stopped' || text === noVideoText)) return; // stopped: its reason can change
    const again = kind === noVideoKind;
    noVideoKind = kind;
    noVideoText = text;
    if (text) I.setText(noVideoEl, text);
    noVideoEl.hidden = !kind;
    if (again) return;
    if (selftest) console.log('SELFTEST no_video ' + (kind || 'hidden'));
  }

  // ---- The host drops our input (input_blocked; Windows: a window running as administrator is in front, UIPI) ----
  // Marked for as long as the helper reports it; the helper sends only changes and the gateway replays "true" when the
  // control channel opens. It never names the window or the program (the message has no such field)
  // At the top edge of the visible area, under the notices, for INPUT_BLOCKED_MS; then only a short mark stays in the
  // status line (#st-blocked) until the helper reports that it is gone
  const INPUT_BLOCKED_MS = 10000;
  const stBlocked = $('st-blocked');
  let inputBlocked = false, inputBlockedTimer = 0;
  function showInputBlocked(on) {
    if (on === inputBlocked) return;
    inputBlocked = on;
    clearTimeout(inputBlockedTimer);
    if (on) {
      I.setText(inputBlockedEl, msg('A window running as administrator is in front, so the mouse and keys cannot reach the computer. Close or minimize that window at the computer'));
      const v = visibleArea();
      inputBlockedEl.style.top = v ? `calc(${Math.round(v.offsetTop) + 56}px + env(safe-area-inset-top))` : '';
      inputBlockedTimer = setTimeout(() => {
        inputBlockedEl.hidden = true;
        if (selftest) console.log('SELFTEST input_blocked notice faded');
      }, INPUT_BLOCKED_MS);
    }
    inputBlockedEl.hidden = !on;
    stBlocked.hidden = !on;
    if (selftest) console.log('SELFTEST input_blocked ' + (on ? 'shown' : 'hidden'));
  }

  // ---- Warning before disconnecting for inactivity (the gateway's idle_warning; input during the warning clears it with idle_cleared) ----
  let idleTimer = 0;
  function showIdleWarning(m) {
    const secs = Number.isFinite(m.remaining_s) ? Math.max(0, Math.round(m.remaining_s)) : 60;
    const deadline = performance.now() + secs * 1000;
    const tick = () => {
      const left = Math.max(0, Math.ceil((deadline - performance.now()) / 1000));
      I.setText(idleWarnEl, msg('No activity: disconnecting in {seconds} s (any input keeps the connection)', { seconds: left }));
    };
    clearInterval(idleTimer);
    tick();
    idleTimer = setInterval(tick, 1000);
    idleWarnEl.hidden = false;
    if (selftest) console.log(`SELFTEST idle warning remaining=${secs}`);
  }

  function hideIdleWarning() {
    clearInterval(idleTimer);
    idleTimer = 0;
    idleWarnEl.hidden = true;
  }

  // ---------------- Reconnect ----------------
  // Re-establish the WebRTC connection without reloading the page and reset the client state
  // (for recovery when reloading is awkward, e.g. when started from a home-screen icon).
  // It works even after being replaced by another client (pressing it takes the connection back)
  reconnectBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    reconnectBtn.blur();
    if (selftest) console.log('SELFTEST reconnect');
    if (idleClosed) {
      // After an idle disconnect the login session has ended: log in again
      backToLogin();
      return;
    }
    sink.blur();
    releaseAll('reconnect'); // teardown calls it too, but send it while the channels are still open
    teardown('close_reconnect');
    replaced = false;
    idleClosed = false;
    captureClosed = null;
    lastDecoded = null;
    I.setText(ui.platform, '–');
    ui.platform.className = '';
    ui.alert.hidden = true;
    I.setText(ui.size, '');
    I.setText(ui.echo, '');
    keyEvents = [];
    I.setText(ui.kbd, '–');
    setStatus(kf.status, '', '');
    connect('reconnect');
  });

  // ---------------- Log out ----------------

  $('logout').addEventListener('click', async () => {
    releaseAll('logout');
    teardown('close_logout');
    await backToLogin();
  });

  // ---------------- Secure input scenes, capture_closed and clipboard sharing ----------------

  let hostPlatform = ''; // the helper's platform (the paste key is Cmd+V on macOS, Ctrl+V elsewhere)
  let hostSecureDesktop = false; // the helper declares secure_desktop (Windows: it can type on the lock screen)
  let scene = 'normal';  // the helper's input_scene (docs/SECURE-INPUT.md)
  let clipRender = null; // redraws the clipboard row (set once the clipboard UI exists)
  const sceneEl = $('st-scene');
  const REFUSED_NOTICE_MS = 8000;
  const CAPTURE_NOTICE_MS = 12000;
  const CLIP_NOTICE_MS = 6000;

  // The quiet indicator in the bar: "Password field: sent as keystrokes" and so on; nothing when normal
  function showScene(s) {
    const K = window.Y2KeyInput;
    const prev = scene;
    scene = K.SCENES.includes(s) ? s : 'normal';
    // When the scene changes (for example the lock screen gives way to the desktop), what was typed into the key-input
    // field for one desktop must not be sent to the other one (decision D23)
    const ends = K.sceneEndsTyping(prev, scene, hostPlatform);
    if (ends && kf.input.value !== '') {
      kf.input.value = '';
      if (selftest) console.log('SELFTEST keyfield cleared on scene change');
    }
    // Nor do the key row's modifiers carry over (locked ones are released on the host)
    if (ends && softMods && softMods.active()) {
      if (softMods.heldBits()) releaseAll('scene change');
      else { softMods.clear(); showModStates(); }
    }
    const n = K.sceneNotice(scene, hostPlatform, hostSecureDesktop);
    I.setText(sceneEl, n || '');
    sceneEl.hidden = !n || !!captureClosed; // nothing typed is sent anywhere once screen sharing has ended
    sceneEl.className = scene === 'unknown' ? 'scene warn' : 'scene';
    if (selftest && s !== null) console.log('SELFTEST input_scene ' + scene + ' shown=' + !sceneEl.hidden);
    if (clipRender) clipRender(); // the clipboard row says when copies from the host are paused (locked, unknown)
    if (sugRefresh && scene !== prev) sugRefresh(); // no suggestions outside the normal scene
    if (padReset && scene !== prev) showPale(); // the keys only type there
    if (padReset && scene !== prev) capsNotice();
    // The lock that ended screen sharing is reported after capture_closed: now the notice can say so
    if (captureClosed && scene === 'locked' && prev !== 'locked') {
      showCaptureClosed(K.captureClosedNotice(captureClosedReason, scene));
    }
  }

  // Screen sharing was stopped on the host from outside. The notice stays in the bar until "Reconnect"; the client
  // does not reconnect by itself
  function onCaptureClosed(reason) {
    showInputBlocked(false); // the gateway forgets it too; the next sharing period starts from "not blocked"
    sound.stop(); // whoever stopped sharing did not mean the sound to come back with "Reconnect"
    const n = window.Y2KeyInput.captureClosedNotice(reason, scene);
    if (!n) return;
    captureClosedReason = reason;
    coverPicture(Infinity); // until "Reconnect"
    showCaptureClosed(n);
    if (selftest) console.log('SELFTEST capture_closed ' + reason);
  }
  function showCaptureClosed(n) {
    captureClosed = n;
    sceneEl.hidden = true;
    I.setText(ui.alert, n);
    ui.alert.hidden = false;
    updateNoVideo(null);
    showToast(n, CAPTURE_NOTICE_MS, 'capture');
  }

  // ---------------- Key row (web/softkeys.js; placed by layoutHud) ----------------
  // Built for the host's OS (the helper's platform) and keyboard layout, again when either changes. Its buttons take
  // no focus (pointerdown's default action is stopped), so the software keyboard stays open. Modifier buttons: a tap
  // is "once" (two taps lock), a long press sends the modifier alone. Other keys: a tap sends the key with the
  // modifiers that are on. Everything is sent as KEY (src softkey)
  let keyset = null;
  let keyPage = 0;
  let keyrowSig = '';
  const modButtons = new Map(); // modifier id -> button
  const padButtons = new Map(); // of the own keyboard: key id -> button element. Up here: showModStates runs while the page is loading

  // A touch on the keys was made when the browser says, not when the page got to it: a busy page (a slow phone) gets to two
  // quick taps long after each other, and they would be no double tap any more. padNow is the time for all that is decided
  // by the time between touches: that of the touch that is being handled (timed), else now
  let touchAt = null;
  const padNow = () => touchAt ?? performance.now();
  const timed = (fn) => (ev) => {
    const now = performance.now(), before = touchAt;
    touchAt = ev.timeStamp > now - 10000 && ev.timeStamp < now ? ev.timeStamp : now; // (not from another clock)
    try { fn(ev); } finally { touchAt = before; }
  };

  let capsOdd = false; // this keyboard may have left Caps Lock on at the host
  function capsNotice() {
    if (!capsOdd || scene !== 'password' && scene !== 'locked') return;
    showToast(msg('Caps Lock may still be on at the host. In a password, capital and small letters can be swapped then'), TOAST_MS, 'caps');
  }
  function sendSoft(evs, src) {
    for (const e of evs) {
      if (sendKey(e.code, e.down, e.mods, src) && e.down && e.code === 'CapsLock') { capsOdd = !capsOdd; capsNotice(); }
    }
    if (selftest && evs.length) console.log('SELFTEST keyrow sent ' + evs.map((e) => `${e.code}:${e.down ? 'down' : 'up'}`).join(' '));
  }

  // Shows what is on, in the key row and on the own keyboard. To be called after everything that can change a modifier
  function showModStates() {
    for (const [id, b] of modButtons) {
      const st = softMods ? softMods.state(id) : 'off';
      b.dataset.state = st;
      b.setAttribute('aria-pressed', st === 'off' ? 'false' : 'true');
    }
    showPadMods();
    if (barRefresh) barRefresh(); // (a modifier can be at its left end)
    if (padReset) showPale(); // with a modifier on, the keys only type
  }

  function buildKeyrow() {
    const layout = window.Y2KeyInput.hostLayout();
    const sig = `${window.Y2SoftKeys.osOf(hostPlatform)}/${layout}`;
    if (sig === keyrowSig) return;
    keyrowSig = sig;
    if (softMods && softMods.heldBits()) releaseAll('key row rebuilt');
    keyset = window.Y2SoftKeys.keySet(hostPlatform, layout);
    softMods = window.Y2SoftKeys.createMods(keyset.mods, padNow);
    renderKeyrow();
    queueLayout();
    if (selftest) console.log(`SELFTEST keyrow built os=${keyset.os} layout=${layout} mods=${keyset.mods.map((m) => m.code).join(',')}`);
  }

  function rowButton(label, cls) {
    const b = document.createElement('button');
    b.type = 'button';
    if (cls) b.className = cls;
    b.textContent = I.text(label); // the row is built again on a language change (setText would keep old buttons)
    // Do not take the focus (the software keyboard would close) and do not reach the video or the window's handlers
    b.addEventListener('mousedown', (ev) => ev.preventDefault());
    for (const t of ['pointerup', 'pointercancel']) b.addEventListener(t, (ev) => ev.stopPropagation());
    return b;
  }

  // A modifier tapped while the IME is composing: the composed text is committed as text, which takes no modifiers, so
  // the modifier would only stay on for the next key (2026-12-22, M-11: nothing was shown then). Turn the "once"
  // modifiers off and say so at once, as when composing starts with a modifier on
  function modDuringComposition() {
    if (!composing || !softMods.dropOnce()) return;
    showModStates();
    showToast(window.Y2SoftKeys.notices.composing(), TOAST_MS, 'softkey');
    if (selftest) console.log('SELFTEST keyrow composing notice');
  }

  function modButton(m) {
    const b = rowButton(m.label, 'mod');
    b.dataset.id = m.id;
    let press = null; // { id, timer, long }
    const endPress = () => { if (press) clearTimeout(press.timer); press = null; };
    b.addEventListener('pointerdown', timed((ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      if (press) return;
      const p = { id: ev.pointerId, long: false, timer: 0, t: padNow() };
      p.alone = () => {
        p.long = true;
        sendSoft(softMods.alone(m.id), 'softkey');
        showModStates();
        if (selftest) console.log(`SELFTEST keyrow ${m.id} alone`);
      };
      window.Y2SoftKeys.pressTimer((timer) => { p.timer = timer; }, p.alone, () => performance.now());
      press = p;
    }));
    b.addEventListener('pointerup', timed((ev) => {
      if (!press || ev.pointerId !== press.id) return;
      const p = press;
      endPress();
      if (!p.long && padNow() - p.t >= window.Y2SoftKeys.LONG_MS) p.alone(); // the page was busy
      if (p.long) return;
      sendSoft(softMods.tap(m.id), 'softkey');
      showModStates();
      if (selftest) console.log(`SELFTEST keyrow ${m.id} ${softMods.state(m.id)}`);
      modDuringComposition();
    }));
    b.addEventListener('pointercancel', endPress);
    b.addEventListener('contextmenu', (ev) => ev.preventDefault()); // a long press must not open a menu
    // From a keyboard (Enter or Space on the focused button; pointer taps are handled above)
    b.addEventListener('click', (ev) => {
      ev.stopPropagation();
      if (ev.detail !== 0) return;
      sendSoft(softMods.tap(m.id), 'softkey');
      showModStates();
      modDuringComposition();
    });
    modButtons.set(m.id, b);
    return b;
  }

  function keyButton(k) {
    const b = rowButton(k.label);
    b.dataset.id = k.id;
    b.addEventListener('pointerdown', (ev) => { ev.preventDefault(); ev.stopPropagation(); });
    b.addEventListener('click', (ev) => {
      ev.stopPropagation();
      sendSoft(k.combo ? softMods.combo(k.combo) : softMods.press(k.code, false), 'softkey');
      showModStates();
    });
    return b;
  }

  function renderKeyrow() {
    keyrow.textContent = '';
    modButtons.clear();
    for (const m of keyset.mods) keyrow.appendChild(modButton(m));
    // The other page (Home, End, PgUp, PgDn, Del, F1 to F12 / back to Esc, Tab and the arrows). Right after the
    // modifiers, so that it is on screen even when the row is wider than the screen
    const more = rowButton(keyPage === 0 ? '\u2026' : '\u2190\u2026', 'more');
    const moreLabel = keyPage === 0 ? msg('More keys') : msg('Back to the first keys');
    more.setAttribute('aria-label', I.t(moreLabel.key));
    more.addEventListener('pointerdown', (ev) => { ev.preventDefault(); ev.stopPropagation(); });
    more.addEventListener('click', (ev) => {
      ev.stopPropagation();
      keyPage = 1 - keyPage;
      renderKeyrow();
      if (selftest) console.log('SELFTEST keyrow page ' + keyPage);
    });
    // Over the device's keyboard: to the own keyboard (its ⌨ key leads back)
    const own = rowButton('\u21C4\u2328', 'own');
    own.dataset.id = 'own';
    own.setAttribute('aria-label', I.t('Own keyboard'));
    own.addEventListener('pointerdown', (ev) => { ev.preventDefault(); ev.stopPropagation(); });
    own.addEventListener('click', (ev) => {
      ev.stopPropagation();
      if (!openOwnKeyboard()) showToast(msg('No room for the own keyboard in this window'), TOAST_MS, 'softkey');
      if (selftest) console.log('SELFTEST keyrow own keyboard=' + nbOn);
    });
    keyrow.appendChild(own);
    keyrow.appendChild(more);
    for (const k of keyset.pages[keyPage]) keyrow.appendChild(keyButton(k));
    keyrow.scrollLeft = 0;
    showModStates();
  }

  // "Once" modifiers end when something outside the row (and the notebook layout's own keyboard and the person's own
  // buttons, which use them) is touched (a tap on the video or the trackpad is not meant to be Ctrl+tap)
  document.addEventListener('pointerdown', (ev) => {
    if (!softMods || keyrow.contains(ev.target) || ev.target.closest &&
        ev.target.closest('#nb-kbd, #sc-bar button, #nb-esc, #nb-bar .fkey, #nb-bar .own')) return; // (what is a key in the touch bar)
    if (softMods.dropOnce()) showModStates();
  }, true);

  // "Key row: also without the keyboard"
  keyrowOn = storedBool(KEYROW_KEY) ?? false;
  keyrowBox.checked = keyrowOn;
  keyrowBox.addEventListener('change', () => {
    keyrowOn = keyrowBox.checked;
    try { localStorage.setItem(KEYROW_KEY, keyrowOn ? '1' : '0'); } catch (_) { /* kept in memory only */ }
    queueLayout();
    if (selftest) console.log('SELFTEST keyrow shown without keyboard=' + keyrowOn);
  });
  I.onChange(() => { if (keyset) renderKeyrow(); }); // labels that are messages
  keyrowReady = true;
  buildKeyrow();

  // ---------------- Notebook layout (Duo stage 2, 2026-12-22) ----------------
  // When the screen is split in two, top and bottom (a folded iPhone Duo reporting two viewport segments, or the HUD
  // switch "Notebook"), the video goes in the top part and the bottom part holds the HUD bar, an own keyboard and a
  // trackpad (web/layout.js, web/softkeys.js padKeys and createKeyPad, web/touch.js createTrackpad).
  //   - Keys are sent when the finger lifts (three fingers touching the keyboard at once are a trackpad gesture
  //     instead, G2); Backspace, the arrows and the like repeat while held. Modifiers are those of the key row (the
  //     same state machine: once, locked, alone)
  //   - The trackpad moves a pointer by how far the fingers slide and sends its position as the video's touch does
  //     (normalized coordinates); the host cursor is drawn there
  //   - The ⌨ key switches to the iOS keyboard (Japanese with the device's IME): the input field takes the focus, and
  //     the F1 layout applies until the iOS keyboard closes
  const nbKbd = $('nb-kbd');
  const nbPad = $('nb-pad');
  const nbBox = $('nb-on');
  const nbRatioSel = $('nb-ratio');
  const nbStatus = $('st-nb');
  const NB_KEY = 'y2-remote.notebook';
  const NB_RATIO_KEY = 'y2-remote.notebook.ratio';
  const PAD_GAIN = 1.6;      // host px per CSS px of finger movement, before acceleration
  const PAD_ACCEL = 0.06;    // extra gain per CSS px of a single movement (a quick slide goes further)
  const PAD_ACCEL_MAX = 2.5;
  let padRows = null;        // Y2SoftKeys.padKeys
  let padSig = '';
  let padFit = '';           // the size the labels were fitted to (fitPadLabels)
  const padTouches = new Map(); // pointer id -> 'kbd' | 'pad' (a keyboard finger becomes 'pad' in a G2 gesture)

  try { nbOn = localStorage.getItem(NB_KEY) === '1'; } catch (_) { /* private mode */ }
  try {
    const r = parseFloat(localStorage.getItem(NB_RATIO_KEY) || '');
    if (r >= 0.5 && r <= 0.7) nbRatio = r;
  } catch (_) { /* private mode */ }
  nbBox.checked = nbOn;
  nbRatioSel.value = String(nbRatio);
  nbBox.addEventListener('change', () => { setOwnKeyboard(nbBox.checked); });

  // The own keyboard and the switch in the settings are one state (nbOn). On two screens (segments) the own keyboard is
  // there without the switch; closed with a button, it stays away until it is asked for or the split is gone (nbClosed).
  // The keyboard used last, the own or the device's, is what the "Keyboard" button opens (kept on the device)
  const KB_LAST_KEY = 'y2-remote.keyboard.last'; // 'own' | 'ios' (the default)
  let kbLast = 'ios';
  let nbClosed = false;
  try { if (localStorage.getItem(KB_LAST_KEY) === 'own') kbLast = 'own'; } catch (_) { /* private mode */ }
  function noteKeyboard(k) {
    if (k === kbLast) return;
    kbLast = k;
    try { localStorage.setItem(KB_LAST_KEY, k); } catch (_) { /* private mode */ }
  }
  // auto: by web/autokbd.js, not by hand (then nothing is kept on the device)
  function setOwnKeyboard(on, auto) {
    nbOn = on;
    nbClosed = !on;
    nbBox.checked = on;
    if (!auto) {
      autoKbd.byHand(on);
      try { localStorage.setItem(NB_KEY, on ? '1' : '0'); } catch (_) { /* private mode */ }
      if (on) noteKeyboard('own');
    }
    queueLayout();
    if (selftest) console.log('SELFTEST notebook switch=' + on + (auto ? ' auto' : ''));
  }

  // The own keyboard that comes and goes by itself: the switch is kept on the device. The host is asked to say when a
  // text field has the focus only while it is on, and only where the keyboard has room. On two screens (segments) the
  // own keyboard is there all the time
  const nbAutoBox = $('nb-auto');
  const NB_AUTO_KEY = 'y2-remote.notebook.auto';
  try { nbAutoBox.checked = localStorage.getItem(NB_AUTO_KEY) === '1'; } catch (_) { /* private mode */ }
  // A tap right after the page moved by itself was aimed at what was there before (web/autokbd.js createGuard)
  const guard = window.Y2AutoKbd.createGuard({ now: () => performance.now(),
    drawn: (fn) => requestAnimationFrame(() => requestAnimationFrame(fn)) }); // the layout is done in the first one (queueLayout)
  // A click that no finger or mouse made (a screen reader, a key) has none that went up just before it, by the times of the
  // events or by when the page got to them (it can be busy between them). A count of 0 alone does not say so: a browser may
  // give that to a long press as well, so the click must also be elsewhere
  let lastUp = { type: '', id: 0, on: null, at: -Infinity, seen: -Infinity };
  const byPointer = (click) => (click.timeStamp - lastUp.at < 700 || performance.now() - lastUp.seen < 700) &&
    (click.detail !== 0 || lastUp.on.contains(click.target) || click.target.contains(lastUp.on));
  for (const t of ['pointerdown', 'pointermove', 'pointerup', 'pointercancel', 'click']) {
    window.addEventListener(t, (ev) => {
      if (t === 'pointerup') lastUp = { type: ev.pointerType, id: ev.pointerId, on: ev.target, at: ev.timeStamp, seen: performance.now() };
      let type = ev.pointerType, id = ev.pointerId;
      if (type === undefined && byPointer(ev)) ({ type, id } = lastUp); // a browser whose click does not say what made it
      if (type !== 'touch' && type !== 'pen') return;
      if (!guard.drops(t, id, ev.timeStamp, hudBar.contains(ev.target))) return;
      ev.preventDefault();
      ev.stopImmediatePropagation();
      if (selftest && t === 'pointerdown') console.log('SELFTEST tap dropped: the page has just moved');
    }, true);
  }
  // The clipboard row of the bar comes and goes with what is copied on the host, and moves the buttons below it
  // (it is hidden again and again while it is hidden: only a change counts). While it is there, "Download" can take the
  // place of "Copy to this device", and the other way round
  const clipShows = () => ($('clip-bar').hidden ? 'none' : ['clip-copy', 'clip-download'].filter((id) => !$(id).hidden).join(' '));
  let clipShown = clipShows();
  new MutationObserver(() => {
    if (clipShown === clipShows()) return;
    clipShown = clipShows();
    guard.moved('bar');
  }).observe($('clip-bar'), { attributes: true, attributeFilter: ['hidden'], subtree: true });
  autoKbd = window.Y2AutoKbd.create({
    show: () => {
      if (!window.Y2Layout.splitOf(null, true, nbRatio, window.innerWidth, window.innerHeight)) return false;
      setOwnKeyboard(true, true);
      guard.moved('all');
      return true;
    },
    hide: () => { if (nbOn) { setOwnKeyboard(false, true); guard.moved('all'); } },
    isOpen: () => !!nbActive || document.activeElement === sink,
    busy: () => ptr.b !== 0 || touchRec.count > 0 || padTouches.size > 0 || barPress.size > 0,
  });
  let autoAsked = false; // the last watch_field on this connection
  autoAsk = (fresh) => { // fresh: a new connection, which was not asked yet
    if (fresh) { autoAsked = false; autoKbd.again(); }
    const c = ch.control;
    const want = nbAutoBox.checked && !$('nb-auto-row').hidden;
    autoKbd.enable(want);
    if (want === autoAsked || !c || c.readyState !== 'open') return;
    c.send(JSON.stringify({ type: 'watch_field', active: want }));
    autoAsked = want;
  };
  nbAutoBox.addEventListener('change', () => {
    try { localStorage.setItem(NB_AUTO_KEY, nbAutoBox.checked ? '1' : '0'); } catch (_) { /* private mode */ }
    autoAsk(false);
  });
  // openOwnKeyboard shows it, in place of the device's keyboard if that is open. False: this window is too low for it
  function openOwnKeyboard() {
    if (!window.Y2Layout.splitOf(viewportSegments(), true, nbRatio, window.innerWidth, window.innerHeight)) return false;
    setOwnKeyboard(true);
    if (document.activeElement === sink) sink.blur();
    return true;
  }
  nbRatioSel.addEventListener('change', () => {
    const r = parseFloat(nbRatioSel.value);
    if (!(r >= 0.5 && r <= 0.7)) return;
    nbRatio = r;
    try { localStorage.setItem(NB_RATIO_KEY, String(r)); } catch (_) { /* private mode */ }
    padWindow = '';
    queueLayout();
  });

  // The keys, chosen in the settings and kept on the device for narrow and for wide windows (Y2Layout.widthClass). Not
  // chosen yet for one of them (null): as in the other. With the A+ / A− key of the strip: 'big', and back.
  //   'auto' (the default), 'mac-jp', 'mac-us'  the special keys where a Mac has them (softkeys.js macKeys): as the
  //          host's layout, or always the Japanese or the English one; in a narrow window with big letters
  //   'big'  the letters, the digits and symbols, and the function keys on pages (softkeys.js bigKeys)
  //   'full' the full keyboard (softkeys.js padKeys), the default until 0.2.0-rc.1
  const nbKeysSel = $('nb-keys');
  const nbKeysStatus = $('st-nbkeys');
  const nbSize = $('nb-size');
  const NB_KEYS_KEY = 'y2-remote.notebook.keys.'; // + narrow | wide
  const nbKeys = { narrow: null, wide: null };
  const NB_KEYS = ['auto', 'mac-jp', 'mac-us', 'big', 'full'];
  let keysDefault = 'auto'; // (the self-test has another one)
  const NB_BEFORE_KEY = 'y2-remote.notebook.before-big.'; // + narrow | wide
  const beforeBig = { narrow: null, wide: null }; // what A− goes back to, kept like the choice
  let bigPage = 'abc';   // the page of the big and the Mac's keys: 'abc' | 'num' | 'sym' | 'fn'
  let bigFrom = null;    // a finger is on a page key: the page shown before it
  let bigUsed = false;   // ... and another one has touched a key since
  let padRedrawn = null; // tells the key pad that the keys were drawn again
  let stripTop = 0;      // where the strip over the keys was then
  let stripCause = '';   // ... and what can move it without the person: the height of the bar, the shape of the picture
  let padWindow = '';    // the window's size when the keys were laid out last; '': the keyboard has just been opened
  let mapDrawnFor = '';  // the keys for which "Special keys" was drawn
  let padBig = false;    // the big keys are drawn
  let padMac = '';       // the Mac's keys are drawn: 'wide' or 'narrow'
  let padFlat = false;   // the rows are too low for arrows half as high
  let padUp = null;      // the up arrow above the down arrow
  try {
    for (const c of Object.keys(nbKeys)) {
      const v = localStorage.getItem(NB_KEYS_KEY + c);
      if (NB_KEYS.includes(v)) nbKeys[c] = v;
      const b = localStorage.getItem(NB_BEFORE_KEY + c);
      if (NB_KEYS.includes(b) && b !== 'big') beforeBig[c] = b;
    }
  } catch (_) { /* private mode */ }
  // The touch bar (web/touchbar.js; drawn in "Touch bar" below), kept on the device: whether it is there, and its items
  const NB_BAR_KEY = 'y2-remote.notebook.bar';
  let barOn = true;
  let barItems = window.Y2TouchBar.clean(null);
  let barKeys = null;    // the row of Esc and the F keys of the wide Mac keys, when the bar has it instead of them
  try {
    const v = JSON.parse(localStorage.getItem(NB_BAR_KEY) || 'null');
    if (v && typeof v === 'object') { barOn = v.on !== false; barItems = window.Y2TouchBar.clean(v.items); }
  } catch (_) { /* private mode, or broken */ }
  const nbWidth = () => window.Y2Layout.widthClass(window.innerWidth);
  const keysKind = () => nbKeys[nbWidth()] || nbKeys[nbWidth() === 'wide' ? 'narrow' : 'wide'] || keysDefault;
  const keysAreBig = () => keysKind() === 'big';
  const keysAreMac = () => !['big', 'full'].includes(keysKind());
  const nbTwelve = $('nb-12');
  const nbIos = $('nb-ios');
  for (const b of [nbTwelve, nbIos]) b.addEventListener('pointerdown', (ev) => ev.preventDefault());
  nbTwelve.addEventListener('click', () => attempt('notebook', () => { if (jaHook) jaHook.key({ kind: 'layout' }); }));
  nbIos.addEventListener('click', () => attempt('notebook', switchToIosKeyboard));
  function showKeysChoice() {
    const big = keysAreBig();
    nbKeysSel.value = keysKind();
    I.setText(nbKeysStatus, nbWidth() === 'wide' ? msg('(wide window)') : msg('(narrow window)'));
    nbSize.textContent = big ? 'A\u2212' : 'A+';
    nbSize.setAttribute('aria-label', big ? I.t('Smaller keys') : I.t('Big keys'));
    if (!$('tab-keymap').hidden && mapDrawnFor !== keysKind()) showKeyMap(); // (what these keys can have)
  }
  // Nothing kept: the big keys were chosen in a version before the Mac's keys, when A− led to the full keyboard
  const smallerKeys = () => beforeBig[nbWidth()] || beforeBig[nbWidth() === 'wide' ? 'narrow' : 'wide'] || 'full';
  function chooseKeys(v) {
    if (!NB_KEYS.includes(v)) return;
    if (v === 'big' && !keysAreBig()) beforeBig[nbWidth()] = keysKind();
    nbKeys[nbWidth()] = v;
    try {
      localStorage.setItem(NB_KEYS_KEY + nbWidth(), v);
      if (v === 'big' && beforeBig[nbWidth()]) localStorage.setItem(NB_BEFORE_KEY + nbWidth(), beforeBig[nbWidth()]);
    } catch (_) { /* private mode */ }
    bigPage = 'abc';
    showKeysChoice();
    padWindow = ''; // (the person did this, not the host: no tap is dropped)
    queueLayout();
    if (selftest) console.log(`SELFTEST notebook keys=${v} width=${nbWidth()}`);
  }
  nbKeysSel.addEventListener('change', () => chooseKeys(nbKeysSel.value));
  nbSize.addEventListener('pointerdown', (ev) => ev.preventDefault());
  nbSize.addEventListener('click', () => attempt('notebook', () => chooseKeys(keysAreBig() ? smallerKeys() : 'big')));
  showKeysChoice();

  // What the special keys do ("Special keys…" in the Settings tab; softkeys.js mapKeys), kept on the device for each OS
  // of a host. It changes only which keys this keyboard sends, not those of the key row or of a real keyboard
  const NB_MAP_KEY = 'y2-remote.notebook.map.'; // + windows | linux | macos
  const keyMaps = {};
  for (const os of ['windows', 'linux', 'macos']) {
    let v = null;
    try { v = JSON.parse(localStorage.getItem(NB_MAP_KEY + os) || 'null'); } catch (_) { /* none, or broken */ }
    keyMaps[os] = window.Y2SoftKeys.cleanKeyMap(v);
  }
  const keyMap = () => keyMaps[window.Y2SoftKeys.osOf(hostPlatform)];
  // what of the host decides which keys are drawn ('' before the first connection: nobody aims at those keys yet)
  const padHost = () => (hostPlatform ? window.Y2SoftKeys.osOf(hostPlatform) + ' ' + window.Y2KeyInput.hostLayout() : '');

  // What a slide on the keys does (2026-12-28), kept on the device: it moves the pointer ('pointer', the default), or
  // types a word ('words', swipe typing; the keys are the trackpad while Space is held then). nbGain: under the keys is
  // nothing ('none', the default: the keys are taller), a low bar, with taller keys ('keys') or a larger video ('video'),
  // or the trackpad as high as before ('pad'). padGone: nothing is there now. Where a slide on the keys does nothing, the
  // strip over them is the trackpad then (web/touchbar.js 'pad'), or Space held (keysFaceNow)
  const nbFaceSel = $('nb-face');
  const nbGainSel = $('nb-gain');
  const NB_FACE_KEY = 'y2-remote.notebook.face';
  const NB_GAIN_KEY = 'y2-remote.notebook.gain';
  let nbFace = 'pointer';
  let nbGain = 'none';
  let padGone = false;
  const cleanGain = (v) => (['keys', 'video', 'pad'].includes(v) ? v : 'none');
  const slidIds = new Set(); // the fingers that touched the keys and are on the trackpad now
  // How long taps click after a slide (AFTER_SLIDE_MS in web/touch.js), on this device
  const nbAfterSel = $('nb-after');
  const NB_AFTER_KEY = 'y2-remote.notebook.after';
  const AFTER = window.Y2Touch.AFTER_SLIDE_MS;
  const cleanAfter = (v) => (typeof v === 'string' && Object.hasOwn(AFTER, v) ? v : 'normal');
  let nbAfter = 'normal';
  // "Until ⌨ is pressed" needs a ⌨ that can be pressed: where the trackpad (or the strip) is too low for the buttons, it is
  // the usual time
  const CLICK_BAR_MIN = 40, CLICK_STRIP_MIN = 26; // CSS px
  const clickBarLow = () => (padGone ? sugEl.clientHeight < CLICK_STRIP_MIN : nbPad.clientHeight < CLICK_BAR_MIN);
  const afterNow = () => (nbAfter === 'stay' && clickBarLow() ? 'normal' : nbAfter);
  const afterSlide = window.Y2Touch.createAfterSlide({ now: padNow, clock: () => performance.now(), keep: () => AFTER[afterNow()] });
  try { nbAfter = cleanAfter(localStorage.getItem(NB_AFTER_KEY)); } catch (_) { /* private mode */ }
  nbAfterSel.value = nbAfter;
  nbAfterSel.addEventListener('change', () => {
    nbAfter = cleanAfter(nbAfterSel.value);
    try { localStorage.setItem(NB_AFTER_KEY, nbAfter); } catch (_) { /* private mode */ }
    padReset();
  });
  try {
    if (localStorage.getItem(NB_FACE_KEY) === 'words') nbFace = 'words';
    nbGain = cleanGain(localStorage.getItem(NB_GAIN_KEY));
  } catch (_) { /* private mode */ }
  nbFaceSel.value = nbFace;
  nbGainSel.value = nbGain;
  nbFaceSel.addEventListener('change', () => {
    nbFace = nbFaceSel.value === 'words' ? 'words' : 'pointer';
    try { localStorage.setItem(NB_FACE_KEY, nbFace); } catch (_) { /* private mode */ }
    padReset();
    queueLayout();
    if (selftest) console.log('SELFTEST notebook face=' + nbFace);
  });
  nbGainSel.addEventListener('change', () => {
    nbGain = cleanGain(nbGainSel.value);
    try { localStorage.setItem(NB_GAIN_KEY, nbGain); } catch (_) { /* private mode */ }
    padWindow = '';
    queueLayout();
  });
  // On the 12 keys a slide is a flick, so there it is Space held as well
  function keysFace() { return nbFace === 'words' || (jaHook && jaHook.padMode() === 'flick') ? 'space' : 'slide'; }
  // The keys only type where a finger that slips would do harm: in a password field and on a lock screen (a key missing),
  // in the key input field, and with a modifier on (a click with Shift or Ctrl). The trackpad below them stays
  const secretScene = () => typeof scene === 'string' && scene !== 'normal';
  function keysOnlyType() {
    return secretScene() || document.activeElement === kf.input || !!softMods && softMods.active();
  }
  // ... and where there is none below them, Space held is the way then, except where a space could be missing in a password
  function keysFaceNow() {
    const f = keysFace();
    return f === 'slide' && keysOnlyType() ? (padGone && !secretScene() ? 'space' : 'apart') : f;
  }
  // endSlides: from now on the keys only type, for the fingers that are on them as well (one that rests there after its slide
  // does nothing more, and another one beside it types). What was held down for them is let go, and it stays so afterwards
  function endSlides() {
    afterSlide.end();
    afterMore = 0;
    clickMore = -Infinity;
    if (!clickApart) clickBarReset();
    for (const id of [...slidIds]) {
      slidIds.delete(id);
      padTouches.delete(id);
      padPoints.delete(id);
      trackpad.cancel(id);
    }
  }
  // The window got lower while the keys waited for ⌨, and there is no ⌨ any more: they type again, and show it
  function endWithoutBar() {
    if (afterSlide.left() !== Infinity || afterNow() === 'stay') return;
    afterSlide.end();
    paleOver();
  }
  // The keys are pale while a touch on them goes to the trackpad
  let spaceHeld = false;
  let paleTimer = null;
  function showPale() {
    clearTimeout(paleTimer);
    if (keysOnlyType()) endSlides();
    const left = afterSlide.left();
    const points = slidIds.size > 0 || left > 0;
    nbKbd.classList.toggle('as-pad', spaceHeld || points || (clickHeld !== 0 && !keysOnlyType()));
    showClickBar(points, left);
    const next = Math.min(left > 0 ? left : Infinity, clickMore > performance.now() ? clickMore - performance.now() : Infinity);
    if (next < Infinity) paleTimer = setTimeout(paleOver, next + 1);
  }
  // When the time is up, a frame around the keys lights up for a moment: from now on they type
  function paleOver() {
    const was = nbKbd.classList.contains('as-pad');
    showPale();
    if (!was || nbKbd.classList.contains('as-pad') || keysOnlyType()) return;
    nbKbd.animate([{ boxShadow: 'inset 0 0 0 3px #9cf' }, { boxShadow: 'inset 0 0 0 3px transparent' }], { duration: 500 });
    if (selftest) console.log('SELFTEST notebook keys-again');
  }
  // The mouse buttons on the trackpad below the keys, while a tap on the keys clicks. After a click the keys type again,
  // but the buttons stay for a while (clickMore): they are no keys, so nothing typed can hit them. Once they are gone,
  // the trackpad takes no touch where they were for CLICK_GONE_MS: it would be a left click in place of the button aimed at
  const nbClick = $('nb-click');
  const nbLeft = $('nb-left');
  const CLICK_GONE_MS = 400;
  let clickHeld = 0;             // the button held there (bits as in sendButtons),
  let clickBy = null;            // and the finger that holds it: once it was let go, that finger does nothing more
  let clickApart = false;        // it was pressed while the keys only typed (in the strip, where no trackpad is below them)
  let clickMore = -Infinity;     // the buttons stay until then
  let clickGone = -Infinity;     // when they went away,
  let clickBottom = 0;           // and how far down they were (they are as wide as the trackpad)
  let clickLine = null, clickEnds = 0; // the line of the time left, and when it ends
  function showClickBar(points, left) {
    const now = performance.now();
    const on = (!keysOnlyType() && (points || clickHeld !== 0 || clickMore > now)) || (padGone && spaceHeld);
    if (nbClick.hidden === on) {
      if (!on) { clickGone = now; clickBottom = nbClick.getBoundingClientRect().bottom; }
      nbClick.hidden = !on;
      if (selftest) console.log('SELFTEST notebook click-bar=' + on);
      if (barRefresh) barRefresh(); // they are in the touch bar as well
    }
    const ends = left > 0 && left < Infinity ? now + left : 0;
    if (Math.abs(ends - clickEnds) < 5) return;
    clickEnds = ends;
    if (clickLine) clickLine.cancel();
    nbLeft.hidden = !ends;
    clickLine = ends ? nbLeft.animate([{ transform: 'scaleX(1)' }, { transform: 'scaleX(0)' }], { duration: left, fill: 'forwards' }) : null;
  }
  function clickBarDown(ev, b) {
    noteAfter(b === 1 ? 'left' : b === 2 ? 'right' : 'keys');
    if (b === 0) { // back to typing
      clickBarReset(); // (should the lift of a button be lost)
      afterSlide.end();
      clickMore = -Infinity;
      showPale();
      return;
    }
    if (clickHeld) return; // one at a time
    clickHeld = b;
    clickBy = ev.pointerId;
    clickApart = keysOnlyType();
    padTouches.set(ev.pointerId, 'click');
    ev.target.closest('button').classList.add('down');
    sendMotionNow();
    sendButtons(b);
    lastPointerType = 'touch';
    showPale();
  }
  function clickBarReset() {
    for (const b of nbEl.querySelectorAll('#nb-click .down, #nb-bar .click.down')) b.classList.remove('down');
    if (!clickHeld) return;
    clickHeld = 0;
    clickBy = null;
    clickApart = false;
    sendButtons(0);
  }
  function clickBarUp(id) {
    if (id !== clickBy) return;
    const apart = clickApart;
    sendMotionNow();
    clickBarReset();
    // A click was made: what follows is typing, unless the person chose to switch back themselves
    const after = afterNow();
    if (after !== 'stay' && !apart) {
      afterSlide.end();
      clickMore = performance.now() + AFTER[after];
    }
    showPale();
  }
  // For "Save diagnostics": what came next after a slide, and when (never which key), to see whether the time is right
  const AFTER_NOTES = 30;
  let afterNotes = [];
  let afterFrom = -Infinity; // when the pointer was last moved on the keys
  let afterMore = 0;         // only the first few touches after it: more would tell how much is typed
  function noteAfter(what) {
    const ms = Math.round(performance.now() - afterFrom);
    if (ms > 10000 || keysOnlyType() || afterMore <= 0) return;
    afterMore--;
    // keep, the time chosen, tells a touch just before the keys typed again from one just after (0: until ⌨)
    afterNotes.push({ ms, what, keep: afterNow() === 'stay' ? 0 : AFTER[afterNow()] });
    if (afterNotes.length > AFTER_NOTES) afterNotes = afterNotes.slice(-AFTER_NOTES);
  }

  function viewportSegments() {
    const vp = window.viewport;
    return vp && vp.segments ? Array.from(vp.segments) : null;
  }
  function notebookSplit() {
    const split = window.Y2Layout.splitOf(viewportSegments(), nbOn, nbRatio, window.innerWidth, window.innerHeight);
    if (!split) nbClosed = false; // folded again, it is there by itself
    return nbClosed ? null : split;
  }

  // showNotebook shows or hides the bottom part. Leaving it releases anything held (fingers on the keyboard or the
  // trackpad, locked modifiers) so that nothing stays pressed on the host
  function showNotebook(split) {
    const was = nbActive;
    nbActive = split;
    if ((was && was.top.height) !== (split && split.top.height)) fit.changed();
    nbEl.hidden = !split;
    const st = split ? (split.source === 'segments' ? msg('On (two screens)') : msg('On')) : msg('Off');
    I.setText(nbStatus, st);
    if (!!was !== !!split) {
      padReset();
      bigPage = 'abc';
      bigFrom = null;
      padWindow = '';
      if (!split && softMods && softMods.heldBits()) releaseAll('notebook layout left');
      if (selftest) console.log('SELFTEST notebook ' + (split ? 'on source=' + split.source : 'off'));
      if (sugRefresh) sugRefresh();
      showKeyboardButton();
    }
  }

  const PAD_GONE_GAP = 4; // CSS px under the keys, where nothing else is there
  const FLAT_ROW = 44; // CSS px: in lower rows, up and down are beside each other instead of half as high
  function layoutNotebook(split) {
    showKeysChoice();
    if (padSig !== padWant()) renderPadKeys();
    const open = !hudDetails.hidden;
    hud.dataset.layout = 'notebook';
    hud.classList.toggle('details-float', open); // the details float over the video, above the bar
    hud.style.maxHeight = '';
    hudDetails.style.maxHeight = '';
    hud.style.left = '0px';
    hud.style.width = window.innerWidth + 'px';
    // in portrait the side safe areas are only at the top (the clock, the camera): the bottom part uses the whole width
    const portrait = window.innerHeight >= window.innerWidth;
    hud.classList.toggle('nb-full', portrait);
    nbEl.classList.toggle('nb-full', portrait);
    // the top part is no higher than the video (manual split); the rest goes to the keyboard and the trackpad
    split = window.Y2Layout.fitStage(split, window.innerWidth, videoAspect());
    const stripH = window.Y2Layout.stripHeight(barOn, split, hud.offsetHeight);
    sugEl.classList.toggle('high', stripH === window.Y2Layout.BAR_H);
    const p = window.Y2Layout.notebookLayout(split, window.innerWidth, hud.offsetHeight, stripH, padBig,
      nbGain === 'pad' ? null : nbGain,
      // (no key is where the home indicator takes the finger; a low bar may be: style.css, 6px without a safe area)
      nbGain === 'none' ? Math.max(PAD_GONE_GAP, parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--y2-sa-bottom')) || 0)
        : parseFloat(getComputedStyle(nbEl).paddingBottom) + parseFloat(getComputedStyle(nbPad).marginBottom) - 6,
      !!barKeys);
    if (padGone !== p.padGone) {
      padGone = p.padGone;
      nbEl.classList.toggle('no-pad', padGone);
      (padGone ? sugEl : nbClick).prepend(nbLeft); // the line of the time left is where the buttons are
      if (padReset) padReset();
      nbLeft.hidden = !clickEnds;
      if (barRefresh) barRefresh();
    }
    for (const [el, r] of [[stage, p.stage]]) {
      el.style.left = r.left + 'px';
      el.style.top = r.top + 'px';
      el.style.width = r.width + 'px';
      el.style.height = r.height + 'px';
      el.style.right = 'auto';
      el.style.bottom = 'auto';
    }
    hud.style.top = p.bar.top + 'px';
    hud.style.maxHeight = p.bar.height + 'px';
    hudDetails.style.maxHeight = Math.max(0, p.stage.height - 8) + 'px';
    nbEl.style.top = p.strip.top + 'px';
    nbEl.style.height = (p.strip.height + p.keyboard.height + p.pad.height) + 'px';
    sugEl.style.height = p.strip.height + 'px';
    nbKbd.style.height = p.keyboard.height + 'px';
    nbKbd.style.setProperty('--row-h', p.keyboard.rowH + 'px');
    if (padFlat !== p.keyboard.rowH < FLAT_ROW) {
      padFlat = !padFlat;
      if (padMac === 'wide') {
        renderPadKeys();
        // the arrows and the end of Space moved, and not because the person opened the keyboard or turned the device: the
        // host's picture can have another shape
        if (padWindow === window.innerWidth + 'x' + window.innerHeight) guard.moved('all');
      }
    }
    // A row came into the bar, or went (it grows over the picture, or moves the strip and the keys), or the host's picture
    // has another shape and they moved. (What the person chose for the keys moves them as well, but changes neither.)
    const size = window.innerWidth + 'x' + window.innerHeight, cause = p.bar.height + ' ' + videoAspect();
    if (padWindow === size && cause !== stripCause && (p.strip.top !== stripTop || p.bar.height !== parseInt(stripCause, 10))) guard.moved('all');
    stripTop = p.strip.top;
    stripCause = cause;
    padWindow = size;
    endWithoutBar();
    fitPadLabels();
    const state = `layout=notebook details=${open ? 'open' : 'closed'} stage=${p.stage.width}x${p.stage.height}+${p.stage.top} strip=${p.strip.height} keyboard=${p.keyboard.height} pad=${p.pad.height} source=${split.source}`;
    if (state !== hudState) {
      hudState = state;
      if (view.s !== 1) applyView();
      if (selftest) console.log('SELFTEST hud ' + state);
    }
  }

  // ---- the own keyboard ----
  // What the Japanese input makes of these keys, shown on the big keys while it is in use (web/romaji.js)
  const JA_PUNCT = { ',': '\u3001', '.': '\u3002', '-': '\u30fc', '[': '\u300c', ']': '\u300d', '/': '\u30fb' };
  function padLabel(k) {
    const shifted = softMods && softMods.state('shift') !== 'off' && k.shiftLabel;
    const l = shifted ? k.shiftLabel : k.label;
    if ((padBig || padMac === 'narrow') && k.kind === 'key' && JA_PUNCT[l] && jaHook && jaHook.active()) return JA_PUNCT[l];
    return I.text(l);
  }

  // which keys to draw: the 12-key layout while the Japanese input uses it (J2), else the big keys (their page) or the
  // full keyboard (the 12-key switch shown only while the Japanese input is on)
  function padWant() {
    const mode = jaHook ? jaHook.padMode() : 'qwerty';
    return keyrowSig + '|' + mode + (mode === 'flick' ? '' : `|${keysKind()} ${nbWidth()} ${bigPage} ${barOn} ${JSON.stringify(keyMap())}`);
  }

  function renderPadKeys() {
    padSig = padWant();
    const mode = jaHook ? jaHook.padMode() : 'qwerty';
    const flick = mode === 'flick';
    const big = !flick && keysAreBig();
    if (big !== padBig) { padBig = big; queueLayout(); } // the rows have another height
    padMac = !flick && keysAreMac() ? nbWidth() : '';
    const wide = big || padMac === 'narrow'; // few keys a row, with big labels
    // These leave the switches to the 12 keys and to the device's keyboard to the strip (Space stays wide)
    nbTwelve.hidden = !((big || padMac) && mode === 'qwerty-ja');
    nbIos.hidden = !(big || padMac);
    const symbols = window.Y2KeyChars && window.Y2KeyChars.SYMBOLS;
    const SK = window.Y2SoftKeys, layout = window.Y2KeyInput.hostLayout();
    padRows = flick ? window.Y2Flick.rows()
      : SK.mapKeys(big ? SK.bigKeys(hostPlatform, layout, symbols, bigPage)
        : padMac ? SK.macKeys(hostPlatform, layout, symbols, { shape: { 'mac-jp': 'jp', 'mac-us': 'us' }[keysKind()], narrow: padMac === 'narrow', page: bigPage, flat: padFlat })
          : SK.padKeys(hostPlatform, layout, symbols), keyMap(), hostPlatform);
    const hadBar = !!barKeys;
    barKeys = barOn && padMac === 'wide' ? padRows[0] : null;
    if (barKeys) padRows = padRows.slice(1);
    if (hadBar !== !!barKeys) queueLayout(); // one row more or less
    nbKbd.textContent = '';
    nbKbd.classList.toggle('flick', flick);
    nbKbd.classList.toggle('big', wide);
    nbKbd.style.setProperty('--units', String(big ? SK.BIG_UNITS : padMac === 'narrow' ? SK.MAC_NARROW_UNITS : SK.PAD_UNITS));
    padButtons.clear();
    padUp = null;
    padRows.forEach((row, n) => {
      const i = barKeys ? n + 1 : n;
      const r = document.createElement('div');
      let halves = null; // the up and the down arrow, one above the other
      const units = wide || (!flick && i >= 1 && (i <= 4 || padMac !== '')); // on one scale: the digits to Z (padKeys), or all
      r.className = 'nb-row' + (flick ? ' flick' : units ? ' units' : i === 0 ? ' fn' : '');
      for (const k of row) {
        if (k.kind === 'layout' && !flick && mode !== 'qwerty-ja') continue; // the 12-key switch: Japanese only
        if (k.kind === 'gap') {
          const g = document.createElement('span');
          g.className = 'gap';
          g.dataset.near = k.near;
          g.style.setProperty('--u', String(k.w));
          r.appendChild(g);
          continue;
        }
        const b = document.createElement('button');
        b.type = 'button';
        b.tabIndex = -1; // keys are pressed with fingers; the focus stays where it is
        b.dataset.id = k.id;
        b.className = k.kind + (k.tall ? ' tall' : '') + (wide && k.kind === 'key' && (i === 0 || [...I.text(k.label)].length > 1) ? ' small' : '');
        if (units) b.style.setProperty('--u', String(k.w));
        else b.style.flexGrow = String(k.w);
        b.textContent = padLabel(k);
        if (k.kind === 'ios') b.setAttribute('aria-label', I.t('iOS keyboard'));
        if (k.code === 'Space') b.setAttribute('aria-label', I.t('Space'));
        if (flick && k.code === 'Space') b.textContent = I.t('Space');
        if (k.kind === 'layout') b.setAttribute('aria-label', flick ? I.t('QWERTY keys') : I.t('12-key layout'));
        if (k.kind === 'kmod') b.setAttribute('aria-label', I.t('Voiced or small kana'));
        if (k.kind === 'none') b.setAttribute('aria-hidden', 'true');
        if (k.code === 'CapsLock') b.setAttribute('aria-label', 'Caps Lock');
        b._key = k;
        padButtons.set(k.id, b);
        if (k.part === 'top') {
          halves = document.createElement('span');
          halves.className = 'halves';
          halves.style.setProperty('--u', String(k.w));
          r.appendChild(halves);
          padUp = b;
        }
        (k.part ? halves : r).appendChild(b);
      }
      nbKbd.appendChild(r);
    });
    if (padRedrawn) padRedrawn();
    showPadMods();
    if (jaHook) jaHook.showKey();
    padFit = '';
    fitPadLabels();
    if (barRefresh) barRefresh();
  }

  // The label of a key and the room for it: [label width, label height, room across, room down]
  const padRange = document.createRange();
  function padLabelRoom(b) {
    padRange.selectNodeContents(b);
    const t = padRange.getBoundingClientRect();
    // (2: its padding; a tall key's label stands in the column that runs through both rows)
    return [t.width, t.height, b.clientWidth - 2 - (b._key.tall ? b._notch + 2 : 0), b.clientHeight];
  }

  // The outline of the keys over two rows, from their size now
  const PAD_GAP = 3, PAD_RADIUS = 5; // px (style.css: .nb-row)
  function shapeTallKeys() {
    for (const b of padButtons.values()) {
      const k = b._key;
      if (!k.tall) continue;
      const r = b.getBoundingClientRect();
      b._notch = (r.width + PAD_GAP) * (1 - k.tall / k.w);
      const path = (inset) => `path("${window.Y2SoftKeys.tallKeyPath(r.width, r.height, (r.height - PAD_GAP) / 2, b._notch, PAD_RADIUS, inset)}")`;
      b.style.setProperty('--notch', b._notch + 'px');
      b.style.setProperty('--shape', path(0));
      b.style.setProperty('--face', path(1));
    }
  }

  // fitPadLabels makes the labels fit their keys: smaller, down to PAD_LABEL_MIN on one line, then on two lines.
  // Done again when the keys were drawn again or have another size
  const PAD_LABEL_MIN = 9, PAD_LABEL_WRAP_MIN = 6;
  function fitPadLabels() {
    if (!nbActive || nbEl.hidden) return;
    const sig = nbKbd.clientWidth + 'x' + nbKbd.style.getPropertyValue('--row-h');
    if (sig === padFit) return;
    padFit = sig;
    shapeTallKeys();
    for (const b of padButtons.values()) {
      b.style.fontSize = '';
      b.classList.remove('wrap');
      const base = parseFloat(getComputedStyle(b).fontSize);
      const [w, , room] = padLabelRoom(b);
      if (w <= room) continue;
      const size = Math.floor(2 * base * room / w) / 2;
      const one = [...b.textContent].length < 2; // a wide sign (the Mac's Backspace)
      if (size >= PAD_LABEL_MIN || one) { b.style.fontSize = size + 'px'; continue; }
      b.classList.add('wrap');
      for (let s = base; s >= PAD_LABEL_WRAP_MIN; s -= 0.5) {
        b.style.fontSize = s + 'px';
        const [w2, h2, rw, rh] = padLabelRoom(b);
        if (w2 <= rw && h2 <= Math.min(rh, 2.6 * s)) break;
      }
    }
  }

  // Modifier states (shared with the key row) and the labels that change with Shift
  function showPadMods() {
    for (const b of padButtons.values()) {
      const k = b._key;
      if (k.kind === 'mod') {
        const st = softMods ? softMods.state(k.mod) : 'off';
        b.dataset.state = st;
        b.setAttribute('aria-pressed', st === 'off' ? 'false' : 'true');
      } else if (k.shiftLabel) {
        b.textContent = padLabel(k);
      }
    }
  }

  function sendPadKey(k, src) {
    if (!softMods) return;
    if (barSelect) barSelect(window.Y2TouchBar.selects(k.code, ['ctrl', 'shift', 'alt', 'meta'].filter((m) => softMods.state(m) !== 'off'), window.Y2SoftKeys.osOf(hostPlatform)));
    if (k.combo) sendSoft(softMods.combo(k.combo), src);
    else sendSoft(softMods.press(k.code, !!k.shift), src);
    showModStates();
    showPadMods();
  }

  // The pages of the big keys. A page key shows its page as soon as it is touched. Lifted there, the page stays;
  // lifted after sliding to a key, that key is typed and the page before it comes back (one digit or symbol without a
  // second tap). Held while another finger touches a key, the page before it comes back, too, whichever of the two lifts
  // first. Swipe typing starts on letters only, so the two do not meet. The modifiers stay as they are.
  const PAGE_SLIDE_PX = 24;
  let bigTouch = null; // where the finger touched the page key
  function showBigPage(p) {
    bigPage = p;
    renderPadKeys();
    if (selftest) console.log('SELFTEST notebook page=' + p);
  }
  function pageKeyUp(a) {
    const from = bigFrom;
    bigFrom = null;
    if (bigUsed && from) { showBigPage(from); return; } // it was held for the keys of another finger
    if (a.x === undefined || !bigTouch || Math.hypot(a.x - bigTouch.x, a.y - bigTouch.y) < PAGE_SLIDE_PX) return;
    const b = (document.elementFromPoint(a.x, a.y) || nbEl).closest('#nb-kbd button');
    if (!b || b._key.kind !== 'key') return;
    padTyped(b._key);
    if (from) showBigPage(from);
  }

  // a key of the own keyboard that sends itself
  function padTyped(k) {
    if (jaHook && jaHook.key(k)) return;
    sugBeforeKey(k);
    sendPadKey(k, 'notebook');
    sugShow();
  }

  // The guide of a flick key (J2): its kana in a cross over the key while the finger is on it, the one the finger
  // points to now marked (as on the iOS keyboard). Fixed over the page and kept inside the window
  const flickGuide = document.createElement('div');
  flickGuide.id = 'nb-flick';
  flickGuide.hidden = true;
  flickGuide.setAttribute('aria-hidden', 'true');
  const flickCells = {};
  for (const d of ['c', 'l', 'u', 'r', 'd']) {
    const c = document.createElement('span');
    c.dataset.dir = d;
    flickGuide.appendChild(c);
    flickCells[d] = c;
  }
  document.body.appendChild(flickGuide);
  function showFlickGuide(key, dir) {
    const b = padButtons.get(key.id);
    if (!b || !key.chars) { flickGuide.hidden = true; return; }
    const r = b.getBoundingClientRect();
    const s = Math.max(28, Math.min(r.width, r.height)); // one cell
    const cx = Math.min(Math.max(r.left + r.width / 2, 1.5 * s), window.innerWidth - 1.5 * s);
    const cy = Math.min(Math.max(r.top + r.height / 2, 1.5 * s), window.innerHeight - 1.5 * s);
    flickGuide.style.setProperty('--cell', s + 'px');
    flickGuide.style.left = (cx - 1.5 * s) + 'px';
    flickGuide.style.top = (cy - 1.5 * s) + 'px';
    const D = window.Y2Flick.DIRS;
    for (const d of D) {
      const ch = key.chars[D.indexOf(d)] || '';
      flickCells[d].textContent = ch;
      flickCells[d].hidden = !ch;
      flickCells[d].classList.toggle('on', d === dir);
    }
    flickGuide.hidden = false;
  }

  function onKeyPad(a) {
    autoKbd.typing();
    switch (a.t) {
      case 'press': {
        const b = padButtons.get(a.key.id);
        if (b) { b.classList.toggle('down', a.on); b.classList.remove('held'); }
        if (a.key.kind === 'page' && a.on) {
          bigFrom = bigPage;
          bigUsed = false;
          bigTouch = { x: a.x, y: a.y };
          showBigPage(a.key.page);
        } else if (a.on && a.key.kind !== 'none') {
          bigUsed = true;
        }
        if (a.key.flick) {
          if (a.on) showFlickGuide(a.key, 'c');
          else flickGuide.hidden = true;
        }
        break;
      }
      case 'flick':
        showFlickGuide(a.key, a.dir);
        if (selftest) console.log('SELFTEST flick dir=' + a.dir);
        break;
      case 'key':
        if (a.key.kind === 'page') { pageKeyUp(a); break; }
        if (a.key.kind === 'none') break; // switched off ("Special keys")
        if (jaHook && jaHook.key(a.key, a.dir)) break; // the Japanese input took it (J1, J2)
        if (a.key.kind === 'mod') {
          sendSoft(softMods.tap(a.key.mod), 'notebook');
          showModStates();
          showPadMods();
          if (selftest) console.log(`SELFTEST notebook mod ${a.key.mod} ${softMods.state(a.key.mod)}`);
          sugShow(); // empty while a modifier is on
        } else if (a.key.kind === 'ios') {
          switchToIosKeyboard();
        } else {
          sugBeforeKey(a.key);
          sendPadKey(a.key, 'notebook');
          sugShow();
        }
        break;
      case 'repeat':
        if (jaHook && jaHook.key(a.key)) break;
        sugBeforeKey(a.key);
        sendPadKey(a.key, 'notebook');
        sugShow();
        break;
      case 'swipe':
        onSwipe(a);
        break;
      case 'alone':
        if (jaHook) jaHook.commitNow();
        sugTracker.clear(); // a modifier pressed alone (the input source switch and the like)
        sendSoft(softMods.alone(a.key.mod), 'notebook');
        showModStates();
        showPadMods();
        sugShow();
        break;
      case 'hold': { // sliding from here drags; lifted, it is the key
        const b = padButtons.get(a.key.id);
        if (b) b.classList.add('held');
        break;
      }
      case 'pad': // Space is held, or no longer
        spaceHeld = a.on;
        showPale();
        if (selftest) console.log('SELFTEST notebook space-pad=' + a.on);
        break;
      case 'slide': // by the finger that holds Space, while no other finger is on the trackpad
        if (trackpad.size() === 0) onTrackpad({ t: 'move', dx: a.dx, dy: a.dy });
        break;
      case 'cancel': // the finger on a page key was taken away: the page stays
        bigFrom = null;
        break;
      case 'gesture':
        if (bigFrom) { showBigPage(bigFrom); bigFrom = null; } // one of them had touched a page key
        // the fingers are a trackpad gesture now: hand them over with their current positions
        for (const id of a.ids) {
          padTouches.set(id, 'pad');
          if (a.slid) slidIds.add(id);
          const p = padPoints.get(id);
          if (p) trackpad.down(id, p.x, p.y, a.slid ? (a.drag ? 'drag' : 'slid') : undefined);
        }
        if (a.slid) { afterSlide.end(); showPale(); }
        if (selftest) console.log('SELFTEST notebook keyboard gesture fingers=' + a.ids.length);
        break;
      default:
    }
  }
  const keyPad = window.Y2SoftKeys.createKeyPad({ emit: (a) => attempt('notebook', () => onKeyPad(a)), now: padNow, clock: () => performance.now(),
    dirOf: (dx, dy) => window.Y2Flick.dir(dx, dy), swipe: (key) => swipeKeySize(key),
    face: keysFaceNow });
  padRedrawn = () => keyPad.redrawn((key, id) => {
    const b = padButtons.get(key.id);
    if (!b || b._key.code !== key.code) return false;
    const r = b.getBoundingClientRect(), p = padPoints.get(id);
    // (a finger may have come down a little beside its key: the gaps, the upper arrow)
    if (p && (p.x < r.left - r.width / 2 || p.x > r.right + r.width / 2)) return false;
    b.classList.add('down');
    return true;
  });

  // ---- Word suggestions (E1, 2026-12-22; web/suggest.js) ----
  // The strip between the HUD bar and the keyboard shows up to three words for the word typed on the own keyboard;
  // tapping one sends Backspace for each character typed and then the word and a space (as keys, src "suggest").
  // Nothing is replaced by itself. The word is only what this keyboard typed since the last break: any other input
  // (the trackpad, the video, the key row, a physical keyboard, the iOS keyboard, release_all) ends it, and so do the
  // arrows and the like, a scene change and leaving the layout.
  // Off (empty strip, no word kept) while: EN is off (for a Japanese input method on the host), the scene is not
  // normal (password field, lock screen, unknown), the key-input field or the iOS keyboard has the focus, a modifier is
  // on, or the dictionary is not loaded. Learning ("Learn words", off unless turned on) counts the words finished on
  // this keyboard in localStorage on this device; nothing of it is sent anywhere, nor kept in the diagnostics.
  const SG = window.Y2Suggest;
  const SUG_KEY = 'y2-remote.suggest';           // '0': EN off
  const SUG_LEARN_KEY = 'y2-remote.suggest.learn'; // '1': learning on
  // Until 0.1.0-rc.1 every finished word was learned, also those of a passphrase; that list is dropped
  const SUG_OLD_WORDS_KEY = 'y2-remote.suggest.words';
  const SUG_WORDS_KEY = 'y2-remote.suggest.words2'; // the learned words ({ lower -> { w, n } })
  const sugEn = $('nb-en');
  const sugButtons = [...sugEl.querySelectorAll('button.sug')];
  const sugLearnBox = $('sug-learn');
  const sugForget = $('sug-forget');
  const sugTracker = SG.createTracker();
  let sugOn = true;
  let sugLearn = false;
  let sugLearned = {};
  let sugDict = null;      // the parsed dictionary
  let sugDictUrl = '';     // from /api/session (dicts.en)
  let sugDictLoading = false;
  let sugDictCache = '';   // its Cache-Control (checked by the self-test)
  let sugShown = [];       // the words on the strip
  let sugSending = false;  // the strip is sending its own keys
  let swipeIndex = null;   // the dictionary's words by their key paths (swipe typing, below)
  let swipeLast = null;    // the word just swiped and the others it may have been: { word, others }
  try {
    sugOn = localStorage.getItem(SUG_KEY) !== '0';
    sugLearn = localStorage.getItem(SUG_LEARN_KEY) === '1';
    localStorage.removeItem(SUG_OLD_WORDS_KEY);
    if (sugLearn) sugLearned = SG.parseLearned(localStorage.getItem(SUG_WORDS_KEY));
  } catch (_) { /* private mode */ }
  sugLearnBox.checked = sugLearn;

  function sugStopReason() {
    if (jaHook && jaHook.active()) return 'ja'; // the strip is the Japanese input's
    if (!sugOn) return 'off';
    if (!nbActive) return 'layout';
    if (typeof scene === 'string' && scene !== 'normal') return 'scene';
    if (document.activeElement === kf.input) return 'keyfield';
    if (document.activeElement === sink) return 'ios';
    if (softMods && softMods.active()) return 'modifier';
    if (!sugDict) return 'dictionary';
    return '';
  }

  // the character a key of the own keyboard types now ('' when it is not one character: Enter, the arrows, ...)
  function padChar(k) {
    if (k.code === 'Space') return ' ';
    const shifted = softMods && softMods.state('shift') !== 'off';
    const l = shifted && k.shiftLabel ? k.shiftLabel : k.label;
    return typeof l === 'string' && [...l].length === 1 ? l : '';
  }

  function sugLearnWords(words) {
    if (!sugLearn || !words.length || sugStopReason() !== '') return;
    for (const w of words) sugLearned = SG.learn(sugLearned, w);
    try { localStorage.setItem(SUG_WORDS_KEY, JSON.stringify(sugLearned)); } catch (_) { /* private mode, full */ }
    if (selftest) console.log('SELFTEST suggest learned words=' + Object.keys(sugLearned).length);
  }

  // A key of the own keyboard, before it is sent: the word grows, shrinks or ends
  function sugBeforeKey(k) {
    if (heldNow()) { sugTracker.clear(); return; } // not sent: no word of it, and nothing learned
    if (sugStopReason() !== '' && sugStopReason() !== 'modifier') { sugTracker.clear(); return; }
    // with a modifier other than Shift on, the key is a shortcut: the word ends without being learned
    const other = padRows && [...padRows, barKeys || []].flat().some((x) => x.kind === 'mod' && x.mod !== 'shift' && softMods.state(x.mod) !== 'off');
    if (other) { sugTracker.clear(); return; }
    if (k.code === 'Backspace') { sugTracker.back(); return; }
    const ch = padChar(k);
    if (ch === '' && !['Enter', 'Tab'].includes(k.code)) { sugTracker.clear(); return; } // the caret may move
    sugLearnWords(sugTracker.char(ch));
  }

  // Draws the strip for the word now, and the touch bar where there is none
  function sugShow() {
    sugDraw();
    if (barRefresh) barRefresh();
  }
  function sugDraw() {
    if (jaHook && jaHook.show()) return; // the Japanese input draws the strip
    const why = sugStopReason();
    if (why !== '' && why !== 'modifier') sugTracker.clear(); // Shift for a capital letter keeps the word
    const word = sugTracker.word();
    if (swipeLast && swipeLast.word !== word) swipeLast = null;
    const list = why !== '' || !word ? [] : swipeLast ? swipeLast.others.map((w) => ({ word: w, kind: 'swipe' }))
      : SG.suggest(sugDict, word, sugLearn ? sugLearned : {});
    sugShown = list.map((c) => c.word);
    sugButtons.forEach((b, i) => {
      const c = list[i];
      b.textContent = c ? c.word : '';
      b.classList.toggle('correct', !!c && c.kind === 'correct');
      b.classList.remove('sel', 'part'); // the Japanese input's marks
      b.disabled = !c;
    });
    sugEn.setAttribute('aria-pressed', sugOn ? 'true' : 'false');
    if (selftest) console.log(`SELFTEST suggest shown=${sugShown.length} stop=${why || 'none'} word_len=${[...word].length}`);
  }

  // Tapping a word: replace the typed word by it (and a space)
  function sugApply(i) {
    const word = sugTracker.word();
    const chosen = sugShown[i];
    if (!chosen || !word || sugStopReason() !== '') return;
    const layout = window.Y2KeyInput.hostLayout();
    const r = SG.replacement(word, chosen);
    const keys = [...r.text].map((ch) => window.Y2KeyInput.charToKey(ch, layout));
    if (keys.some((k) => !k)) { showToast(msg('This word cannot be typed with the host keyboard layout'), 4000); return; }
    sugSending = true;
    try {
      for (let n = 0; n < r.backspaces; n++) sendSoft(softMods.press('Backspace', false), 'suggest');
      for (const k of keys) sendSoft(softMods.press(k.code, k.shift), 'suggest');
    } finally {
      sugSending = false;
    }
    sugLearnWords(sugTracker.replaced(chosen));
    if (selftest) console.log(`SELFTEST suggest applied backspaces=${r.backspaces} keys=${keys.length} kind=${i}`);
    sugShow();
  }

  // ---- Swipe typing (E2, 2026-12-23; web/swipe.js) ----
  // One finger drawn over the letters of the QWERTY keys writes a word of the same dictionary: the likeliest word is
  // sent when the finger lifts and the strip shows up to three others; tapping one replaces the word, as for a typed
  // one. The space between two words comes with the next swipe. Only on the letter keys, only when the word suggestions
  // are in use (sugStopReason: EN on, a normal scene, no modifier, ...) and not in the Japanese input's layouts; the
  // key pad (web/softkeys.js) tells swipes from taps and from the three-finger gesture. The path is neither sent, logged
  // nor kept.
  const swipeTrace = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  const swipeLine = document.createElementNS('http://www.w3.org/2000/svg', 'polyline');
  swipeTrace.id = 'nb-trace';
  swipeTrace.setAttribute('aria-hidden', 'true');
  swipeTrace.style.display = 'none';
  swipeTrace.appendChild(swipeLine);
  document.body.appendChild(swipeTrace);

  function swipeReady() {
    if (!swipeIndex && sugDict) swipeIndex = window.Y2Swipe.buildIndex(sugDict);
  }

  // the size of a key when a swipe may start on this one now, else null
  function swipeKeySize(key) {
    if (bigPage === 'fn') return null; // not every letter is there (Insert is at I)
    if (nbFace !== 'words' || !/^Key[A-Z]$/.test(key.code || '') || (jaHook && jaHook.padMode() !== 'qwerty') || sugStopReason() !== '') return null;
    const r = padButtons.get(key.id).getBoundingClientRect();
    return r.width > 0 && r.height > 0 ? { w: r.width, h: r.height } : null;
  }

  // where the letter keys are now
  function swipeKeyboard() {
    const keys = {};
    const rows = {};
    for (const [id, b] of padButtons) {
      const m = /^k-Key([A-Z])$/.exec(id);
      if (!m) continue;
      const r = b.getBoundingClientRect();
      keys[m[1].toLowerCase()] = { x: r.left + r.width / 2, y: r.top + r.height / 2 };
    }
    for (const c of ['q', 'a', 'z']) rows[c] = keys[c] ? keys[c].y : 0;
    // one key across, its gap included
    return { keys, w: keys.p && keys.q ? (keys.p.x - keys.q.x) / 9 : 0, h: (rows.z - rows.q) / 2 };
  }

  function onSwipe(a) {
    if (a.phase === 'start' || a.phase === 'move') {
      swipeLine.setAttribute('points', a.path.slice(-160).map((p) => `${Math.round(p.x)},${Math.round(p.y)}`).join(' '));
      swipeTrace.style.display = '';
      return;
    }
    swipeTrace.style.display = 'none';
    swipeLine.setAttribute('points', '');
    if (a.phase !== 'end' || sugStopReason() !== '') {
      if (selftest) console.log(`SELFTEST swipe dropped phase=${a.phase} stop=${sugStopReason() || 'none'}`);
      return;
    }
    swipeReady();
    const t0 = performance.now();
    const found = window.Y2Swipe.decode(swipeIndex, a.path, swipeKeyboard(), sugLearn ? sugLearned : {});
    const ms = performance.now() - t0;
    if (!found.length) {
      if (selftest) console.log('SELFTEST swipe words=0');
      return;
    }
    const word = found[0].word;
    const layout = window.Y2KeyInput.hostLayout();
    const before = sugTracker.word();
    const keys = [...(before ? ' ' : '') + word].map((ch) => window.Y2KeyInput.charToKey(ch, layout));
    if (keys.some((k) => !k)) { showToast(msg('This word cannot be typed with the host keyboard layout'), 4000); return; }
    if (before) sugLearnWords(sugTracker.char(' '));
    sugSending = true;
    try {
      for (const k of keys) sendSoft(softMods.press(k.code, k.shift), 'suggest');
    } finally {
      sugSending = false;
    }
    for (const ch of word) sugTracker.char(ch);
    swipeLast = { word, others: found.slice(1).map((c) => c.word) };
    if (selftest) console.log(`SELFTEST swipe words=${found.length} keys=${keys.length} points=${a.path.length} ms=${ms.toFixed(1)}`);
    sugShow();
  }

  // Any input that did not come from the own keyboard ends the word (it may have moved the caret or changed the text)
  sugRefresh = () => { sugLoadDict(); sugShow(); };
  sugOnInput = (obj) => {
    if (sugSending || obj.src === 'notebook') return;
    const shown = sugTracker.word() !== '';
    sugTracker.clear(); // also the words held back from learning
    if (shown) sugShow();
  };

  async function sugLoadDict() {
    if (sugDict || sugDictLoading || !sugDictUrl || !sugOn || !nbActive) return;
    sugDictLoading = true;
    try {
      const t0 = performance.now();
      const res = await fetch(sugDictUrl, { credentials: 'same-origin' });
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const text = await res.text();
      sugDict = SG.parseDict(text);
      swipeIndex = null;
      setTimeout(() => attempt('swipe', swipeReady), 200); // not while the page is still being drawn
      sugDictCache = res.headers.get('Cache-Control') || '';
      if (selftest) console.log(`SELFTEST suggest dictionary words=${sugDict.size} ms=${Math.round(performance.now() - t0)} cache=${res.headers.get('Cache-Control')}`);
    } catch (e) {
      console.warn('suggestion dictionary:', e.message);
    } finally {
      sugDictLoading = false;
      sugShow();
    }
  }
  // /api/session tells which dictionary to use; called from loadSession
  function sugSetDicts(dicts) {
    const u = dicts && typeof dicts.en === 'string' && /^\/dict\/en\.[0-9a-f]{16}\.txt$/.test(dicts.en) ? dicts.en : '';
    if (u !== sugDictUrl) { sugDictUrl = u; sugDict = null; }
    sugLoadDict();
  }

  for (const b of [sugEn, ...sugButtons]) {
    b.addEventListener('pointerdown', (ev) => ev.preventDefault()); // the focus stays where it is
  }
  sugEn.addEventListener('click', () => {
    sugOn = !sugOn;
    try { localStorage.setItem(SUG_KEY, sugOn ? '1' : '0'); } catch (_) { /* private mode */ }
    if (selftest) console.log('SELFTEST suggest en=' + sugOn);
    sugLoadDict();
    sugShow();
  });
  // A word is taken when the finger lifts on it, not on the click: a tap soon after a swipe may get no click (Chrome
  // takes it for the stop of a fling). The click that does follow is ignored
  sugButtons.forEach((b, i) => {
    const take = () => attempt('suggest', () => {
      if (jaHook && jaHook.tap(i)) return; // a Japanese candidate
      sugApply(i);
    });
    let on = null;       // the pointer that went down on it
    // (a tap aimed at the item of the touch bar that was there before the words)
    b.addEventListener('pointerdown', timed((ev) => { on = barDead() ? null : ev.pointerId; }));
    b.addEventListener('pointercancel', () => { on = null; });
    b.addEventListener('pointerup', (ev) => {
      if (on !== ev.pointerId) return;
      on = null;
      const r = b.getBoundingClientRect();
      if (ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom) return;
      take();
    });
    b.addEventListener('click', (ev) => { if (!byPointer(ev) && !barDead()) take(); });
  });
  sugLearnBox.addEventListener('change', () => {
    sugLearn = sugLearnBox.checked;
    sugTracker.dropHeld(); // the words typed before do not count
    try {
      localStorage.setItem(SUG_LEARN_KEY, sugLearn ? '1' : '0');
      sugLearned = sugLearn ? SG.parseLearned(localStorage.getItem(SUG_WORDS_KEY)) : {};
    } catch (_) { /* private mode */ }
    if (selftest) console.log('SELFTEST suggest learn=' + sugLearn);
  });
  sugForget.addEventListener('click', () => {
    sugLearned = {};
    sugTracker.dropHeld();
    try { localStorage.removeItem(SUG_WORDS_KEY); } catch (_) { /* private mode */ }
    showToast(msg('Learned words forgotten'), 3000);
    if (selftest) console.log('SELFTEST suggest forgotten stored=' + (localStorage.getItem(SUG_WORDS_KEY) === null));
    sugShow();
  });
  // Another tab of this device changed the switch, learned words or forgot them (key is null when everything was removed)
  window.addEventListener('storage', (ev) => {
    if (ev.key !== null && ev.key !== SUG_LEARN_KEY && ev.key !== SUG_WORDS_KEY) return;
    try {
      const on = localStorage.getItem(SUG_LEARN_KEY) === '1';
      const words = localStorage.getItem(SUG_WORDS_KEY);
      if (on !== sugLearn || words === null) sugTracker.dropHeld();
      sugLearn = sugLearnBox.checked = on;
      sugLearned = on ? SG.parseLearned(words) : {};
    } catch (_) { /* private mode */ }
    sugShow();
  });
  // Focus changes (the iOS keyboard, the key-input field) and the like stop the strip
  document.addEventListener('focusin', () => { sugTracker.clear(); sugShow(); });
  document.addEventListener('focusout', () => setTimeout(sugShow, 0));

  // ---- Japanese input (J1, 2026-12-22; web/romaji.js, POST /api/conv, gateway/internal/conv) ----
  // With the Japanese key on (labelled with hiragana a), the letters of the own keyboard compose a reading (romaji to
  // kana) and the gateway converts it; the strip shows the reading and the candidates. Tapping a candidate, or Enter
  // for the selected one (Space selects the next), sends it as TEXT; a candidate may cover only the first word, and
  // the rest of the reading stays to convert. Nothing goes to the host before that. Backspace takes back one
  // character, Esc drops the reading. Another key of this keyboard, or input from elsewhere (a click on the
  // trackpad, the video, the key row), commits the selected candidate first. Stopped (the keys go as before and a
  // reading is dropped without sending anything) while: the layout is off, the scene is not normal (password field,
  // lock screen), the key-input field or the iOS keyboard has the focus, a modifier other than Shift is on, or the
  // gateway has no dictionary. The reading goes to the gateway only, which neither logs nor keeps it; nor do the
  // diagnostics.
  // Phrases (J3, 2026-12-23): the left and right arrows move the end of the first phrase by one character (from where
  // the gateway says it ends); the candidates are then for the characters before it, and the strip shows the end as |.
  // Sending one leaves the rest to convert. The up and down arrows select the previous and the next candidate. Without
  // a reading, all four go to the host as before.
  // Learning (the same "Learn words" switch, off by default): the reading and the text chosen for it are counted on
  // this device only, and the texts learned for a reading come first. "Forget learned words" removes them too.
  const RJ = window.Y2Romaji;
  const JA_PAIRS_KEY = 'y2-remote.ja-words'; // the learned pairs ({ "reading<TAB>text": count })
  const JA_KEY = 'y2-remote.ja'; // '1': on
  const JA_WAIT_MS = 1500;       // Enter before the candidates came: the reading as it is after this long
  const jaRead = $('nb-read');
  const jaMore = $('nb-more');
  const jaComposer = window.Y2Romaji.createComposer();
  let jaOn = false;
  let jaAvailable = false; // /api/session: conv
  let jaCands = [];        // [{ t, n }] for the reading jaCandsFor
  let jaCandsFor = '';
  let jaCandsSplit = 0;    // the split jaCands are for
  let jaSplit = 0;         // the end of the first phrase chosen with the arrows (characters; 0: not chosen)
  let jaAuto = 0;          // where the gateway ends the first phrase (0: not known: a gateway without J3)
  let jaRest = {};         // the best way to write what follows a candidate, by its n
  let jaNudge = 0;         // arrows pressed before the candidates came
  let jaPairs = {};        // the learned pairs (empty while learning is off)
  let jaSel = 0;          // the selected candidate
  let jaPage = 0;          // which three are shown
  let jaSeq = 0;           // the last request; older answers are dropped
  let jaTimer = 0;
  let jaWant = 0;          // Enter came before the candidates: the time it did (0: not waiting)
  let jaSending = false;
  const JA_FLICK_KEY = 'y2-remote.ja-flick'; // '1': the 12-key layout (J2)
  let jaFlick = false;
  let jaLabels = false;    // whether the big keys were labelled for the Japanese input
  try {
    jaOn = localStorage.getItem(JA_KEY) === '1';
    jaFlick = localStorage.getItem(JA_FLICK_KEY) === '1';
    if (sugLearn) jaPairs = RJ.parsePairs(localStorage.getItem(JA_PAIRS_KEY));
  } catch (_) { /* private mode */ }

  function jaStopReason() {
    if (!jaOn) return 'off';
    if (!nbActive) return 'layout';
    if (typeof scene === 'string' && scene !== 'normal') return 'scene';
    if (document.activeElement === kf.input) return 'keyfield';
    if (document.activeElement === sink) return 'ios';
    // (by name: the 12-key layout has no modifier keys, the key row may have them on)
    if (softMods && ['ctrl', 'alt', 'meta'].some((m) => softMods.state(m) !== 'off')) return 'modifier';
    if (!jaAvailable) return 'unavailable';
    return '';
  }
  const jaComposing = () => !jaComposer.empty();
  // whether jaCands are for the reading (and the phrase) as it is now
  const jaFresh = () => jaCandsFor === jaComposer.reading() && jaCandsSplit === jaSplit;

  function jaDrop() {
    jaComposer.reset('');
    jaCands = [];
    jaCandsFor = '';
    jaCandsSplit = 0;
    jaSplit = 0;
    jaAuto = 0;
    jaRest = {};
    jaNudge = 0;
    jaWant = 0;
    jaSeq++;
    clearTimeout(jaTimer);
  }

  function jaRequest(delay) {
    clearTimeout(jaTimer);
    jaTimer = setTimeout(() => attempt('ja', jaFetch), delay === undefined ? 30 : delay);
  }

  async function jaFetch() {
    const r = jaComposer.reading();
    if (!r || jaStopReason() !== '') return;
    const seq = ++jaSeq;
    const split = jaSplit;
    try {
      const res = await fetch('/api/conv', { method: 'POST', credentials: 'same-origin',
        headers: window.Y2Session.headers({ 'Content-Type': 'application/json' }), body: JSON.stringify(split ? { r, s: split } : { r }) });
      if (seq !== jaSeq) return;
      if (res.status === 503 || res.status === 429) { jaRequest(res.status === 503 ? 300 : 500); return; }
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const j = await res.json();
      if (seq !== jaSeq || jaComposer.reading() !== r || jaSplit !== split) return;
      const len = [...r].length;
      const cands = (Array.isArray(j.c) ? j.c : []).filter((c) => c && typeof c.t === 'string' && c.t.length > 0 &&
        c.t.length <= 256 && Number.isInteger(c.n) && c.n >= 1 && c.n <= len);
      jaAuto = Number.isInteger(j.s) && j.s >= 1 && j.s <= len ? j.s : 0;
      jaRest = j.rest && typeof j.rest === 'object' ? j.rest : {};
      jaCands = RJ.rankPairs(cands, r, jaPairs, split, jaAuto, 16);
      jaCandsFor = r;
      jaCandsSplit = split;
      jaSel = 0;
      jaPage = 0;
      if (selftest) console.log(`SELFTEST ja candidates count=${jaCands.length} reading_len=${len} split=${split} auto=${jaAuto}`);
      if (jaNudge) {
        const d = jaNudge;
        jaNudge = 0;
        if (jaAuto && jaMoveSplit(d)) { jaShow(); return; } // (Enter pressed after the arrows waits for the new ones)
      }
      if (jaWant) { jaWant = 0; jaCommit(0); return; }
    } catch (e) {
      console.warn('conversion:', e.message);
    }
    jaShow();
  }

  // moves the end of the first phrase by d characters (within the reading) and asks for its candidates; false when it
  // is there already
  function jaMoveSplit(d) {
    const len = [...jaComposer.reading()].length;
    const from = jaSplit || jaAuto;
    const to = Math.max(1, Math.min(len, from + d));
    if (to === from) return false;
    jaSplit = to;
    if (selftest) console.log(`SELFTEST ja split=${to} reading_len=${len}`);
    jaRequest(0);
    return true;
  }

  // the left and right arrows; false: this gateway does not tell phrases (the key goes on as other keys do)
  function jaArrow(d) {
    const before = jaComposer.reading();
    jaComposer.flush(); // "n" becomes a kana
    if (jaComposer.reading() !== before) jaSplit = 0;
    if (jaSplit || jaFresh()) {
      if (!jaSplit && !jaAuto) return false;
      jaMoveSplit(d);
    } else { // the candidates are on their way
      jaNudge += d;
      jaRequest(0);
    }
    jaShow();
    return true;
  }

  // the candidate d further on (Space and the up and down arrows)
  function jaSelect(d) {
    if (jaFresh() && jaCands.length) {
      jaSel = (jaSel + d + jaCands.length) % jaCands.length;
      jaPage = Math.floor(jaSel / 3);
    }
    jaShow();
  }

  function jaLearnPair(reading, text) {
    if (!sugLearn || jaStopReason() !== '') return;
    jaPairs = RJ.learnPair(jaPairs, reading, text);
    try { localStorage.setItem(JA_PAIRS_KEY, JSON.stringify(jaPairs)); } catch (_) { /* private mode, full */ }
    if (selftest) console.log('SELFTEST ja learned pairs=' + Object.keys(jaPairs).length);
  }

  // sends a candidate (or the reading as it is when there is none for it) and keeps the rest of the reading; with all,
  // the rest goes too, written the best way the gateway found (something else follows the text at once)
  function jaCommit(i, all) {
    const r = jaComposer.reading();
    if (!r) return;
    const c = jaFresh() ? jaCands[i] : null;
    let text = c ? c.t : r;
    let rest = c ? [...r].slice(c.n).join('') : '';
    if (c) jaLearnPair([...r].slice(0, c.n).join(''), c.t);
    if (all && rest) {
      text += typeof jaRest[c.n] === 'string' ? jaRest[c.n] : rest;
      rest = '';
    }
    jaSending = true;
    try {
      sendText(text, 'ja');
    } finally {
      jaSending = false;
    }
    if (selftest) console.log(`SELFTEST ja committed len=${[...text].length} rest=${[...rest].length} candidate=${c ? i : -1}`);
    jaDrop();
    if (rest) { jaComposer.reset(rest); jaRequest(0); }
    jaShow();
  }

  // commits the whole reading at once: the selected candidate when the candidates are for this reading (and the rest
  // after it), else the reading as it is
  function jaCommitNow() {
    if (!jaComposing()) return;
    jaComposer.flush();
    jaCommit(jaSel, true);
  }

  function jaEnter() {
    const before = jaComposer.reading();
    jaComposer.flush();
    if (jaComposer.reading() !== before) jaSplit = 0;
    if (jaFresh() && jaCands.length && !jaNudge) { jaCommit(jaSel); return; }
    jaWant = performance.now();
    jaRequest(0);
    setTimeout(() => attempt('ja', () => { if (jaWant && performance.now() - jaWant >= JA_WAIT_MS - 50) { jaWant = 0; jaCommit(-1); } }), JA_WAIT_MS);
  }

  function jaAfterEdit() {
    jaSplit = 0; // the phrases are the gateway's again
    jaNudge = 0;
    if (jaComposing()) jaRequest();
    else jaDrop();
    jaShow();
  }

  // A key of the own keyboard: true when the Japanese input took it (it is not sent)
  function jaKey(k, dir) {
    if (k.kind === 'ja') { if (k.want === undefined || k.want !== jaOn) jaToggle(); return true; }
    if (k.kind === 'layout') { jaSetFlick(!jaFlick); return true; }
    const twelve = k.kind === 'kana' || k.kind === 'kmod'; // keys of the 12-key layout that send nothing themselves
    if (jaStopReason() !== '') {
      if (jaComposing()) { jaDrop(); jaShow(); }
      return twelve; // (stopped while a finger was on it: dropped)
    }
    if (k.kind === 'kana') {
      const s = window.Y2Flick.charOf(k.kana, dir || 'c');
      if (s) {
        jaComposer.put(s);
        if (selftest) console.log(`SELFTEST flick typed key=${k.kana} dir=${dir || 'c'}`);
        jaAfterEdit();
      }
      return true;
    }
    if (k.kind === 'kmod') {
      if (jaComposer.changeLast(window.Y2Flick.cycle)) jaAfterEdit();
      return true;
    }
    const ch = padChar(k);
    if (ch && ch !== ' ' && /^[\x21-\x7e]$/.test(ch)) {
      jaComposer.input(ch);
      softMods.dropOnce(); // a Shift tapped for this key is used up (nothing was sent for it)
      showModStates();
      showPadMods();
      jaAfterEdit();
      return true;
    }
    if (!jaComposing()) return false;
    if (k.kind === 'mod' && k.mod === 'shift') return false; // Shift for the next letter keeps the reading
    switch (k.code) {
      case 'Space': case 'ArrowDown': jaSelect(1); return true;
      case 'ArrowUp': jaSelect(-1); return true;
      case 'ArrowLeft': case 'ArrowRight':
        if (jaArrow(k.code === 'ArrowLeft' ? -1 : 1)) return true;
        jaCommitNow();
        return false;
      case 'Enter': jaEnter(); return true;
      case 'Backspace': jaComposer.back(); jaAfterEdit(); return true;
      case 'Escape': jaDrop(); jaShow(); return true;
      default:
        jaCommitNow(); // the key goes after the text
        return false;
    }
  }

  function jaToggle() {
    jaOn = !jaOn;
    try { localStorage.setItem(JA_KEY, jaOn ? '1' : '0'); } catch (_) { /* private mode */ }
    if (!jaOn) jaCommitNow();
    if (jaOn && !jaAvailable) showToast(msg('Japanese input is not available on this gateway'), 4000);
    if (selftest) console.log(`SELFTEST ja on=${jaOn} stop=${jaStopReason() || 'none'}`);
    jaShowKey();
    sugShow();
  }

  // The 12-key layout (J2): chosen with the 12 / ABC key while the Japanese input is on, kept on the device. It is
  // drawn only while the Japanese input is in use; stopped (a password field and the like), the QWERTY keys are back
  function jaSetFlick(on) {
    jaCommitNow();
    jaFlick = on;
    endSlides(); // on the 12 keys a slide is a flick
    showPale();
    try { localStorage.setItem(JA_FLICK_KEY, on ? '1' : '0'); } catch (_) { /* private mode */ }
    if (selftest) console.log(`SELFTEST ja layout=${on ? 'flick' : 'qwerty'}`);
    jaShow();
  }
  function jaPadMode() {
    if (!jaOn) return 'qwerty';
    return jaStopReason() === '' && jaFlick ? 'flick' : 'qwerty-ja';
  }
  // redraws the keyboard when the keys to draw changed (called after any change of the Japanese input's state)
  function jaSyncPad() {
    if (nbActive && padRows && padSig !== padWant()) renderPadKeys();
  }

  function jaShowKey() {
    const b = padButtons.get('ja');
    if (!b) return;
    if (b._key.want !== undefined) { // one key for on, one for off
      for (const x of [b, padButtons.get('eisu')]) {
        x.classList.toggle('on', x._key.want === jaOn);
        x.setAttribute('aria-pressed', String(x._key.want === jaOn));
        x.setAttribute('aria-label', x === b ? I.t('Japanese input') : I.t('Letters as they are'));
      }
      return;
    }
    b.textContent = jaOn ? '\u3042' : 'EN';
    b.classList.toggle('on', jaOn);
    b.setAttribute('aria-pressed', String(jaOn));
    b.setAttribute('aria-label', I.t('Japanese input'));
  }

  // draws the strip while the Japanese input is in use; false: not in use (the word suggestions draw it)
  function jaShow() {
    const why = jaStopReason();
    jaSyncPad();
    if ((padBig || padMac === 'narrow') && jaLabels !== (why === '')) showPadMods(); // the punctuation keys' labels (padLabel)
    jaLabels = why === '';
    if (why !== '') {
      if (jaComposing()) jaDrop();
      jaRead.hidden = true;
      jaMore.hidden = true;
      sugEn.hidden = false;
      return false;
    }
    const r = jaComposer.reading();
    const list = jaFresh() ? jaCands : [];
    sugEn.hidden = true;
    jaRead.hidden = !r;
    jaRead.textContent = RJ.readingView(r, jaSplit);
    sugButtons.forEach((b, i) => {
      const k = jaPage * 3 + i;
      const c = list[k];
      b.textContent = c ? c.t : '';
      b.disabled = !c;
      b.classList.remove('correct');
      b.classList.toggle('sel', !!c && k === jaSel);
      b.classList.toggle('part', !!c && c.n < (jaSplit || [...r].length));
    });
    jaMore.hidden = list.length <= 3;
    sugShown = [];
    if (selftest) console.log(`SELFTEST ja shown=${list.length ? Math.min(3, list.length - jaPage * 3) : 0} reading_len=${[...r].length} sel=${jaSel}`);
    if (barRefresh) barRefresh();
    return true;
  }

  jaMore.addEventListener('pointerdown', (ev) => ev.preventDefault());
  jaMore.addEventListener('click', () => attempt('ja', () => {
    const n = jaFresh() ? jaCands.length : 0;
    if (n > 3) { jaPage = (jaPage + 1) % Math.ceil(n / 3); jaShow(); }
  }));
  // The learning switch and "Forget learned words" are the word suggestions' (above); the pairs follow them
  sugLearnBox.addEventListener('change', () => {
    try {
      jaPairs = sugLearn ? RJ.parsePairs(localStorage.getItem(JA_PAIRS_KEY)) : {};
    } catch (_) { /* private mode */ }
  });
  sugForget.addEventListener('click', () => {
    jaPairs = {};
    try { localStorage.removeItem(JA_PAIRS_KEY); } catch (_) { /* private mode */ }
  });
  window.addEventListener('storage', (ev) => { // another tab; the switch itself was read by the listener above
    if (ev.key !== null && ev.key !== SUG_LEARN_KEY && ev.key !== JA_PAIRS_KEY) return;
    try {
      jaPairs = sugLearn ? RJ.parsePairs(localStorage.getItem(JA_PAIRS_KEY)) : {};
    } catch (_) { /* private mode */ }
  });

  jaHook = {
    active: () => jaStopReason() === '',
    show: jaShow,
    key: (k, dir) => jaKey(k, dir),
    tap(i) {
      if (jaStopReason() !== '' || !jaComposing()) return false;
      const k = jaPage * 3 + i;
      if (jaFresh() && jaCands[k]) jaCommit(k);
      return true;
    },
    commitNow: () => { if (jaStopReason() === '') jaCommitNow(); },
    drop: () => { if (jaComposing()) { jaDrop(); jaShow(); } },
    beforeInput(obj) {
      if (jaSending || obj.src === 'ja' || !jaComposing()) return;
      if (obj.t === 'release_all') { jaDrop(); jaShow(); return; }
      if (obj.t === 'button' || obj.t === 'key' || obj.t === 'text') {
        if (jaStopReason() === '') jaCommitNow();
        else { jaDrop(); jaShow(); }
      }
    },
    setAvailable(v) {
      jaAvailable = v;
      jaShowKey();
      sugShow();
    },
    showKey: jaShowKey,
    padMode: jaPadMode,
  };
  jaShowKey();

  // The ⌨ key: the iOS keyboard for Japanese and the like (committed text goes as TEXT, as before). Locked modifiers
  // are released first (they would apply to the text)
  function switchToIosKeyboard() {
    if (softMods && softMods.active()) {
      if (softMods.heldBits()) releaseAll('switched to the iOS keyboard');
      else softMods.clear();
      showModStates();
      showPadMods();
    }
    // One keyboard at a time: the switch goes off with it. On two screens the own one is back when the device's closes
    if (nbOn) { setOwnKeyboard(false); nbClosed = false; }
    openIosKeyboard();
    if (selftest) console.log('SELFTEST notebook ios keyboard');
  }

  // ---- the trackpad ----
  let padClicked = false; // the left button was pressed since the last finger began to lift (liftSlid)
  let lifting = false;    // liftSlid is at it
  // A click made anywhere else, on the video or on the trackpad below the keys, is the click that the keys waited for
  clickedElsewhere = () => {
    if (lifting || clickHeld || slidIds.size > 0 || afterNow() === 'stay' || afterSlide.left() === 0) return;
    afterSlide.end();
    showPale();
  };
  function onTrackpad(a) {
    if (a.t === 'button' && a.b === 1) padClicked = true;
    switch (a.t) {
      case 'move': {
        if (heldNow()) break; // the next click would be where the pointer went meanwhile
        // the pointer moves by the finger movement (with acceleration) in host pixels, then is sent as a position
        const dist = Math.hypot(a.dx, a.dy);
        const gain = PAD_GAIN * Math.min(PAD_ACCEL_MAX, 1 + dist * PAD_ACCEL) * gestureSpeed('pointer');
        const vw = video.videoWidth || 1, vh = video.videoHeight || 1;
        ptr.x = Math.min(1, Math.max(0, ptr.x + (a.dx * gain) / vw));
        ptr.y = Math.min(1, Math.max(0, ptr.y + (a.dy * gain) / vh));
        attempt('hostCursor', () => hostCursor.local(ptr.x, ptr.y, 'touch'));
        ptr.moved = true;
        sendMotionSoon();
        break;
      }
      case 'button':
        if (clickHeld) break; // the button held below the keys decides
        sendMotionNow();
        sendButtons(a.b);
        lastPointerType = 'touch';
        // beside a finger that goes on: after a click that finger has to slide again before a tap on the keys clicks
        if (a.b === 0 && trackpad.size() > 0) for (const p of padPoints.values()) { p.x0 = p.x; p.y0 = p.y; p.far = 0; }
        if (selftest) console.log(`SELFTEST notebook button b=${a.b}`);
        break;
      case 'scroll': {
        const k = SCROLL_PER_HOST_PX * PAD_GAIN * scrollFactor();
        ptr.wx += a.dx * k;
        ptr.wy += a.dy * k;
        break;
      }
      case 'swipe': {
        runGesture(gesturePref('swipe_' + a.dir));
        if (selftest) console.log(`SELFTEST notebook swipe ${a.dir}`);
        break;
      }
      case 'gesture': // the three-finger tap, set to something other than a click
        runGesture(a.action);
        break;
      default:
    }
  }
  const trackpad = window.Y2Touch.createTrackpad({ emit: (a) => attempt('notebook', () => onTrackpad(a)), now: padNow, pref: gesturePref,
    aside: (id) => slidIds.has(id) });
  for (const t of ['focus', 'blur']) kf.input.addEventListener(t, () => { showPale(); if (barRefresh) barRefresh(); }); // the keys only type into it
  padReset = () => { if (barRefresh) barDrop(true); padTouches.clear(); slidIds.clear(); keyPad.reset(); trackpad.reset(); spaceHeld = false; afterSlide.end(); clickMore = -Infinity; clickBarReset(); showPale(); };
  // liftSlid lifts a finger that touched the keys and is on the trackpad, and says what the next touch on them is
  // (far: how far it got from where it touched)
  function liftSlid(id, x, y, far) {
    slidIds.delete(id);
    const moved = trackpad.mode === 'one';
    padClicked = false;
    lifting = true;
    trackpad.up(id);
    lifting = false;
    if (padClicked && afterNow() !== 'stay') clickMore = performance.now() + AFTER[afterNow()];
    if (trackpad.size() === 0 && !clickHeld) {
      afterSlide.lifted(padClicked ? 'click' : moved ? 'slide' : '', x, y, far);
      if (!padClicked && moved && far >= window.Y2Touch.SLIDE_CLICK_PX) { afterFrom = performance.now(); afterMore = 3; }
    }
    showPale();
  }

  // ---------------- Gesture settings ("Gestures…" in the Settings tab, 2026-12-26) ----------------
  // What some touch gestures do (web/touch.js GESTURE_CHOICES). The gateway keeps them for the passkey, one set for each
  // OS of a host, so every browser that logs in with the passkey has them (GET and POST /api/prefs). A change works at
  // once and is saved a moment later; if it cannot be saved, it lasts until the page is closed.
  // The speeds are kept once for windows narrower than 600 px and once for wider ones (Y2Layout.widthClass).
  // The basic gestures cannot be changed, so whatever is chosen here, this panel can be opened and used
  const gestSelects = [...document.querySelectorAll('#tab-gestures select')];
  const gestState = $('gest-state');
  const GEST_SAVE_MS = 600, GEST_RETRY_MS = 5000;
  const gestDirty = new Set(); // the OSes with changes not saved yet
  let gestTimer = null, gestSaving = false, gestLoads = 0;
  let gestNote = 'saved';      // saved | saving | failed
  const gestTexts = {
    right: msg('Right click'), middle: msg('Middle click'), prev_desktop: msg('Previous desktop'), next_desktop: msg('Next desktop'),
    overview: msg('Show all windows'), keyboard: msg('Keyboard'), hud: msg('Open or close this panel'), zoom_reset: msg('Reset zoom'),
    none: msg('Nothing'), host: msg('As on the host'), reversed: msg('Reversed'),
  };

  function gestOS() { return window.Y2SoftKeys.osOf(hostPlatform); }
  // pointer and scroll stand for the setting of this window's width
  function gestKey(name) { return name === 'pointer' || name === 'scroll' ? `${name}_${window.Y2Layout.widthClass(window.innerWidth)}` : name; }
  function gesturePref(name) { return window.Y2Touch.prefValue(gestures[gestOS()], gestKey(name)); }
  function gestureSpeed(name) { return Number(gesturePref(name)); }
  // The sign and speed of scrolling with fingers (natural: the content follows the fingers)
  function scrollFactor() {
    const natural = scrollNatural !== (gesturePref('scroll_direction') === 'reversed');
    return (natural ? -1 : 1) * gestureSpeed('scroll');
  }

  const GEST_SWIPE = { prev_desktop: 'left', next_desktop: 'right', overview: 'up' }; // the direction of Y2SoftKeys.swipeKeys
  function runGesture(action) {
    if (selftest) console.log('SELFTEST gesture ' + action);
    if (GEST_SWIPE[action]) {
      const codes = window.Y2SoftKeys.swipeKeys(hostPlatform, GEST_SWIPE[action]);
      if (codes && softMods) { sendSoft(softMods.combo(codes), 'notebook'); showModStates(); }
      return;
    }
    switch (action) {
      case 'right':
      case 'middle': // a four-finger swipe: a click where the pointer is
        sendMotionNow();
        sendButtons(action === 'right' ? 2 : 4);
        sendButtons(0);
        break;
      case 'keyboard': kbdBtn.click(); break;
      case 'hud': moreBtn.click(); break;
      case 'zoom_reset': zoomBtn.click(); break;
      default: // none
    }
  }

  for (const sel of gestSelects) {
    const speed = sel.dataset.gest === 'pointer' || sel.dataset.gest === 'scroll';
    const values = window.Y2Touch.GESTURE_CHOICES[speed ? sel.dataset.gest + '_wide' : sel.dataset.gest];
    for (const v of speed ? [...values].sort((a, b) => a - b) : values) {
      const o = document.createElement('option');
      o.value = v;
      I.setText(o, speed ? v + '×' : gestTexts[v]);
      sel.append(o);
    }
    sel.addEventListener('change', () => {
      const os = gestOS();
      gestures[os] = window.Y2Touch.cleanPrefs({ ...gestures[os], [gestKey(sel.dataset.gest)]: sel.value });
      gesturesChanged(os);
    });
  }
  function gesturesChanged(os) {
    gestDirty.add(os);
    gestNote = 'saving';
    showGestures();
    if (selftest) console.log(`SELFTEST gestures ${os} ${JSON.stringify(gestures[os])}`);
    clearTimeout(gestTimer);
    gestTimer = setTimeout(saveGestures, GEST_SAVE_MS);
  }
  $('gest-reset').addEventListener('click', () => {
    gestures[gestOS()] = {};
    gesturesChanged(gestOS());
  });

  function showGestures() {
    for (const sel of gestSelects) {
      sel.disabled = !hostPlatform; // which OS it is comes with the connection
      sel.value = gesturePref(sel.dataset.gest);
    }
    $('gest-reset').disabled = !hostPlatform || !Object.keys(gestures[gestOS()] || {}).length;
    const os = OS_NAMES[gestOS()];
    gestState.className = hostPlatform && gestNote === 'failed' ? 'bad' : '';
    I.setText(gestState, !hostPlatform ? msg('Available once the host is connected')
      : gestNote === 'failed' ? msg('Not saved: used until this page is closed')
        : gestNote === 'saving' ? msg('{os} hosts: saving…', { os }) : msg('{os} hosts: saved', { os }));
  }

  // Takes the settings from the gateway, unless something was changed here meanwhile (that is about to be saved)
  async function loadGestures() {
    const n = ++gestLoads;
    try {
      const r = await fetch('/api/prefs', { credentials: 'same-origin', headers: window.Y2Session.headers() });
      const got = r.ok ? (await r.json()).prefs : null;
      if (!got || n !== gestLoads || gestDirty.size || gestSaving) return;
      const next = {};
      for (const os of Object.keys(OS_NAMES)) next[os] = window.Y2Touch.cleanPrefs(got[os]);
      gestures = next;
      gestNote = 'saved';
      showGestures();
      if (selftest) console.log('SELFTEST gestures loaded ' + JSON.stringify(gestures));
    } catch (_) { /* the defaults, or what the page has; asked again on the next connection */ }
  }

  async function saveGestures() {
    clearTimeout(gestTimer);
    gestTimer = null;
    if (gestSaving || !gestDirty.size) return;
    const [os] = gestDirty;
    gestDirty.delete(os);
    gestLoads++; // an answer on its way has the old settings
    gestSaving = true;
    let status = 0;
    try {
      const r = await fetch('/api/prefs', { method: 'POST', credentials: 'same-origin', keepalive: true,
        headers: window.Y2Session.headers({ 'Content-Type': 'application/json' }), body: JSON.stringify({ platform: os, prefs: gestures[os] || {} }) });
      status = r.status;
    } catch (_) { /* no answer */ }
    gestSaving = false;
    const again = status === 0 || status === 429; // the network, or too many saves: try again
    if (again) gestDirty.add(os);
    if (status !== 200) gestNote = 'failed';
    else if (!gestDirty.size) gestNote = 'saved';
    if (gestDirty.size && !gestTimer) gestTimer = setTimeout(saveGestures, again ? GEST_RETRY_MS : GEST_SAVE_MS);
    showGestures();
    if (selftest) console.log(`SELFTEST gestures save ${os} ${status}`);
  }
  window.addEventListener('pagehide', () => { if (gestTimer) saveGestures(); });
  window.addEventListener('resize', showGestures); // the speeds of the other width

  // the focus stays where it is, as with the tabs: a software keyboard that is open stays open
  for (const id of ['gest-open', 'gest-back', 'gest-reset']) {
    for (const t of ['pointerdown', 'mousedown']) $(id).addEventListener(t, (ev) => ev.preventDefault());
  }
  $('gest-open').addEventListener('click', (ev) => {
    ev.stopPropagation();
    showGestures();
    tabPanels.settings.hidden = true;
    $('tab-gestures').hidden = false;
    queueLayout();
  });
  $('gest-back').addEventListener('click', (ev) => { ev.stopPropagation(); showTab('settings', false); });
  showGestures();

  // ---------------- Special keys ("Special keys…" in the Settings tab, 2027-01-01; softkeys.js mapKeys) ----------------
  const mapBox = $('map-keys');
  const mapSwaps = [[$('map-swap-caps'), 'caps', 'ctrl'], [$('map-swap-alt'), 'alt', 'meta']];
  const mapName = (act) => {
    const os = window.Y2SoftKeys.osOf(hostPlatform);
    return act === 'none' ? I.t('Nothing') : { caps: 'Caps Lock', ctrl: 'Control', esc: 'Esc', tab: 'Tab',
      alt: os === 'macos' ? 'Option' : 'Alt', meta: { macos: 'Command', windows: 'Windows', linux: 'Super' }[os] }[act];
  };
  function showKeyMap() {
    const SK = window.Y2SoftKeys, os = SK.osOf(hostPlatform), map = keyMap();
    mapDrawnFor = keysKind();
    // what the keys drawn now cannot have of it: those without a Caps Lock key (any page and layout: all have the others)
    const real = keysAreMac() ? map : SK.keyMapFor(SK.padKeys(hostPlatform, 'us', window.Y2KeyChars.SYMBOLS), map);
    const not = SK.KEY_PLACES.filter((p) => p !== 'caps' && real[p] !== map[p]).map(mapName).join(', ');
    mapBox.replaceChildren(...SK.KEY_PLACES.map((place) => {
      const l = document.createElement('label'), s = document.createElement('span'), sel = document.createElement('select');
      s.textContent = mapName(place);
      sel.dataset.place = place;
      sel.append(...SK.KEY_ACTS.map((act) => { const o = document.createElement('option'); o.value = act; o.textContent = mapName(act); return o; }));
      sel.value = map[place];
      sel.addEventListener('change', () => setKeyMap(SK.setKeyPlace(keyMap(), place, sel.value)));
      l.append(s, sel);
      return l;
    }));
    for (const [b, x, y] of mapSwaps) {
      b.textContent = I.t('Swap {a} and {b}', { a: mapName(x), b: mapName(y) });
      b.setAttribute('aria-pressed', String(map[x] === y && map[y] === x));
    }
    I.setText($('map-state'), !hostPlatform ? msg('Available once the host is connected')
      : keysAreMac() ? msg('For {os} hosts', { os: OS_NAMES[os] })
        : not ? msg('For {os} hosts. The keys chosen now have no Caps Lock, so there {keys} stays as it is', { os: OS_NAMES[os], keys: not }) : msg('For {os} hosts. These keys have no Caps Lock', { os: OS_NAMES[os] }));
    $('map-form').hidden = !hostPlatform;
  }
  function setKeyMap(map) {
    if (!hostPlatform || !map) return;
    const os = window.Y2SoftKeys.osOf(hostPlatform);
    keyMaps[os] = map;
    try { localStorage.setItem(NB_MAP_KEY + os, JSON.stringify(map)); } catch (_) { /* private mode: until the page is closed */ }
    if (softMods && softMods.heldBits()) releaseAll('special keys changed');
    showKeyMap();
    queueLayout();
    if (selftest) console.log(`SELFTEST notebook map ${os} ${JSON.stringify(map)}`);
  }
  for (const [b, x, y] of mapSwaps) b.addEventListener('click', (ev) => {
    ev.stopPropagation();
    const map = keyMap(), plain = window.Y2SoftKeys.plainKeyMap(), on = map[x] === y && map[y] === x;
    // (the other places stay; if one of the two keys has another use now, it comes back)
    setKeyMap(window.Y2SoftKeys.setKeyPlace(window.Y2SoftKeys.setKeyPlace(map, x, on ? plain[x] : y), y, on ? plain[y] : x));
  });
  $('map-reset').addEventListener('click', (ev) => { ev.stopPropagation(); setKeyMap(window.Y2SoftKeys.plainKeyMap()); });
  for (const id of ['map-open', 'map-back', 'map-reset', 'map-swap-caps', 'map-swap-alt']) {
    for (const t of ['pointerdown', 'mousedown']) $(id).addEventListener(t, (ev) => ev.preventDefault());
  }
  $('map-open').addEventListener('click', (ev) => {
    ev.stopPropagation();
    showKeyMap();
    tabPanels.settings.hidden = true;
    $('tab-keymap').hidden = false;
    queueLayout();
  });
  $('map-back').addEventListener('click', (ev) => { ev.stopPropagation(); showTab('settings', false); });
  I.onChange(() => showKeyMap());

  // ---------------- Shortcut buttons ("Buttons…" in the Settings tab, 2026-12-28; web/shortcuts.js) ----------------
  // Made by the person, for the OS of the host, and kept on this device. A button of the bar sends its keys as the key
  // row sends a combination; modifiers that are on apply to it too. Without any, the bar is as before
  const SC = window.Y2Shortcuts;
  const SC_KEY = 'y2-remote.buttons';
  const scBar = $('sc-bar'), scList = $('sc-list'), scExample = $('sc-example'), scKey = $('sc-key'), scMods = $('sc-mods'), scName = $('sc-name');
  let shortcuts = SC.clean(null);
  try { shortcuts = SC.clean(JSON.parse(localStorage.getItem(SC_KEY) || 'null')); } catch (_) { /* none */ }
  let scFor = ''; // the OS and the language the lists were filled for

  function scLabel(b) { return SC.label(b.codes, keyset.mods); }
  function scSave() {
    try { localStorage.setItem(SC_KEY, JSON.stringify(shortcuts)); } catch (_) { /* private mode: until the page is closed */ }
    showShortcuts();
    padWindow = ''; // (the person did this: no tap is dropped when the row of them comes or goes)
    queueLayout();
    if (selftest) console.log('SELFTEST buttons ' + JSON.stringify(shortcuts[gestOS()]));
  }

  // The bar, and the panel with its list. Known only with the host: which OS it is comes with the connection
  showShortcuts = () => {
    const os = gestOS();
    const mine = hostPlatform && keyset ? shortcuts[os] : [];
    scBar.textContent = '';
    for (const b of mine) {
      const el = rowButton(b.name || scLabel(b));
      if (b.name) { // what it sends is always there to see: a name can say anything
        const keys = document.createElement('small');
        keys.textContent = scLabel(b);
        el.append(keys);
      }
      el.addEventListener('pointerdown', (ev) => { ev.preventDefault(); ev.stopPropagation(); });
      el.addEventListener('click', (ev) => {
        ev.stopPropagation();
        sendSoft(softMods.combo(b.codes), 'softkey');
        showModStates();
      });
      scBar.append(el);
    }
    const was = scBar.hidden;
    scBar.hidden = !mine.length || (barOn && !!nbActive); // (they are in the touch bar then)
    if (was !== scBar.hidden || mine.length) queueLayout();
    if (barRefresh) barRefresh();

    scList.textContent = '';
    mine.forEach((b, i) => {
      const row = document.createElement('div');
      const text = document.createElement('span');
      text.textContent = b.name ? `${b.name} (${scLabel(b)})` : scLabel(b);
      const first = rowButton('\u2191');
      first.setAttribute('aria-label', I.t('Move forward'));
      first.disabled = i === 0;
      first.addEventListener('click', (ev) => { ev.stopPropagation(); mine.splice(i - 1, 0, ...mine.splice(i, 1)); scSave(); });
      const del = rowButton('\u2715');
      del.setAttribute('aria-label', I.t('Remove'));
      del.addEventListener('click', (ev) => { ev.stopPropagation(); mine.splice(i, 1); scSave(); });
      row.append(text, first, del);
      scList.append(row);
    });
    const known = !!(hostPlatform && keyset);
    $('sc-form').hidden = !known || mine.length >= SC.MAX;
    I.setText($('sc-state'), !known ? msg('Available once the host is connected')
      : msg('{os} hosts: {n} of {max}', { os: OS_NAMES[os], n: mine.length, max: SC.MAX }));
    if (known) fillShortcutForm(os);
  };

  function fillShortcutForm(os) {
    const sig = `${os}/${I.lang()}`;
    if (sig === scFor) return;
    scFor = sig;
    const option = (value, text) => { const o = document.createElement('option'); o.value = value; o.textContent = text; return o; };
    scExample.replaceChildren(option('', I.t('Your own')), ...SC.EXAMPLES[os].map(([name], i) => option(String(i), I.text(name))));
    scKey.replaceChildren(option('', I.t('(modifiers alone)')), ...SC.KEYS.map((c) => option(c, SC.keyLabel(c))));
    scMods.replaceChildren(...keyset.mods.map((m) => {
      const l = document.createElement('label');
      const box = document.createElement('input');
      box.type = 'checkbox';
      box.value = m.code;
      l.append(box, ' ' + m.label);
      return l;
    }));
    setShortcutForm([], '');
  }
  function setShortcutForm(codes, name) {
    for (const box of scMods.querySelectorAll('input')) box.checked = codes.includes(box.value);
    scKey.value = codes.find((c) => SC.KEYS.includes(c)) || '';
    scName.value = name;
  }
  scExample.addEventListener('change', () => {
    const e = SC.EXAMPLES[gestOS()][Number(scExample.value)];
    if (scExample.value !== '' && e) setShortcutForm(e[1], SC.cleanName(I.text(e[0])));
    else setShortcutForm([], '');
  });
  $('sc-add').addEventListener('click', (ev) => {
    ev.stopPropagation();
    const mine = shortcuts[gestOS()];
    const codes = SC.make([...scMods.querySelectorAll('input:checked')].map((b) => b.value), scKey.value);
    if (!hostPlatform || mine.length >= SC.MAX) return;
    if (!codes) { showToast(msg('Choose a key first'), TOAST_MS, 'buttons'); return; }
    mine.push({ codes, name: SC.cleanName(scName.value) });
    scExample.value = '';
    setShortcutForm([], '');
    scName.blur();
    scSave();
  });
  for (const id of ['sc-open', 'sc-back', 'sc-add']) {
    for (const t of ['pointerdown', 'mousedown']) $(id).addEventListener(t, (ev) => ev.preventDefault());
  }
  $('sc-open').addEventListener('click', (ev) => {
    ev.stopPropagation();
    showShortcuts();
    tabPanels.settings.hidden = true;
    $('tab-buttons').hidden = false;
    queueLayout();
  });
  $('sc-back').addEventListener('click', (ev) => { ev.stopPropagation(); showTab('settings', false); });
  I.onChange(() => showShortcuts());

  // ---------------- Touch bar (2027-01-01; the rules are in web/touchbar.js) ----------------
  // In the strip over the own keyboard, where the words are while there are some. Its keys are sent as the key row's are
  const TB = window.Y2TouchBar;
  const barEl = $('nb-bar'), escEl = $('nb-esc'), tbOn = $('tb-on'), tbAdd = $('tb-add'), tbList = $('tb-list');
  // Drawn for this program (24 x 24, lines)
  const SPEAKER = 'M4 10v4h3l5 4V6l-5 4z';
  const MOUSE = 'M12 3a5 5 0 0 1 5 5v8a5 5 0 0 1-10 0V8a5 5 0 0 1 5-5zM7 10h10M12 3v7';
  const ICONS = {
    left: MOUSE,
    right: MOUSE,
    copy: 'M9 8h9a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9a1 1 0 0 1-1-1V9a1 1 0 0 1 1-1zM5 16V5a1 1 0 0 1 1-1h9',
    cut: 'M8.5 18a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0zM20.5 18a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0zM7.5 16 17 4M16.5 16 7 4',
    paste: 'M9 5H6a1 1 0 0 0-1 1v13a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V6a1 1 0 0 0-1-1h-3M9 3.5h6v3H9zM12 10v6M9.5 13.5 12 16l2.5-2.5',
    undo: 'M8 5 4 9l4 4M4 9h10a5 5 0 0 1 0 10h-4',
    redo: 'M16 5l4 4-4 4M20 9H10a5 5 0 0 0 0 10h4',
    find: 'M16.5 10.5a6 6 0 1 1-12 0 6 6 0 0 1 12 0zM15 15l5 5',
    switch: 'M4 5h11v8H4zM19 10v9H8M16.5 12.5 19 10l2.5 2.5',
    overview: 'M4 5h7v6H4zM13 5h7v6h-7zM4 13h7v6H4zM13 13h7v6h-7z',
    play: 'M5 6v12l8-6zM16 6v12M20 6v12',
    volume: SPEAKER + 'M15 9.5a4 4 0 0 1 0 5M17.5 7a8 8 0 0 1 0 10',
    mute: SPEAKER + 'M16 10l4 4M20 10l-4 4',
  };
  function barIcon(id) {
    const NS = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(NS, 'svg'), path = document.createElementNS(NS, 'path');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('aria-hidden', 'true');
    path.setAttribute('d', ICONS[id]);
    svg.append(path);
    return svg;
  }

  const newBarFlow = () => {
    const flow = TB.createFlow({ now: () => performance.now(), drawn: (fn) => requestAnimationFrame(() => requestAnimationFrame(fn)),
      changed: () => { if (flow === barFlow && barLive()) barDraw(); } });
    return flow;
  };
  let barFlow = newBarFlow();
  let barTimer = 0, barSig = '', barDrawn = '', barSelected = false;
  const barPress = new Map(); // pointer id -> { b, item, slide, out }
  const barMine = () => (hostPlatform && keyset ? shortcuts[gestOS()] : []);

  function barButton(item, before) {
    const b = document.createElement('button');
    b.type = 'button';
    b.tabIndex = -1;
    b.dataset.item = item.id;
    b._item = item;
    b.className = item.group + (before && before !== item.group ? ' first' : '');
    if (item.key) { b.textContent = item.key.label; return b; }
    if (item.id === 'pad') { b.textContent = I.t('Trackpad'); return b; }
    if (item.button === 0) { // back to typing, as below the keys
      b.textContent = '\u2328';
      b.classList.add('back');
      b.setAttribute('aria-label', I.t('Back to typing'));
      return b;
    }
    if (item.button) { // a mouse, its button filled, and the word as below the keys
      const mouse = barIcon(item.id), fill = mouse.firstChild.cloneNode();
      fill.setAttribute('d', item.button === 1 ? 'M12 3a5 5 0 0 0-5 5v2h5z' : 'M12 3a5 5 0 0 1 5 5v2h-5z');
      fill.setAttribute('fill', 'currentColor');
      mouse.append(fill);
      b.append(mouse, I.t(item.button === 1 ? 'Left' : 'Right'));
      return b;
    }
    if (item.own !== undefined) { // with what it sends, as under the bar: a name can say anything
      const s = barMine()[item.own], keys = scLabel(s);
      if (!s.name) { b.textContent = keys; return b; }
      const name = document.createElement('b'), small = document.createElement('small');
      name.textContent = s.name;
      small.textContent = keys;
      b.append(name, small);
      b.setAttribute('aria-label', `${s.name} (${keys})`);
      return b;
    }
    b.setAttribute('aria-label', I.text(TB.byId(item.id).name));
    if (item.group === 'sound') { // it is the computer's sound, not this device's
      const pc = document.createElement('small');
      pc.textContent = 'PC';
      if (item.id === 'volume') {
        const mid = document.createElement('span');
        mid.append(barIcon(item.id), pc);
        b.append('\u2212', mid, '+');
        b.classList.add('volume');
        return b;
      }
      b.append(barIcon(item.id), pc);
      return b;
    }
    b.append(barIcon(item.id));
    return b;
  }
  // A finger that is down when other things come presses nothing (the F key whose page goes is kept until it is let go)
  // (all: Esc as well, which stays where it is when the others change)
  function barDrop(all) {
    for (const [id, p] of barPress) if (all || p.b !== escEl) { p.b.classList.remove('down'); barPress.delete(id); }
  }
  // Without a trackpad below the keys it is there for the pointer also when the person switched it off
  const barLive = () => (barOn || padGone) && !!nbActive;
  barRefresh = () => {
    const own = barMine();
    if (scBar.hidden !== (!own.length || (barOn && !!nbActive))) { scBar.hidden = !scBar.hidden; queueLayout(); }
    if (!barLive()) {
      clearTimeout(barTimer);
      barDrop(true);
      barFlow = newBarFlow();
      barSig = barDrawn = '';
      barSelected = false;
      barEl.hidden = escEl.hidden = true;
      barEl.textContent = '';
      sugEl.classList.remove('bar');
      return;
    }
    if (!barKeys && !escEl.hidden) barDrop(true); // (Esc would not hear of its finger any more)
    escEl.hidden = !barKeys;
    if (barKeys) {
      const k = barKeys[0], st = k.kind === 'mod' && softMods ? softMods.state(k.mod) : 'off';
      escEl.textContent = k.label;
      escEl.dataset.state = st;
      escEl._item = { id: 'esc', group: 'esc', key: k };
    }
    const reading = !jaRead.hidden;
    const fHeld = [...barPress.values()].some((p) => p.item.group === 'fkey');
    barFlow.set(TB.kindOf({ scene, fn: !!barKeys && (bigPage === 'fn' || fHeld), fkey: fHeld, click: !nbClick.hidden, words: reading || sugShown.length > 0,
      pad: padGone, field: document.activeElement === kf.input, off: !barOn }), reading ? 'ja' : sugShown.length ? 'en' : '');
    barDraw();
  };
  function barDraw() {
    clearTimeout(barTimer);
    let s = barFlow.state();
    const mouse = [{ id: 'left', group: 'click', button: 1 }, { id: 'right', group: 'click', button: 2 }];
    const items = s.kind === 'fn' ? (barKeys || []).filter((k) => /^F\d+$/.test(k.code || '')).map((key) => ({ id: key.code, group: 'fkey', key }))
      : s.kind === 'click' ? (padGone ? [...mouse, { id: 'keys', group: 'click', button: 0 }] : mouse)
      : s.kind === 'pad' ? [{ id: 'pad', group: 'pad' }, ...mouse]
      : s.kind === 'idle' ? TB.idleItems({ chosen: barItems, selected: barSelected, apps: barApps, own: barMine(), os: gestOS() }) : [];
    const words = ['words', 'blank', 'off'].includes(s.kind);
    const sig = JSON.stringify([s.kind, I.lang(), items.map((i) => i.id), items.some((i) => i.own !== undefined) ? barMine() : 0, hostPlatform]);
    if (sig !== barSig) {
      if (barSig && barDrawn === s.kind) { barFlow.touch(); s = barFlow.state(); }
      barSig = sig;
      barDrawn = s.kind;
      barDrop();
      barEl.replaceChildren(...items.map((it, i) => barButton(it, i ? items[i - 1].group : '')));
      barEl.scrollLeft = 0;
      if (selftest) console.log(`SELFTEST bar ${s.kind} ${items.map((i) => i.id).join(',')}`);
    }
    barEl.hidden = words;
    sugEl.classList.toggle('bar', !words);
    barEl.classList.toggle('dead', s.dead);
    if (s.next) barTimer = setTimeout(barDraw, Math.ceil(s.next) + 1);
  }
  // What stands beside it in the strip comes and goes (EN, the switch to 12 keys): its items move under the finger
  let barWide = 0;
  if (window.ResizeObserver) {
    new ResizeObserver(() => {
      const w = barEl.offsetWidth;
      if (w && barWide && w !== barWide && barLive()) { barFlow.touch(); barDraw(); }
      if (w) barWide = w;
    }).observe(barEl);
  }
  barDead = () => barLive() && barFlow.state(padNow()).dead; // for the touch that is being handled (timed)
  barSelect = (on) => { if (on !== barSelected) { barSelected = on; if (barLive()) barDraw(); } };

  function barSend(codes) {
    sugTracker.clear();
    sendSoft(softMods.combo(codes), 'softkey');
    showModStates();
  }
  function barAct(item, x, b) {
    if (!softMods) return;
    if (item.key) { bigUsed = true; onKeyPad({ t: 'key', key: item.key }); return; } // as the key that it is
    if (item.own !== undefined) { const s = barMine()[item.own]; if (s) barSend(s.codes); return; }
    softMods.dropOnce(); // a modifier tapped once is not for the pictures, also when another finger tapped it meanwhile
    const it = TB.byId(item.id);
    if (it.slide) { const r = b.getBoundingClientRect(); barSend([it.slide[x < r.left + r.width / 2 ? 0 : 1]]); return; }
    barSend(it.keys[gestOS()]);
    if (item.id === 'cut' || item.id === 'paste') barSelect(false);
  }
  // The trackpad in the bar stands right above the keys, where a password is typed: a finger that slips there must not
  // click on the host. So a tap on it does nothing (nbEl's pointerdown below), and the buttons beside it take no finger
  // shortly after a key or while one is held, unless the pointer was moved since
  const BAR_SLIDE_PX = 10, BAR_TYPED_MS = 1500;
  let barTyped = -Infinity; // when a finger last touched or left a key
  const barSlip = () => barFlow.state(padNow()).kind === 'pad' && barTyped > -Infinity &&
    (padNow() - barTyped < BAR_TYPED_MS || [...padTouches.values()].includes('kbd'));
  const barOver = (b, ev) => {
    const r = b.getBoundingClientRect(), d = TB.LEAVE_PX;
    return ev.clientX >= r.left - d && ev.clientX <= r.right + d && ev.clientY >= r.top - d && ev.clientY <= r.bottom + d;
  };
  for (const el of [barEl, escEl]) {
    el.addEventListener('pointerdown', timed((ev) => {
      ev.preventDefault(); // the focus stays where it is
      const b = ev.target.closest('button');
      if (!b || !b._item || ev.button > 0 || (el === barEl && barDead())) return;
      if (b._item.group === 'pad') return; // the trackpad's ("fingers on the bottom part" below)
      if (b._item.button !== undefined && barSlip()) return;
      if (b._item.button !== undefined) { // down until the finger lifts, wherever that is: to drag with another one
        attempt('setPointerCapture', () => nbEl.setPointerCapture(ev.pointerId));
        clickBarDown(ev, b._item.button);
        return;
      }
      const slides = b._item.id === 'volume';
      attempt('setPointerCapture', () => b.setPointerCapture(ev.pointerId)); // a mouse let go elsewhere ends it as well
      if (b._item.group === 'fkey') bigUsed = true; // as the keys do when touched: letting go of Fn goes back
      barPress.set(ev.pointerId, { b, item: b._item, slide: slides ? TB.createSlide(ev.clientX) : null, out: false });
      b.classList.add('down');
    }));
    el.addEventListener('pointermove', (ev) => {
      const p = barPress.get(ev.pointerId);
      if (!p) return;
      if (p.slide) {
        const n = p.slide.move(ev.clientX);
        if (n) softMods.dropOnce();
        for (let i = 0; i < Math.min(10, Math.abs(n)); i++) barSend([TB.byId('volume').slide[n < 0 ? 0 : 1]]);
        return;
      }
      p.b.classList.toggle('down', barOver(p.b, ev));
    });
    const end = (ev, ok) => {
      const p = barPress.get(ev.pointerId);
      if (!p) return;
      barPress.delete(ev.pointerId);
      p.b.classList.remove('down');
      if (ok && !(p.slide && p.slide.moved()) && barOver(p.b, ev)) attempt('notebook', () => barAct(p.item, ev.clientX, p.b));
      if (p.item.group === 'fkey') barRefresh(); // the page may have gone meanwhile
    };
    el.addEventListener('pointerup', (ev) => end(ev, true));
    el.addEventListener('pointercancel', (ev) => end(ev, false)); // also when the bar begins to scroll
    el.addEventListener('click', (ev) => { // without a finger: a screen reader
      const b = ev.target.closest('button');
      if (b && b._item && !['click', 'pad'].includes(b._item.group) && !byPointer(ev) && !(el === barEl && barDead())) attempt('notebook', () => barAct(b._item, ev.clientX, b));
    });
  }

  // Its settings, in the panel of the buttons
  function barSave() {
    try { localStorage.setItem(NB_BAR_KEY, JSON.stringify({ on: barOn, items: barItems })); } catch (_) { /* private mode */ }
    showBarSettings();
    showShortcuts();
    padWindow = '';
    queueLayout();
  }
  function showBarSettings() {
    tbOn.checked = barOn;
    const name = (id) => I.text(TB.byId(id).name);
    tbAdd.replaceChildren(...[['', I.t('Add…')], ...TB.IDS.filter((id) => !barItems.includes(id)).map((id) => [id, name(id)])].map(([v, text]) => {
      const o = document.createElement('option'); o.value = v; o.textContent = text; return o;
    }));
    tbList.replaceChildren(...barItems.map((id, i) => {
      const row = document.createElement('div'), text = document.createElement('span');
      text.textContent = name(id);
      const first = rowButton('\u2191'), del = rowButton('\u2715');
      first.setAttribute('aria-label', I.t('Move forward'));
      first.disabled = i === 0;
      first.addEventListener('click', (ev) => { ev.stopPropagation(); barItems = TB.move(barItems, id); barSave(); });
      del.setAttribute('aria-label', I.t('Remove'));
      del.addEventListener('click', (ev) => { ev.stopPropagation(); barItems = TB.toggle(barItems, id); barSave(); });
      row.append(text, first, del);
      return row;
    }));
    tbAdd.hidden = tbList.hidden = !barOn;
  }
  tbOn.addEventListener('change', () => { barOn = tbOn.checked; barSave(); });
  tbAdd.addEventListener('change', () => { if (tbAdd.value) { barItems = TB.toggle(barItems, tbAdd.value); barSave(); } });
  I.onChange(() => showBarSettings());
  showBarSettings();
  showShortcuts();

  // ---- fingers on the bottom part ----
  // pointer id -> { x, y (the latest position, for a G2 hand-over), x0, y0 (where it touched), far (the farthest from there) }
  const padPoints = new Map();
  function padKeyAt(ev) {
    const t = ev.target && ev.target.closest ? ev.target : null;
    if (padUp) { // half as high as the others: it also has the lower end of the key above it
      const r = padUp.getBoundingClientRect();
      if (ev.clientX >= r.left && ev.clientX <= r.right && ev.clientY < r.top && r.top - ev.clientY <= 0.4 * r.height) return padUp._key;
    }
    const gap = t && t.closest('#nb-kbd .gap'); // beside A and L of the big keys: theirs
    const b = gap ? padButtons.get(gap.dataset.near) : t && t.closest('#nb-kbd button');
    return b ? b._key : null;
  }
  nbEl.addEventListener('pointerdown', timed((ev) => {
    ev.preventDefault(); // keep the focus where it is, no selection, no page gestures
    ev.stopPropagation();
    // The suggestion strip: its buttons take the tap (click), not the trackpad, unless the trackpad is there
    const inStrip = sugEl.contains(ev.target);
    if (inStrip && (!ev.target.closest('#nb-bar .pad') || barDead())) return;
    const barButton = nbClick.contains(ev.target) ? ev.target.closest('button') : null;
    if (barButton) {
      attempt('setPointerCapture', () => nbEl.setPointerCapture(ev.pointerId));
      clickBarDown(ev, Number(barButton.dataset.b));
      return;
    }
    if (nbPad.contains(ev.target) && ev.clientY <= clickBottom && performance.now() - clickGone < CLICK_GONE_MS) return;
    if (padGone && !inStrip && !nbKbd.contains(ev.target)) return; // the gap under the keys
    const point = { x: ev.clientX, y: ev.clientY, x0: ev.clientX, y0: ev.clientY, far: 0 };
    padPoints.set(ev.pointerId, point);
    attempt('setPointerCapture', () => nbEl.setPointerCapture(ev.pointerId));
    // A mouse has its own pointer: on the keys it only types. Beside a finger that slides on them, another one scrolls
    // with it, and shortly after a slide a tap clicks
    const mouse = ev.pointerType === 'mouse';
    const onKeys = nbKbd.contains(ev.target);
    if (inStrip) { padTouches.set(ev.pointerId, 'bar'); return; } // the trackpad's once it slides
    endWithoutBar();
    const slid = onKeys && !mouse && !keysOnlyType() && (slidIds.size > 0 || clickHeld !== 0 || afterSlide.takes(ev.clientX, ev.clientY));
    if (onKeys && slidIds.size === 0) noteAfter(slid ? (afterSlide.again() ? 'again' : 'click') : (padKeyAt(ev) || {}).code === 'Backspace' ? 'backspace' : 'key');
    if (onKeys && !slid) {
      afterSlide.end();
      clickMore = -Infinity; // typing: the mouse buttons go
      showPale();
      padTouches.set(ev.pointerId, 'kbd');
      barTyped = performance.now();
      keyPad.down(ev.pointerId, padKeyAt(ev), ev.clientX, ev.clientY, mouse);
    } else {
      // (however short its slide is: this finger did not come to type)
      if (slid) { point.far = Infinity; slidIds.add(ev.pointerId); showPale(); }
      padTouches.set(ev.pointerId, 'pad');
      trackpad.down(ev.pointerId, ev.clientX, ev.clientY);
    }
  }));
  nbEl.addEventListener('pointermove', timed((ev) => {
    const p = padPoints.get(ev.pointerId);
    if (!p) return;
    ev.preventDefault();
    p.x = ev.clientX;
    p.y = ev.clientY;
    p.far = Math.max(p.far, Math.hypot(p.x - p.x0, p.y - p.y0));
    if (padTouches.get(ev.pointerId) === 'bar') {
      if (p.far <= BAR_SLIDE_PX) return;
      barTyped = -Infinity;
      endWithoutBar();
      padTouches.set(ev.pointerId, 'pad');
      trackpad.down(ev.pointerId, p.x0, p.y0);
    }
    if (padTouches.get(ev.pointerId) === 'pad') trackpad.move(ev.pointerId, ev.clientX, ev.clientY);
    else keyPad.move(ev.pointerId, ev.clientX, ev.clientY); // a flick key's direction (J2)
  }));
  for (const type of ['pointerup', 'pointercancel']) {
    nbEl.addEventListener(type, timed((ev) => {
      const where = padTouches.get(ev.pointerId);
      const p = padPoints.get(ev.pointerId);
      padTouches.delete(ev.pointerId);
      padPoints.delete(ev.pointerId);
      const slid = slidIds.has(ev.pointerId);
      if (!where) return;
      ev.preventDefault();
      ev.stopPropagation();
      if (where === 'bar') return;
      if (where === 'click') {
        clickBarUp(ev.pointerId);
      } else if (where === 'kbd') {
        barTyped = performance.now();
        if (type === 'pointerup') keyPad.up(ev.pointerId, ev.clientX, ev.clientY);
        else keyPad.cancel(ev.pointerId);
      } else if (type !== 'pointerup') {
        trackpad.cancel(ev.pointerId);
        slidIds.delete(ev.pointerId);
        showPale();
      } else if (slid) {
        liftSlid(ev.pointerId, ev.clientX, ev.clientY, p ? p.far : 0);
      } else {
        trackpad.up(ev.pointerId);
      }
    }));
  }
  nbEl.addEventListener('contextmenu', (ev) => ev.preventDefault());
  // The window's touch handlers (the video's recognizer) must not see these fingers
  for (const t of ['touchstart', 'touchmove', 'touchend']) nbEl.addEventListener(t, (ev) => { ev.stopPropagation(); }, { passive: true });

  // Changes of the split: segments (a fold) and the window size
  if (window.matchMedia) {
    const mq = window.matchMedia('(vertical-viewport-segments: 2)');
    if (mq.addEventListener) mq.addEventListener('change', queueLayout);
  }
  if (navigator.devicePosture && navigator.devicePosture.addEventListener) navigator.devicePosture.addEventListener('change', queueLayout);
  window.addEventListener('resize', queueLayout);
  I.onChange(() => { if (padRows) renderPadKeys(); });
  nbReady = true;
  queueLayout();

  // The paste shortcuts that go to the paste event when clipboard sharing to the host is on:
  //   'normal'   Ctrl+V / Cmd+V (without other modifiers): the host gets Ctrl+V (Cmd+V on macOS)
  //   'terminal' Ctrl+Shift+V: the host gets Ctrl+Shift+V, the paste key of Linux terminals (Ctrl+V there is a
  //              control character: zsh waits for the next character and a later bracketed paste shows "^[[200~")
  // Returns null for any other key
  function pasteShortcut(ev) {
    if (ev.code !== 'KeyV' || ev.altKey || ev.ctrlKey === ev.metaKey) return null;
    if (ev.shiftKey && !ev.ctrlKey) return null;
    if (!clip.ctrl.server() || clip.ctrl.effective().to_host.length === 0) return null;
    return ev.shiftKey ? 'terminal' : 'normal';
  }

  // If no paste event follows the shortcut (e.g. the browser fired none), the paste key is sent as before, so that the
  // host application pastes the host's own clipboard
  let pasteFallback = 0;
  let pasteArmed = null; // the kind of the shortcut waiting for its paste event
  function armPasteFallback(kind) {
    clearTimeout(pasteFallback);
    pasteArmed = kind;
    pasteFallback = setTimeout(() => {
      pasteFallback = 0;
      pasteArmed = null;
      sendPasteKey(kind);
      if (selftest) console.log('SELFTEST clip paste fallback ' + kind);
    }, 400);
  }
  // The paste event arrived: returns the paste key to send after the content (null: the default, Ctrl+V / Cmd+V).
  // A paste without a shortcut (the iPhone's Paste menu, the browser's context menu) uses the default
  function pasteSeen() {
    clearTimeout(pasteFallback);
    pasteFallback = 0;
    const kind = pasteArmed;
    pasteArmed = null;
    return kind === 'terminal' ? () => pasteUnlessHeld('terminal') : null;
  }
  // (false: the page is zoomed, and the notice says that it was not pasted)
  function pasteUnlessHeld(kind) {
    if (heldNow()) return false;
    sendPasteKey(kind);
    return true;
  }

  // The paste key combination on the host, after the content was put on the host clipboard. Modifiers still held are
  // released first, so that only the paste key's own modifiers are held with V. kind 'terminal' sends Ctrl+Shift+V
  // (on a macOS host, Cmd+V: terminals there paste with it as well)
  function sendPasteKey(kind) {
    const mac = /^mac/i.test(hostPlatform);
    const term = kind === 'terminal' && !mac;
    const mod = mac ? 'MetaLeft' : 'ControlLeft';
    const bit = mac ? 8 : 2;
    const all = term ? bit | 1 : bit;
    // src: one dot and letters only (the gateway's srcRE)
    const src = term ? 'clipboard.pasteTerminal' : 'clipboard.paste';
    for (const code of [...pressed]) {
      if (/^(Control|Meta|Alt|Shift)(Left|Right)$/.test(code)) sendKey(code, false, 0, src);
    }
    sendKey(mod, true, bit, src);
    if (term) sendKey('ShiftLeft', true, all, src);
    sendKey('KeyV', true, all, src);
    sendKey('KeyV', false, all, src);
    if (term) sendKey('ShiftLeft', false, bit, src);
    sendKey(mod, false, 0, src);
    if (selftest) console.log('SELFTEST clip paste key sent' + (term ? ' terminal' : ''));
  }

  const safeStorage = {
    getItem(k) { try { return localStorage.getItem(k); } catch (_) { return null; } },
    setItem(k, v) { localStorage.setItem(k, v); },
  };
  const clip = window.Y2Clipboard.createBrowser({
    I, video, storage: safeStorage,
    dom: {
      bar: $('clip-bar'), avail: $('clip-avail'), copy: $('clip-copy'), download: $('clip-download'), row: $('clip-row'),
      send: $('clip-send'), sendTerm: $('clip-send-term'), files: $('clip-files'), fileInput: $('clip-file-input'),
      status: $('clip-status'), state: $('clip-state'), device: $('clip-device'),
      askHint: $('clip-hint'), ask: $('clip-ask'), askText: $('clip-ask-text'), askBox: $('clip-ask-box'), askRetry: $('clip-ask-retry'), askClose: $('clip-ask-close'),
    },
    placeAsk,
    // A paste goes to the host when it is aimed at the remote screen (the input field, the video or the page itself),
    // not at the HUD's own fields
    isInputTarget: (t) => !t || t === sink || t === video || t === document.body || t === document.documentElement,
    pasteKey: () => pasteUnlessHeld('normal'),
    pasteKeyTerminal: () => pasteUnlessHeld('terminal'),
    onPaste: pasteSeen,
    scene: () => scene,
    typeText: (t) => sendText(t, 'paste.secure'),
    // Names appear only on the screen; the self-test log gets the message template (no names)
    notify: (m) => {
      showToast(m, CLIP_NOTICE_MS, 'clip');
      if (selftest) console.log('SELFTEST clip notice ' + m.key);
    },
    log: (s) => { if (selftest) console.log('SELFTEST ' + s); },
    noteError,
  });
  clipRender = clip.render;
  heldHook = (on) => { // null: it was no zoom after all
    if (on === null) { if (heldText === 'maybe') heldText = ''; return; }
    clip.held(on);
    pasteSeen(); // a paste key that still waits is not sent
    heldText = 'zoom'; // (what the next composition is, compositionstart says)
    if (!on) fit.changed(); // the device may have been turned meanwhile
    if (jaHook) jaHook.drop();
    if (sugOnInput) sugOnInput({}); // what was typed meanwhile is not on the computer: no suggestion may replace it there
    if (terminal) terminal.drop();
  };
  if (zoomHeld) heldHook(true);
  selftestSetup.push(() => {
    // The state the page started with (it was set up before the self-test was known to be on)
    console.log(`SELFTEST hud details=${hudDetails.hidden ? 'closed' : 'open'} (restored)`);
    hudState = ''; // log the position too
    queueLayout();
    // For selftest-cdp: deliver a control message as if the gateway had sent it (input_scene, secure_input_refused,
    // capture_closed), and send a raw message on the clipboard channel (checks that the gateway enforces the policy)
    window.__y2SelftestControl = (m) => { onControl(m); return 'ok'; };
    // For selftest-cdp: connect again as the page does by itself after a disconnect (not "Reconnect")
    window.__y2SelftestRetry = () => { captureClosed = null; connect('retry'); return 'ok'; };
    window.__y2SelftestClipRaw = (m) => {
      const c = ch.clipboard;
      if (!c || c.readyState !== 'open') return 'closed';
      c.send(JSON.stringify(m));
      return 'sent';
    };
    window.__y2SelftestClipAuto = () => clip.auto;
  });

  // ---------------- Self-test (#selftest; for checks with a headless browser) ----------------

  // Committed text sent by the self-test: Japanese test data (the words "Japanese text" and "after switching"), written
  // with escapes so that the source has no Japanese characters. gateway/cmd/selftest-cdp expects exactly these strings
  // in the echo lines (main.go: the TEXT round trip and the text method checks)
  const SELFTEST_TEXT_JA = '\u65e5\u672c\u8a9e\u30c6\u30ad\u30b9\u30c8';
  const SELFTEST_TEXT_AFTER_SWITCH = '\u5207\u308a\u66ff\u3048\u5f8c';

  function runSelftest() {
    console.log('SELFTEST control open');
    setTimeout(() => {
      ptr.x = 0.25; ptr.y = 0.75; ptr.moved = true; flushMotion();
      sendInput({ t: 'button', x: 0.25, y: 0.75, b: 1 });
      sendInput({ t: 'button', x: 0.25, y: 0.75, b: 0 });
      ptr.wy = 120; flushMotion();
      sendKey('KeyA', true, 1, 'selftest'); sendKey('KeyA', false, 1, 'selftest');
      sendText(SELFTEST_TEXT_JA, 'selftest');
      sendKey('KeyB', true, 0, 'selftest'); // left pressed; released by release_all
      console.log('SELFTEST input sent');
      const t = pc && pc.getTransceivers()[0];
      console.log('SELFTEST video direction=' + (t && t.currentDirection));
      setTimeout(() => {
        releaseAll('selftest');
        selftestTextMethod();
        selftestCursor().catch((e) => console.log('SELFTEST cursor failed ' + e));
      }, 500);
    }, 1500);
  }

  // What arrives of the computer's sound (selftest-cdp -sound). Hz: the strongest pitch that is played
  selftestSetup.push(() => {
    let an = null;
    window.__y2SelftestSound = async () => {
      const r = { Packets: 0, Lost: 0, Energy: 0, Frames: 0, Hz: 0, Mark: !$('st-sound').hidden, Playing: !sound.element.paused };
      for (const s of (await pc.getStats()).values()) {
        if (s.type !== 'inbound-rtp') continue;
        if (s.kind === 'audio') { r.Packets = s.packetsReceived; r.Lost = s.packetsLost; r.Energy = s.totalAudioEnergy || 0; }
        else r.Frames = s.framesDecoded || 0;
      }
      if (r.Playing && sound.element.srcObject) {
        const ac = new AudioContext();
        an = ac.createAnalyser();
        an.fftSize = 8192;
        ac.createMediaStreamSource(sound.element.srcObject).connect(an);
        await new Promise((ok) => setTimeout(ok, 600));
        const f = new Float32Array(an.frequencyBinCount);
        an.getFloatFrequencyData(f);
        r.Hz = f.indexOf(Math.max(...f)) * ac.sampleRate / an.fftSize;
        await ac.close();
      }
      return JSON.stringify(r);
    };
  });

  // Turn the setting "Draw the host cursor locally" off and on again, and check that the helper's drawing mode goes
  // embedded -> client and back while the same connection continues (no input is sent; also used with the real helper:
  // selftest-cdp -cursor-toggle)
  selftestSetup.push(() => {
    // Japanese input check (selftest-cdp -ime): set the zoom, and report the positions of the input field, the text being
    // composed and the HUD (never the content)
    window.__y2SelftestView = (s, tx, ty) => {
      Object.assign(view, { s, tx, ty });
      applyView();
      return `${view.s},${view.tx},${view.ty}`;
    };
    // F1 and key row check: kbH > 0 makes the visible area kbH pixels shorter (a software keyboard at the bottom), 0
    // restores it. Returns the rectangles of the video, the HUD and the key row
    // kbH: the keyboard's height (0: none). shift: how far the visible area is scrolled down in the page, as Safari
    // does while the keyboard is open (2026-12-22)
    window.__y2SelftestKeyboard = (kbH, shift) => {
      const s = Math.max(0, shift || 0);
      fakeViewport = kbH > 0 ? { offsetLeft: 0, offsetTop: s, width: window.innerWidth, height: window.innerHeight - kbH - s, scale: 1 } : null;
      layoutHud();
      placeToast();
      placeAsk(null);
      const r = (el) => { const b = el.getBoundingClientRect(); return { l: b.left, t: b.top, r: b.right, b: b.bottom }; };
      return JSON.stringify({ stage: r(stage), hud: r(hud), row: keyrow.hidden ? null : r(keyrow), visible: window.innerHeight - Math.max(0, kbH),
        layout: hud.dataset.layout || '', docked: keyrow.classList.contains('docked') });
    };
    // Shows the banner of a pending settings change (null hides it)
    window.__y2SelftestTrial = (t) => { showSettingsTrial(t); return 'ok'; };
    // The web version: v is what the server is taken to report on later connections ('' for the real one)
    window.__y2SelftestWebVersion = (v) => { webFake = v || ''; return webLoaded; };
    // Where the notice is, with what it must stay clear of (M-11, 2026-12-22)
    window.__y2SelftestToast = () => {
      placeToast();
      const r = (el) => { if (el.hidden || el.getClientRects().length === 0) return null; const b = el.getBoundingClientRect(); return { l: b.left, t: b.top, r: b.right, b: b.bottom }; };
      const v = visibleArea();
      return JSON.stringify({ toast: r(toast), hud: r(hud), details: r(hudDetails), row: r(keyrow),
        vtop: v ? v.offsetTop : 0, vbottom: v ? v.offsetTop + v.height : window.innerHeight, layout: hud.dataset.layout || '' });
    };
    // Notebook layout: the rectangles of the parts, the keys that do not fit, the page's scroll size and the pointer.
    // notice: show a notice first (to check that it does not cover the bar or the keyboard)
    window.__y2SelftestNotebook = (notice) => {
      if (notice) showToast(notice, 4000);
      placeToast();
      const r = (el) => { if (el.hidden || el.getClientRects().length === 0) return null; const b = el.getBoundingClientRect(); return { l: b.left, t: b.top, r: b.right, b: b.bottom }; };
      const kb = nbKbd.getBoundingClientRect();
      let outside = 0, narrow = 0;
      for (const b of padButtons.values()) {
        const k = b.getBoundingClientRect();
        if (k.left < kb.left - 1 || k.right > kb.right + 1 || k.top < kb.top - 1 || k.bottom > kb.bottom + 1) outside++;
        if (k.width < 14) narrow++;
      }
      const se = document.scrollingElement || document.documentElement;
      return JSON.stringify({ on: !!nbActive, source: nbActive ? nbActive.source : '', layout: hud.dataset.layout || '',
        stage: r(stage), video: r(video), hud: r(hud), details: r(hudDetails), row: r(keyrow), nb: r(nbEl), strip: r(sugEl), kbd: r(nbKbd), pad: r(nbPad),
        toast: r(toast), keys: padButtons.size, outside, narrow, scrollW: se.scrollWidth, scrollH: se.scrollHeight,
        w: window.innerWidth, h: window.innerHeight, x: ptr.x, y: ptr.y, vidW: video.videoWidth, vidH: video.videoHeight,
        saR: parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--y2-sa-right')) || 0,
        saB: parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--y2-sa-bottom')) || 0 });
    };
    // Draws the own keyboard for a platform and a layout (null: the host's own again) at the size of the window now and
    // tells how its rows stand against each other (in keys), the margins and the labels that do not fit in English or in
    // Japanese (the language it leaves on)
    let padWas = null;
    window.__y2SelftestPad = (platform, layout) => {
      if (!padWas) padWas = [hostPlatform, window.Y2KeyInput.hostLayout(), I.lang()];
      hostPlatform = platform === null ? padWas[0] : platform;
      window.Y2KeyInput.setHostLayout(platform === null ? padWas[1] : layout);
      const cut = [];
      for (const l of platform === null ? [padWas[2]] : ['en', 'ja']) {
        I.setLang(l);
        renderPadKeys();
        for (const b of padButtons.values()) {
          const [w, h, rw, rh] = padLabelRoom(b);
          if (w > rw + 0.5 || h > rh + 0.5) cut.push(l + ' ' + b.dataset.id);
        }
      }
      if (platform === null) padWas = null;
      const x = (id) => { const b = padButtons.get(id).getBoundingClientRect(); return b.left + b.width / 2; };
      const unit = (x('k-KeyP') - x('k-KeyQ')) / 9;
      const rows = [...nbKbd.children].map((r) => [r.firstChild.getBoundingClientRect().left,
        window.innerWidth - r.lastChild.getBoundingClientRect().right]);
      // Enter over two rows (jp): points on it (its left end above, its lower part, the gap between the rows, its notch)
      // and which key a finger hits there; the keys beside it that it covers somewhere
      const hit = (px, py) => { const b = (document.elementFromPoint(px, py) || nbKbd).closest('#nb-kbd button'); return b ? b.dataset.id : ''; };
      const ent = padButtons.get('k-Enter');
      let tall = null;
      if (ent._key.tall) {
        const r = ent.getBoundingClientRect();
        const h1 = (r.height - PAD_GAP) / 2, mid = r.left + (ent._notch + r.width) / 2;
        const at = { up: [r.left + 3, r.top + h1 / 2], low: [mid, r.bottom - h1 / 2], gap: [mid, r.top + r.height / 2], notch: [r.left + ent._notch / 4, r.bottom - h1 / 2] };
        const covered = [];
        for (const id of ['k-BracketRight', 'k-Backslash', 'k-Backspace', 'm-shift-r']) {
          const q = padButtons.get(id).getBoundingClientRect();
          for (const px of [q.left + 2, q.right - 2]) for (const py of [q.top + 2, q.bottom - 2]) if (hit(px, py) !== id) covered.push(id);
        }
        tall = { at, hits: Object.fromEntries(Object.entries(at).map(([n, p]) => [n, hit(...p)])), covered };
      }
      return JSON.stringify({ tall, enters: [...padButtons.values()].filter((b) => b._key.code === 'Enter').length, unit, oneQ: (x('k-KeyQ') - x('k-Digit1')) / unit, qa: (x('k-KeyA') - x('k-KeyQ')) / unit,
        az: (x('k-KeyZ') - x('k-KeyA')) / unit, keyW: padButtons.get('k-KeyF').getBoundingClientRect().width, cut,
        minL: Math.min(...rows.map((r) => r[0])), minR: Math.min(...rows.map((r) => r[1])),
        minFont: Math.min(...[...padButtons.values()].map((b) => parseFloat(getComputedStyle(b).fontSize))),
        marks: ['F', 'J'].filter((c) => getComputedStyle(padButtons.get('k-Key' + c), '::after').width === '10px').length });
    };
    // Draws the big keys (a page, for a platform and a layout; null: the host's own again) at the size of the window now
    // and tells what is wrong with them, the keys and what they type, and the widths of the letters and of all keys.
    let bigWas = null;
    // kind: the keys to draw, 'big' or one of the Mac's
    window.__y2SelftestKeysDefault = (v) => { keysDefault = v; barOn = v !== 'full'; nbGain = nbGainSel.value = barOn ? 'none' : 'keys'; if (barRefresh) barRefresh(); queueLayout(); return 'ok'; };
    window.__y2SelftestBig = (platform, layout, page, ja, kind = 'big') => {
      const c = nbWidth();
      if (!bigWas) bigWas = [hostPlatform, window.Y2KeyInput.hostLayout(), I.lang(), nbKeys[c], c, jaOn];
      if (platform === null) {
        [hostPlatform] = bigWas;
        window.Y2KeyInput.setHostLayout(bigWas[1]);
        I.setLang(bigWas[2]);
        nbKeys[bigWas[4]] = bigWas[3];
        jaOn = bigWas[5];
        bigWas = null;
        bigPage = 'abc';
        renderPadKeys();
        layoutHud();
        return 'ok';
      }
      hostPlatform = platform;
      window.Y2KeyInput.setHostLayout(layout);
      nbKeys[c] = kind;
      bigPage = page;
      jaOn = ja;
      const wrong = [];
      let keys = [], sizes = null;
      for (const l of ['en', 'ja']) {
        I.setLang(l);
        renderPadKeys();
        layoutHud();
        const kb = nbKbd.getBoundingClientRect();
        for (const b of padButtons.values()) {
          const [w, h, rw, rh] = padLabelRoom(b);
          if (w > rw + 0.5 || h > rh + 0.5) wrong.push(`${l} ${b.dataset.id}: label cut`);
          const r = b.getBoundingClientRect();
          if (r.left < kb.left + 1 || r.right > kb.right - 1 || r.top < kb.top || r.bottom > kb.bottom + 0.5) wrong.push(`${l} ${b.dataset.id}: outside`);
          const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          if (!hit || hit.closest('#nb-kbd button') !== b) wrong.push(`${l} ${b.dataset.id}: covered`);
        }
        // (Enter over two rows also fills the end of the lower one)
        const ent = padButtons.get('k-Enter'), end = ent.getBoundingClientRect();
        const under = ent._key.tall ? ent.parentNode.nextSibling : null;
        const rows = [...nbKbd.children].map((r) => (r === under ? end : r.lastChild.getBoundingClientRect()).right - r.firstChild.getBoundingClientRect().left);
        if (kind === 'big') {
          const beside = padButtons.get('long').getBoundingClientRect();
          if (Math.abs(end.bottom - beside.bottom) > 1 || end.left < beside.right || end.left - beside.right > 4) wrong.push(l + ' Enter does not end the last row');
        }
        for (const b of [nbIos, nbSize, ...(ja ? [nbTwelve] : [])]) {
          const r = b.getBoundingClientRect();
          if (r.width < 30 || r.right > window.innerWidth) wrong.push(`${l} ${b.id}: not on the strip`);
        }
        if (Math.max(...rows) - Math.min(...rows) > 4) wrong.push(l + ' the rows have different widths');
        const all = [...padButtons.values()].map((b) => b.getBoundingClientRect());
        const pad = nbPad.getBoundingClientRect();
        const se = document.scrollingElement;
        if (se.scrollHeight > se.clientHeight + 1 || se.scrollWidth > se.clientWidth + 1) wrong.push(l + ' the page scrolls');
        const q = padButtons.get('k-KeyQ');
        sizes = { letter: q ? q.getBoundingClientRect().width : 0, minW: Math.min(...all.map((r) => r.width)), rowH: all[0].height, kbd: kb.height, pad: pad.height,
          minFont: Math.min(...[...padButtons.values()].map((b) => parseFloat(getComputedStyle(b).fontSize))) };
      }
      keys = [...padButtons.values()].map((b) => ({ id: b._key.id, code: b._key.code || '', kind: b._key.kind, shift: !!b._key.shift, label: b._key.kind === 'key' ? I.text(b._key.label) : '' }));
      // where the letters are (the Japanese input must not move them)
      const letters = [...padButtons.values()].filter((b) => /^k-Key[A-Z]$/.test(b.dataset.id)).map((b) => {
        const r = b.getBoundingClientRect();
        return [b.dataset.id.slice(5), r.left, r.top, r.width, r.height].map((v) => (typeof v === 'number' ? v.toFixed(1) : v)).join(' ');
      }).join(', ');
      return JSON.stringify({ wrong, keys, letters, space: padButtons.get('k-Space').getBoundingClientRect().width, ...sizes });
    };
    // The suggestion strip's state (E1): the dictionary, the words shown, why it is off, what is learned and stored
    window.__y2SelftestSuggest = () => {
      let stored = null;
      try { stored = localStorage.getItem(SUG_WORDS_KEY); } catch (_) { /* private mode */ }
      return JSON.stringify({ words: sugDict ? sugDict.size : 0, url: sugDictUrl, cache: sugDictCache, shown: sugShown,
        stop: sugStopReason(), wordLen: [...sugTracker.word()].length, learn: sugLearn, learned: Object.keys(sugLearned).length, stored,
        trace: swipeTrace.style.display !== 'none' });
    };
    window.__y2SelftestJa = () => {
      const r = jaComposer.reading();
      const se = document.scrollingElement;
      const kb = nbKbd.getBoundingClientRect();
      const kanaKeys = [...nbKbd.querySelectorAll('button.kana')].map((b) => b.getBoundingClientRect());
      const g = flickGuide.hidden ? null : flickGuide.querySelector('span.on');
      return JSON.stringify({ on: jaOn, available: jaAvailable, stop: jaStopReason(), readingLen: [...r].length,
        reading: r, mode: jaPadMode(), flickRows: nbKbd.querySelectorAll('.nb-row.flick').length, kbdH: kb.height,
        kbdBottom: kb.bottom, innerH: window.innerHeight, kanaKeys: kanaKeys.length,
        kanaMinW: kanaKeys.length ? Math.min(...kanaKeys.map((b) => b.width)) : 0,
        kanaMinH: kanaKeys.length ? Math.min(...kanaKeys.map((b) => b.height)) : 0,
        guide: flickGuide.hidden ? '' : (g ? g.textContent : '?'),
        fresh: !!r && jaFresh(), cands: jaFresh() ? jaCands.map((c) => c.t) : [], sel: jaSel,
        split: jaSplit, auto: jaAuto, readText: jaRead.textContent, pairs: Object.keys(jaPairs).length,
        storedPairs: localStorage.getItem(JA_PAIRS_KEY) || '',
        shown: sugButtons.map((b) => b.textContent), readShown: !jaRead.hidden, enShown: !sugEn.hidden,
        scrolled: window.scrollX !== 0 || window.scrollY !== 0 || se.scrollHeight > se.clientHeight + 1 });
    };
    // sets the Japanese input and its layout at once (the size checks of the 12-key layout)
    window.__y2SelftestJaSet = (on, flick) => {
      jaOn = on;
      jaFlick = flick;
      jaShowKey();
      sugShow();
      return jaPadMode();
    };
    window.__y2SelftestIme = () => {
      const r = (el) => { const b = el.getBoundingClientRect(); return { l: b.left, t: b.top, r: b.right, b: b.bottom }; };
      const bd = imeBounds();
      return JSON.stringify({ anchor: imeAnchorPoint(), sink: r(sink), preedit: preedit.hidden ? null : r(preedit), hud: r(hud),
        bounds: { l: bd.l, t: bd.t, r: bd.r, b: bd.b }, toast: !toast.hidden });
    };
    window.__y2SelftestCursorToggle = async () => {
      const waitMode = (m) => new Promise((resolve, reject) => {
        const t0 = performance.now();
        const id = setInterval(() => {
          if (cursorMode && cursorMode.mode === m) { clearInterval(id); resolve(); } else if (performance.now() - t0 > 5000) { clearInterval(id); reject(new Error('cursor mode did not become ' + m)); }
        }, 50);
      });
      try {
        if (!cursorMode) throw new Error('cursor_mode not received');
        const before = pc;
        if (!curBox.checked) { curBox.click(); await waitMode('client'); }
        curBox.click();
        await waitMode('embedded');
        curBox.click();
        await waitMode('client');
        console.log(`SELFTEST cursor toggle ok same_connection=${pc === before && pc.connectionState === 'connected'}`);
      } catch (e) {
        console.log('SELFTEST cursor toggle failed ' + e.message);
      }
    };
  });

  // Host cursor: local mouse movement makes it the CSS cursor, host-side movement draws it on top, turning the setting
  // off switches to drawing into the video (without disconnecting), and turning it on again switches back
  async function selftestCursor() {
    const waitFor = (cond, ms) => new Promise((resolve, reject) => {
      const t0 = performance.now();
      const id = setInterval(() => {
        if (cond()) { clearInterval(id); resolve(); } else if (performance.now() - t0 > ms) { clearInterval(id); reject(new Error('timed out')); }
      }, 50);
    });
    const moveMouse = (fx, fy) => {
      const r = video.getBoundingClientRect();
      video.dispatchEvent(new PointerEvent('pointermove', { pointerType: 'mouse', bubbles: true,
        clientX: r.left + r.width * fx, clientY: r.top + r.height * fy }));
    };
    const cssApplied = () => /image-set\(|url\(/.test(getComputedStyle(video).cursor);
    // Moves again until it is seen: a movement on the host side can come right after ours, between two looks
    const moveUntilCss = (fx, fy) => waitFor(() => {
      if (hostCursor.desc.startsWith('css kind=mouse')) return true;
      moveMouse(fx, fy);
      return false;
    }, 3000);
    if (!cursorMode || !cursorMode.modes.includes('embedded')) return;
    // Headless Chrome starts as a device without a mouse (touch drawing). Mouse movement switches to mouse drawing
    await waitFor(() => cursorMode && cursorMode.mode === 'client' && hostCursor.desc.startsWith('overlay'), 8000);
    await moveUntilCss(0.3, 0.3);
    console.log('SELFTEST cursor css applied=' + cssApplied());
    // Host-side movement (every 3 seconds with the mock) draws it on top at that position
    await waitFor(() => hostCursor.desc === 'overlay kind=mouse pos=host', 5000);
    const o = $('host-cursor').getBoundingClientRect();
    console.log(`SELFTEST cursor overlay visible=${!$('host-cursor').hidden && o.width > 0}`);
    // Setting off -> embedded -> on again -> client (without disconnecting)
    const pcBefore = pc;
    curBox.click();
    await waitFor(() => cursorMode && cursorMode.mode === 'embedded', 3000);
    console.log(`SELFTEST cursor off css=${cssApplied()} overlay=${!$('host-cursor').hidden}`);
    curBox.click();
    await waitFor(() => cursorMode && cursorMode.mode === 'client', 3000);
    await moveUntilCss(0.6, 0.4);
    console.log(`SELFTEST cursor restored css=${cssApplied()} same_connection=${pc === pcBefore && pc.connectionState === 'connected'}`);
  }

  // Switching how committed text is entered: press the button to switch to the clipboard method and send committed text
  // (does nothing if it cannot switch)
  function selftestTextMethod() {
    if (!textMethod || tmToggle.disabled || textMethod.method !== 'ibus') return;
    tmToggle.click();
    const wait = setInterval(() => {
      if (textMethod && textMethod.method === 'clipboard') {
        clearInterval(wait);
        sendText(SELFTEST_TEXT_AFTER_SWITCH, 'selftest');
      }
    }, 50);
  }

  // ---------------- Display language ----------------
  // The HUD Details select: "auto" (the server's default for devices, then the browser language), "en" or "ja".
  // The choice is saved per device (Y2I18n.setDevicePref). Static texts and the texts shown with messages
  // (Y2I18n.setText) switch at once, without reconnecting
  const langSel = $('lang-select');
  langSel.value = I.devicePref();
  langSel.addEventListener('change', () => {
    I.setDevicePref(langSel.value);
    langSel.value = I.devicePref();
    langSel.blur(); // do not keep the focus on the select (physical keys go to the host again)
    if (selftest) console.log(`SELFTEST lang pref=${I.devicePref()} lang=${I.lang()}`);
  });
  I.onChange((l) => {
    langSel.value = I.devicePref();
    queueLayout(); // the HUD's texts changed length
    if (selftest) console.log('SELFTEST lang changed lang=' + l);
  });

  // ---------------- Server settings (docs/SETTINGS.md) ----------------

  // Use the device defaults (the server's client_defaults) for items not changed on this device. Values changed on the
  // device (localStorage) take precedence
  function applyClientDefaults(d) {
    if (!d || typeof d !== 'object') return;
    const used = [];
    if (typeof d.low_latency === 'boolean' && storedBool(LOWLAT_KEY) === null) {
      lowLatency = d.low_latency;
      lowlatBox.checked = lowLatency;
      used.push('lowlat=' + (lowLatency ? 1 : 0));
    }
    if (typeof d.cursor_local === 'boolean' && storedBool(CURSOR_KEY) === null) {
      cursorLocal = d.cursor_local;
      curBox.checked = cursorLocal;
      cursorAsked = '';
      if (cursorMode) onCursorMode(cursorMode);
      used.push('cursor=' + (cursorLocal ? 1 : 0));
    }
    if (typeof d.hud_details === 'boolean' && storedBool(HUD_KEY) === null) {
      setDetailsOpen(d.hud_details, false);
      used.push('hud=' + (d.hud_details ? 1 : 0));
    }
    // Display language ("auto", "en" or "ja"): used only when the device has no choice of its own (Y2I18n resolves it)
    if (typeof d.language === 'string') {
      I.setServerDefault(d.language);
      if (I.devicePref() === 'auto') used.push('lang=' + d.language);
    }
    if (selftest) console.log('SELFTEST client_defaults ' + (used.join(' ') || 'none'));
  }

  // The banner while a settings change waits for confirmation (when connected with new settings). Counts down the time
  // left and disappears at the deadline, when the gateway restarts with the previous settings. If those cannot be
  // restored, the gateway keeps running and tries again: the banner then says so and stays
  const TRIAL_RECHECK_MS = 5000;
  const trialBox = $('settings-trial');
  const trialText = $('settings-trial-text');
  let trialTimer = null;
  let trialDeadline = 0;
  function showSettingsTrial(t) {
    if (t && t.revert_failed === true && t.remaining_ms === 0) {
      hideSettingsTrial();
      I.setText(trialText, msg('The previous settings could not be restored. Trying again.'));
      trialBox.hidden = false;
      setTimeout(recheckSettingsTrial, TRIAL_RECHECK_MS);
      return;
    }
    if (!t || typeof t.remaining_ms !== 'number' || t.remaining_ms <= 0) {
      hideSettingsTrial();
      return;
    }
    trialDeadline = performance.now() + t.remaining_ms;
    const tick = () => {
      const left = Math.ceil((trialDeadline - performance.now()) / 1000);
      if (left <= 0) {
        hideSettingsTrial();
        setTimeout(recheckSettingsTrial, TRIAL_RECHECK_MS);
        return;
      }
      I.setText(trialText, msg('Trying the new settings. They will be reverted in {seconds} s.', { seconds: left }));
    };
    tick();
    if (!trialTimer) trialTimer = setInterval(tick, 1000);
    if (trialBox.hidden && selftest) console.log('SELFTEST settings_trial remaining_ms=' + t.remaining_ms);
    trialBox.hidden = false;
  }
  function hideSettingsTrial() {
    trialBox.hidden = true;
    if (trialTimer) { clearInterval(trialTimer); trialTimer = null; }
  }
  // Asks whether the change is still pending
  let trialChecking = false;
  async function recheckSettingsTrial() {
    if (trialChecking || trialTimer) return;
    trialChecking = true;
    let s = null;
    try {
      const r = await fetch('/api/session', { credentials: 'same-origin', headers: window.Y2Session.headers() });
      s = await r.json();
    } catch (_) {
      // The gateway is restarting, or the network failed for a moment: a banner that is shown stays until it is known
      setTimeout(recheckSettingsTrial, TRIAL_RECHECK_MS);
      return;
    } finally {
      trialChecking = false;
    }
    if (!trialTimer) showSettingsTrial(s && s.settings_trial);
    noteSettingsEdited(s);
  }
  // The time to confirm is over, but nothing was reverted: otherwise the page would look as if it had been. Once per page
  let editedNoted = false;
  function noteSettingsEdited(s) {
    if (editedNoted || !s || s.settings_edited !== true) return;
    editedNoted = true;
    showToast(msg('The new settings were not confirmed, but they stay until the gateway is restarted, because the settings file was edited meanwhile.'), 15000, 'settings');
  }
  async function settingsAction(action) {
    $('settings-keep').disabled = $('settings-revert').disabled = true;
    try {
      const r = await fetch('/api/settings/' + action, { method: 'POST', credentials: 'same-origin', headers: window.Y2Session.headers({ 'Content-Type': 'application/json' }), body: '{}' });
      const j = await r.json().catch(() => ({}));
      if (selftest) console.log(`SELFTEST settings_${action} status=${r.status}`);
      // still pending when it could not be done (500): the banner and its buttons stay
      if (r.ok || j.error === 'no_trial' || j.error === 'edited') hideSettingsTrial();
      if (r.ok) {
        showToast(action === 'confirm' ? msg('The new settings were kept.')
          : msg('Reverting to the previous settings. The page reconnects when the gateway has restarted.'), TOAST_MS, 'settings');
      } else {
        // The gateway's message (English) is the key, so a translation can be added to web/i18n/ja.js
        showToast(typeof j.message === 'string' && j.message ? msg(j.message)
          : msg('Could not confirm or revert the settings change.'), TOAST_MS, 'settings');
      }
    } catch (e) {
      noteError('settings ' + action, e);
    } finally {
      $('settings-keep').disabled = $('settings-revert').disabled = false;
    }
  }
  $('settings-keep').addEventListener('click', () => settingsAction('confirm'));
  $('settings-revert').addEventListener('click', () => settingsAction('revert'));

  // ---- The terminal (web/terminal.js, docs/TERMINAL.md) ----
  // Its button is there only when the gateway has terminals (/api/session: shell). Its files are loaded when it is opened
  // for the first time, and its channel is made then, too: without it, nothing differs
  const termOpen = $('term-open');
  let termConv = false;
  let termFiles = null;
  function loadTerminal() {
    if (termFiles) return termFiles;
    const add = (tag, attrs) => new Promise((resolve, reject) => {
      const e = document.createElement(tag);
      e.onload = resolve;
      e.onerror = () => reject(new Error('cannot load ' + (attrs.src || attrs.href)));
      Object.assign(e, attrs);
      document.head.appendChild(e);
    });
    const script = (src) => add('script', { src, async: false }); // in this order
    termFiles = Promise.all([add('link', { rel: 'stylesheet', href: '/vendor/xterm/xterm.css' }), add('link', { rel: 'stylesheet', href: '/terminal.css' }),
      script('/webauthn.js'), script('/vendor/xterm/xterm.js'), script('/vendor/xterm/addon-unicode11.js'), script('/termkeys.js'), script('/terminal.js')]);
    termFiles.catch(() => { termFiles = null; });
    return termFiles;
  }
  // Returns null while the page connects by itself, and false if it takes the user to connect again: the gateway takes one
  // such channel for each connection, and it was closed; or the page does not connect by itself
  function terminalChannel() {
    if (!pc || !ch.control || ch.control.readyState !== 'open') return captureClosed || replaced || idleClosed ? false : null;
    if (!ch.terminal) ch.terminal = pc.createDataChannel('terminal', { ordered: true });
    return /^(connecting|open)$/.test(ch.terminal.readyState) ? ch.terminal : false;
  }
  termOpen.addEventListener('click', async (ev) => {
    ev.stopPropagation();
    if (terminal || termOpen.disabled) return;
    termOpen.disabled = true;
    try {
      await loadTerminal();
      releaseAll('terminal');
      terminal = window.Y2Terminal.open({
        channel: terminalChannel,
        canConvert: () => termConv,
        held: heldNow,
        onState: showPageFitSoon, // (not at once: see heldNow)
        onClose: () => {
          terminal = null;
          showPageFitSoon();
          if (fieldBelow !== null) { autoKbd.field(fieldBelow); fieldBelow = null; }
          termOpen.focus({ preventScroll: true });
          termOpen.blur();
        },
        log: (s) => { if (selftest) console.log('SELFTEST ' + s); },
      });
    } catch (e) {
      noteError('terminal', e);
      showToast(msg('The terminal could not be loaded. Reload the page and try again.'), 5000);
    } finally {
      termOpen.disabled = false;
    }
  });

  // Receive the information for the logged-in client (host keyboard layout, device defaults, pending confirmation) before
  // connecting (low-latency playback is decided when connecting, so the defaults must be known first). If it cannot be
  // received, the built-in defaults stay
  // Returns false if the session is not valid (the page then goes back to the login page)
  async function loadSession() {
    try {
      const r = await fetch('/api/session', { credentials: 'same-origin', headers: window.Y2Session.headers() });
      const s = await r.json();
      if (s.selftest === true) enableSelftest();
      if (!s.authenticated) {
        await backToLogin();
        return false;
      }
      if (s.host_layout_info) applyHostLayout(s.host_layout_info);
      else if (s.host_layout && window.Y2KeyInput) window.Y2KeyInput.setHostLayout(s.host_layout);
      applyClientDefaults(s.client_defaults);
      showSettingsTrial(s.settings_trial);
      noteSettingsEdited(s);
      sound.allow(s.sound === true);
      noteWebVersion(s.web_version, false);
      twoNetworks = s.two_networks === true;
      sugSetDicts(s.dicts);
      if (jaHook) jaHook.setAvailable(s.conv === true);
      termConv = s.conv === true;
      termOpen.hidden = s.shell !== true;
    } catch (_) {
      /* keep the defaults */
    }
    return true;
  }

  loadSession().then((ok) => { if (ok) connect('initial'); });
})();
