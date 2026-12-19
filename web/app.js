// y2-remote クライアント（フェーズ1a）。ビルド不要・外部依存なし。
// ログイン済みのときだけ配信される（未認証なら / はログイン画面になる）。
'use strict';

(() => {
  const $ = (id) => document.getElementById(id);
  const video = $('video');
  const sink = $('sink');
  const ui = {
    conn: $('st-conn'), fps: $('st-fps'), size: $('st-size'), drop: $('st-drop'),
    platform: $('st-platform'), focus: $('st-focus'), echo: $('st-echo'), sent: $('st-sent'),
    kbd: $('st-kbd'), tm: $('st-tm'), alert: $('st-alert'),
  };
  const tmRow = $('tm-row');
  const tmToggle = $('tm-toggle');
  const tmWarning = $('tm-warning');
  const kbdBtn = $('kbd-toggle');
  const reconnectBtn = $('reconnect');
  const zoomBtn = $('zoom-reset');
  let touchRec = null; // タッチの判定器（下で作る。web/touch.js）
  const lowlatBox = $('lowlat');
  const curRow = $('cur-row');
  const curBox = $('cur-local');
  const stCur = $('st-cur');
  const stPlay = $('st-play');
  // 変換中の文字の枠・知らせ・無操作の予告（2026-12-19）
  const preedit = $('preedit');
  const toast = $('toast');
  const idleWarnEl = $('idle-warn');
  let imeAnchor = null;      // 入力欄を置く基準（映像の正規化座標 {x, y}）。最後にクリック・タップした位置、マウスではホストのカーソル
  let imePlaceQueued = false;
  let imeSinkPos = null;     // 入力欄の今の位置 {left, top}（変換中は動かさない）
  const kf = { form: $('kf'), input: $('kf-input'), enter: $('kf-enter'), send: $('kf-send'), status: $('kf-status') };
  // #selftest：自動で入力を送る自己テスト。#selftest-touch：ログだけ出し、操作は外部（DevTools Protocol）から行う
  const selftest = location.hash.startsWith('#selftest');
  const selftestAuto = location.hash === '#selftest';

  function setStatus(el, text, cls) {
    el.textContent = text;
    el.className = cls || '';
  }

  // ---------------- 接続 ----------------

  let ws = null;
  let pc = null;
  let ch = {};          // DataChannel（motion / input / control）
  let inSeq = 0;        // input チャネルの通し番号（PeerConnection ごとに 1 から）
  let retryTimer = null;
  let replaced = false; // 別のクライアントに置き換えられたら自動再接続しない
  let idleClosed = false; // 無操作で切断されたら自動再接続しない（「再接続」のボタンで接続し直す。2026-12-19）
  let imeNoticeShown = false; // この接続で「ホストの入力ソースは使えません」を出したか（接続ごとに一度だけ）
  let videoRejected = false;
  // この接続を始めた理由（control が開いたら client_event の connect_* でゲートウェイに知らせ、監査ログに残す）
  // initial：ページを開いた、retry：切断の後の自動の再接続、reconnect：「再接続」のボタン、pageshow：ページの復帰
  let connectReason = 'initial';

  function connect(reason) {
    clearTimeout(retryTimer);
    retryTimer = null;
    teardown();
    connectReason = reason || 'initial';
    showTextMethod(null); // 切り替えはセッションの間だけ。新しい接続ではヘルパーの通知を待つ
    setStatus(ui.conn, 'シグナリング接続中…', 'warn');
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    ws = new WebSocket(`${proto}//${location.host}/ws`);
    ws.onopen = startPeer;
    ws.onmessage = (ev) => onSignal(JSON.parse(ev.data));
    ws.onclose = async () => {
      teardown();
      if (idleClosed) {
        setStatus(ui.conn, '操作がなかったため切断しました（「再接続」で接続し直せます）', 'bad');
        if (selftest) console.log('SELFTEST idle disconnected');
        return;
      }
      if (replaced) {
        setStatus(ui.conn, '別のクライアントが接続しました（「再接続」で取り戻せます）', 'bad');
        return;
      }
      if (!(await stillLoggedIn())) return;
      if (ws || retryTimer) return; // 待っている間に、ほかの経路（表示に戻った・ボタン）で接続し直した
      setStatus(ui.conn, '切断（2 秒後に再接続）', 'bad');
      retryTimer = setTimeout(() => connect('retry'), 2000);
    };
  }

  // ログインセッションが失効していればログイン画面へ戻す
  async function stillLoggedIn() {
    try {
      const r = await fetch('/api/session', { credentials: 'same-origin' });
      const s = await r.json();
      if (!s.authenticated) {
        location.replace('/');
        return false;
      }
      showSettingsTrial(s.settings_trial);
    } catch (_) { /* ネットワーク断は再接続で扱う */ }
    return true;
  }

  // 接続を閉じる。closeEvent は、自分から切断する理由（close_reconnect・close_pagehide・close_logout）。
  // 理由は 2 つの経路でゲートウェイに知らせる：control の client_event と、WebSocket の close フレーム（コード 4000、理由の文字列）。
  // 理由があるときは WebSocket を先に閉じ、PeerConnection はその後で閉じる（DTLS の終了が先に届くと、ゲートウェイが
  // WebSocket の close フレームを読む前にセッションを止め、理由が残らないため）。ページの終了（pagehide）では待たない
  function teardown(closeEvent) {
    releaseAll('切断');
    hideIdleWarning();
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

  // クライアントの出来事をゲートウェイに知らせる（control が開いていなければ送らない）。
  // 名前はゲートウェイが決まったもの（rtc.ClientEvents）だけを受け付ける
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

  // ---------------- 低遅延の再生 ----------------
  // 受信側の待ち（RTCRtpReceiver.jitterBufferTarget）を 0 にし、ゲートウェイには offer で playout-delay の拡張を
  // 示して、最小・最大 0 を付けてもらう（Chrome は滑らかさのための待ちをせず、復号できたフレームをすぐ表示する）。
  // 切ると、拡張を offer から外し、jitterBufferTarget をブラウザの既定に戻す。端末に保存する（既定は入）
  const LOWLAT_KEY = 'y2-remote.lowlatency';
  const PLAYOUT_URI = 'http://www.webrtc.org/experiments/rtp-hdrext/playout-delay';
  // 端末に保存した値（'1'・'0'）を真偽で返す。保存していなければ null（サーバーの既定値 client_defaults を使う）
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
      receiver.jitterBufferTarget = lowLatency ? 0 : null; // null はブラウザの既定に戻す
      return true;
    } catch (e) {
      noteError('jitterBufferTarget', e);
      return false;
    }
  }

  // offer から playout-delay の拡張（a=extmap の行）を外す
  function stripPlayoutDelay(sdp) {
    return sdp.split('\r\n').filter((l) => !(l.startsWith('a=extmap:') && l.includes(PLAYOUT_URI))).join('\r\n');
  }

  // 再生の状態を「詳細」に出す（実機での確認用）
  function showPlay() {
    if (!pc) { stPlay.textContent = '–'; return; }
    const rd = pc.remoteDescription;
    const pd = !!(rd && rd.sdp && rd.sdp.includes(PLAYOUT_URI));
    const r = pc.getReceivers()[0];
    const jbt = r && 'jitterBufferTarget' in r ? r.jitterBufferTarget : undefined;
    stPlay.textContent = `playout-delay ${pd ? '0' : 'なし'}・待ち ${jbt === undefined ? '非対応' : (jbt === null ? '既定' : jbt + 'ms')}`;
    if (selftest) console.log(`SELFTEST play lowlat=${lowLatency ? 1 : 0} playout=${pd ? 1 : 0} jbt=${jbt === undefined ? 'na' : jbt}`);
  }

  lowlatBox.addEventListener('change', () => {
    lowLatency = lowlatBox.checked;
    try { localStorage.setItem(LOWLAT_KEY, lowLatency ? '1' : '0'); } catch (_) { /* メモリの値で動く */ }
    lowlatBox.blur();
    if (selftest) console.log('SELFTEST lowlat ' + (lowLatency ? 1 : 0));
    // playout-delay は接続のときに合意するので、張り直す
    reconnectBtn.click();
  });

  async function startPeer() {
    resetCursor(); // 形と描き方は、control チャネルが開いたときにゲートウェイが送り直す
    imeNoticeShown = false;
    videoRejected = false;
    lastDecoded = null;
    inSeq = 0;
    pc = new RTCPeerConnection({ iceServers: [] });
    const tr = pc.addTransceiver('video', { direction: 'recvonly' });
    applyJitterTarget(tr.receiver);
    // H.264 を優先（Safari 互換）。対応ブラウザでのみ設定する
    if (tr.setCodecPreferences && window.RTCRtpReceiver && RTCRtpReceiver.getCapabilities) {
      const caps = RTCRtpReceiver.getCapabilities('video');
      if (caps) {
        const h264 = caps.codecs.filter((c) => c.mimeType.toLowerCase() === 'video/h264');
        if (h264.length) tr.setCodecPreferences(h264);
      }
    }

    // motion: ポインタ移動のみ（順序あり・再送なし）
    // input: ボタン・ホイール・キー・確定テキスト・release_all（信頼性あり・順序あり・通し番号つき）
    ch.motion = pc.createDataChannel('motion', { ordered: true, maxRetransmits: 0 });
    ch.input = pc.createDataChannel('input', { ordered: true });
    ch.control = pc.createDataChannel('control', { ordered: true });
    ch.control.onmessage = (ev) => onControl(JSON.parse(ev.data));
    // cursor: ホストのカーソルの状態（ゲートウェイ → クライアントだけ。順序あり・再送なし。2026-12-15 追加）
    ch.cursor = pc.createDataChannel('cursor', { ordered: true, maxRetransmits: 0 });
    ch.cursor.onmessage = (ev) => onCursorState(JSON.parse(ev.data));
    ch.control.onopen = () => {
      sendClientEvent('connect_' + connectReason);
      flushErrorReports();
      requestKeyframe('connected'); // 途中から受け始めても、すぐに完全な画面（IDR）を受け取れるように
      if (selftestAuto) runSelftest();
    };
    for (const [name, c] of Object.entries(ch)) {
      c.addEventListener('open', () => { showSent(); if (selftest) console.log('SELFTEST channel open ' + name); });
      c.addEventListener('close', () => { showSent(); if (selftest) console.log('SELFTEST channel close ' + name); });
    }
    resetSent();

    pc.ontrack = (ev) => {
      applyJitterTarget(ev.receiver);
      video.srcObject = ev.streams[0] || new MediaStream([ev.track]);
      video.play().catch(() => {});
    };
    pc.onicecandidate = (ev) => {
      if (ev.candidate) send({ type: 'candidate', candidate: ev.candidate.toJSON() });
    };
    pc.onconnectionstatechange = () => {
      const s = pc.connectionState;
      const label = { new: '準備中', connecting: 'WebRTC 接続中…', connected: '接続済み', disconnected: '一時切断', failed: '失敗', closed: '終了' }[s] || s;
      setStatus(ui.conn, label, s === 'connected' ? 'ok' : (s === 'failed' ? 'bad' : 'warn'));
      if (selftest) console.log('SELFTEST state=' + s);
      if (s === 'connected') {
        const t = pc.getTransceivers()[0];
        if (t && t.currentDirection === 'stopped') {
          // H.264 が合意できなかった（Firefox で OpenH264 プラグイン未導入のときなど）
          setStatus(ui.fps, 'H.264 非対応のため映像なし', 'bad');
          videoRejected = true;
        }
      }
      // WebRTC の失敗：WebSocket を閉じる（onclose で 2 秒後に再接続する）。理由は close フレームで知らせる
      if (s === 'failed' && ws) ws.close(4000, 'close_failed');
    };

    await pc.setLocalDescription(await pc.createOffer());
    const sdp = pc.localDescription.sdp;
    send({ type: 'offer', sdp: lowLatency ? sdp : stripPlayoutDelay(sdp) });
  }

  async function onSignal(m) {
    try {
      if (m.type === 'answer') {
        await pc.setRemoteDescription({ type: 'answer', sdp: m.sdp });
        showPlay();
      } else if (m.type === 'candidate' && m.candidate) {
        await pc.addIceCandidate(m.candidate);
      } else if (m.type === 'error') {
        if (m.code === 'replaced') replaced = true;
        if (m.code === 'idle') idleClosed = true;
        if (m.code === 'unauthenticated') { location.replace('/'); return; }
        setStatus(ui.conn, m.message, 'bad');
      }
    } catch (e) {
      console.error('シグナリング処理に失敗', e);
    }
  }

  // ---------------- ゲートウェイ・ヘルパーからの通知 ----------------

  function onControl(m) {
    if (m.type === 'helper') {
      if (m.connected) {
        const caps = m.capabilities.length ? ` (${m.capabilities.join(', ')})` : '';
        setStatus(ui.platform, m.platform + caps, 'ok');
        ui.alert.hidden = true;
      } else {
        // ゲートウェイは常駐する（2026-12-15 決定）ため、ヘルパーがいないのは、ホストでヘッドレスセッションが
        // 動いていない（ローカルでログイン中など）ことが多い
        setStatus(ui.platform, 'ヘルパー未接続（ホストでヘッドレスセッションが動いていない可能性）', 'bad');
        // 帯にも出す（詳細を閉じていても分かるように）
        ui.alert.textContent = 'ヘルパー未接続';
        ui.alert.hidden = false;
        if (selftest) console.log('SELFTEST helper disconnected');
        resetCursor();
        ui.size.textContent = '';
      }
    } else if (m.type === 'video_info') {
      // encoder はヘルパーが使っているエンコーダ（helper-linux なら vah264lpenc や x264enc）。モックは空
      ui.size.textContent = `${m.width}×${m.height}@${m.fps}` + (m.encoder ? ` ${m.encoder}` : '');
      if (selftest) console.log('SELFTEST video_info ' + ui.size.textContent);
    } else if (m.type === 'text_method') {
      showTextMethod(m);
    } else if (m.type === 'scroll_pref') {
      scrollNatural = m.natural === true;
      if (selftest) console.log('SELFTEST scroll_pref natural=' + scrollNatural);
    } else if (m.type === 'input_echo') {
      ui.echo.textContent = '↩ ' + m.text;
      if (selftest) console.log('SELFTEST echo ' + m.text);
    } else if (m.type === 'ime_reverted') {
      onImeReverted();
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
      ui.drop.textContent = n === 0 ? 'なし'
        : `映像 ${m.video_dropped} / 移動 ${m.motion_dropped} / 入力 ${m.input_dropped} / 番号 ${m.seq_errors}`;
      ui.drop.className = n === 0 ? '' : 'warn';
    }
  }

  // ---------------- ホストのカーソル（web/cursor.js が描く） ----------------
  // 「詳細」の設定「ホストのカーソルを手元で描く」（端末に保存。既定は入）。ヘルパーの描き方（cursor_mode）と違えば、
  // 切り替えを求める（set_cursor_mode。接続は切らない）。表示はヘルパーからの通知（cursor_mode）だけで変える

  const CURSOR_KEY = 'y2.cursorLocal';
  let cursorLocal = storedBool(CURSOR_KEY) ?? true;
  curBox.checked = cursorLocal;
  const hostCursor = window.Y2Cursor.create({
    video, overlay: $('host-cursor'),
    log: selftest ? (s) => console.log('SELFTEST ' + s) : null,
  });
  let cursorMode = null;   // { mode, modes }（ヘルパーの通知）
  let cursorAsked = '';    // この接続で求めた描き方（同じ要求をくり返さない）
  const cursorShapeIds = new Set(); // 自己テストのログ用
  let cursorSeen = { states: 0, host: 0 };

  function wantedCursorMode() { return cursorLocal ? 'client' : 'embedded'; }

  function onCursorMode(m) {
    cursorMode = m && typeof m.mode === 'string' && Array.isArray(m.modes) ? m : null;
    curRow.hidden = !cursorMode;
    if (!cursorMode) { hostCursor.setMode(null); return; }
    hostCursor.setMode(cursorMode.mode);
    const want = wantedCursorMode();
    const canSwitch = cursorMode.modes.includes(want);
    stCur.textContent = (cursorMode.mode === 'client' ? '手元で描く' : '映像に描き込む') +
      (cursorMode.mode !== want && !canSwitch ? '（このホストでは切り替えられません）' : '');
    stCur.className = cursorMode.mode !== want && !canSwitch ? 'warn' : '';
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
    curBox.blur(); // フォーカスを残すと、物理キーボードの Space がチェックを切り替えてしまう
    try { localStorage.setItem(CURSOR_KEY, cursorLocal ? '1' : '0'); } catch (_) { /* メモリの値で動く */ }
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

  // ---------------- 確定文字列の入れ方 ----------------
  // ibus：入力メソッドで渡す（既定）。clipboard：クリップボードに入れて貼り付ける（上書きするので警告を常に出す）。
  // 切り替えはヘルパーへの要求で、表示はヘルパーからの通知（text_method）だけで変える

  const TM_NAMES = { ibus: 'IBus', clipboard: 'クリップボード' };
  let textMethod = null; // { method, methods }

  function showTextMethod(m) {
    textMethod = m && Array.isArray(m.methods) && TM_NAMES[m.method] ? m : null;
    tmRow.hidden = !textMethod;
    const clip = !!textMethod && textMethod.method === 'clipboard';
    tmWarning.hidden = !clip;
    if (!textMethod) return;
    const other = textMethod.method === 'ibus' ? 'clipboard' : 'ibus';
    const canSwitch = textMethod.methods.includes(other);
    setStatus(ui.tm, TM_NAMES[textMethod.method] + (!canSwitch && clip ? '（IBus は使えません）' : ''), clip ? 'warn' : '');
    tmToggle.disabled = !canSwitch;
    tmToggle.textContent = canSwitch ? `${TM_NAMES[other]}に切り替え` : '切り替え不可';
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

  // 新しい画面（キーフレーム＝IDR）を求める。ゲートウェイが 500ms に 1 回までに間引いてヘルパーへ送る
  function requestKeyframe(reason) {
    const c = ch.control;
    if (!c || c.readyState !== 'open') return;
    c.send(JSON.stringify({ type: 'keyframe_request' }));
    if (selftest) console.log('SELFTEST keyframe_request reason=' + reason);
  }

  tmToggle.addEventListener('click', (ev) => {
    ev.stopPropagation();
    tmToggle.blur(); // ボタンにフォーカスを残すと、物理キーボードの Space・Enter がボタンを押してしまう
    if (!textMethod || tmToggle.disabled) return;
    requestTextMethod(textMethod.method === 'ibus' ? 'clipboard' : 'ibus');
  });

  // ---------------- 受信 fps ----------------

  let lastDecoded = null;
  let lastTs = 0;
  setInterval(async () => {
    if (!pc) { ui.fps.textContent = '– fps'; return; }
    if (videoRejected) return;
    const stats = await pc.getStats();
    stats.forEach((r) => {
      if (r.type === 'inbound-rtp' && r.kind === 'video') {
        const d = r.framesDecoded || 0;
        if (lastDecoded !== null && r.timestamp > lastTs) {
          const fps = (d - lastDecoded) * 1000 / (r.timestamp - lastTs);
          ui.fps.textContent = fps.toFixed(1) + ' fps';
          if (selftest) console.log(`SELFTEST fps=${fps.toFixed(1)} decoded=${d} size=${video.videoWidth}x${video.videoHeight} codec=${codecOf(stats, r)}`);
        }
        lastDecoded = d;
        lastTs = r.timestamp;
      }
    });
  }, 1000);

  function codecOf(stats, r) {
    const c = r.codecId && stats.get(r.codecId);
    return c ? c.mimeType : '?';
  }

  // ---------------- input チャネル（通し番号つき） ----------------

  let inputDirty = false; // 最後の release_all 以降に入力を送ったか

  function sendInput(obj) {
    const c = ch.input;
    if (!c || c.readyState !== 'open') {
      countSent('input', obj.t, false);
      return false;
    }
    obj.seq = ++inSeq; // 実際に送るものだけに番号を振る（欠番を作らない）
    c.send(JSON.stringify(obj));
    countSent('input', obj.t, true);
    if (obj.t !== 'release_all') inputDirty = true;
    return true;
  }

  // ---------------- キー入力として送る欄（パスワード用。2026-12-15 決定） ----------------
  // 変換と送信は web/keyinput.js。KEY だけを送り、確定文字列（TEXT）は送らない。src は、1 回の送信の最初のキーに
  // 'keyfield.start'、残りに 'keyfield'（ゲートウェイは、この経路を -debug のログにも書かず、送信の回数だけを
  // 監査ログに残す。文字数・キーの件数は残さない。2026-12-18）。内容は console にも画面にも出さない

  let kfBusy = false;
  kf.form.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    if (kfBusy) { kf.input.value = ''; return; }
    kfBusy = true;
    kf.send.disabled = true;
    releaseAll('keyfield'); // 押下中のキー（Shift など）が残っていれば先に離す
    let r;
    let first = true;
    try {
      r = await window.Y2KeyInput.submit(kf.input, kf.enter.checked, (k) => {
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
    setStatus(kf.status, r.message, r.kind);
    if (selftest) console.log('SELFTEST keyfield ' + r.kind);
  });

  // ---------------- 送信数の表示（切り分け用） ----------------

  // チャネルごとの送信数と、チャネルが開いていないため送れなかった数、最後に送った入力の種類
  const sent = { motion: 0, input: 0, motionSkipped: 0, inputSkipped: 0, last: '–', error: '' };
  let sentTimer = 0;

  function resetSent() {
    Object.assign(sent, { motion: 0, input: 0, motionSkipped: 0, inputSkipped: 0, last: '–' }); // 例外の記録は残す
    showSent();
  }

  function countSent(chName, kind, ok) {
    if (ok) {
      sent[chName]++;
      if (chName === 'input') sent.last = kind; // 移動は頻繁なので「最後」には含めない
    } else {
      sent[chName + 'Skipped']++;
    }
    if (selftest && ok && chName === 'input') console.log(`SELFTEST sent input ${kind} seq=${inSeq}`);
    if (!sentTimer) sentTimer = setTimeout(() => { sentTimer = 0; showSent(); }, 100);
  }

  function chState(name) {
    const c = ch[name];
    if (!c) return '（なし）';
    return c.readyState === 'open' ? '' : `（${c.readyState}）`;
  }

  function showSent() {
    let t = `motion ${sent.motion}${chState('motion')} / input ${sent.input}${chState('input')} · 最後 ${sent.last}`;
    const skipped = sent.motionSkipped + sent.inputSkipped;
    if (skipped) t += ` · 未送信 ${sent.motionSkipped}/${sent.inputSkipped}`;
    if (sent.error) t += ` · 例外 ${sent.error}`;
    ui.sent.textContent = t;
    ui.sent.className = skipped || sent.error ? 'warn' : '';
  }

  function noteError(what, e) {
    sent.error = `${what}: ${(e && e.name) || e}`;
    console.warn('入力処理で例外', what, e);
    if (selftest) console.log('SELFTEST error ' + sent.error);
    showSent();
    reportError(what, e);
  }

  // 例外の名前（NotFoundError など）と場所を control チャネルでゲートウェイに送り、ログに残す（タップの原因の切り分け用）。
  // 送るのは英数字の名前だけ（メッセージ本文は送らない）。チャネルが開く前のものは少しだけためておく
  const ERROR_TOKEN = /^[A-Za-z][A-Za-z0-9]{0,31}$/;
  const pendingErrors = [];

  function reportError(what, e) {
    const name = e && typeof e.name === 'string' && /^[A-Za-z][A-Za-z0-9]{0,47}$/.test(e.name) ? e.name : 'Unknown';
    const where = ERROR_TOKEN.test(what) ? what : 'other';
    const msg = { type: 'client_error', where, name };
    const c = ch.control;
    if (c && c.readyState === 'open') c.send(JSON.stringify(msg));
    else if (pendingErrors.length < 8) pendingErrors.push(msg);
  }

  function flushErrorReports() {
    while (pendingErrors.length && ch.control && ch.control.readyState === 'open') {
      ch.control.send(JSON.stringify(pendingErrors.shift()));
    }
  }
  window.addEventListener('error', (ev) => noteError('script', ev.error || ev.message));
  window.addEventListener('unhandledrejection', (ev) => noteError('promise', ev.reason));

  // 押しっぱなし防止：押下中のものをすべて離す。ゲートウェイとヘルパーにも release_all を送る。
  // タッチの判定（touch.js）の状態も初めに戻す（判定器が自分で初めに戻したときの通知から呼ぶときは keepTouch）
  function releaseAll(reason, keepTouch) {
    pressed.clear();
    ptr.b = 0;
    activePointer = null;
    if (!keepTouch && touchRec) touchRec.reset();
    ptr.wx = 0;
    ptr.wy = 0;
    if (!inputDirty) return;
    inputDirty = false;
    if (sendInput({ t: 'release_all' }) && selftest) console.log('SELFTEST release_all sent reason=' + reason);
  }

  // ---------------- ポインタ ----------------

  const ptr = { x: 0.5, y: 0.5, b: 0, wx: 0, wy: 0, moved: false };

  // object-fit: contain の余白を除いた映像領域に対する正規化座標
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

  // 移動は、前の送信から MOTION_MIN_MS 経っていればすぐ送り、経っていなければその時刻に最後の位置を送る
  // （描画の単位でまとめると、送信まで平均 8ms・最大 17ms 待つ。2026-12-15 の計測）。
  // ゲートウェイの上限（motion 240 回/秒、バースト 1 秒分）を超えないよう、200 回/秒までにする。
  // ホイールは requestAnimationFrame 単位でまとめる（移動の送り漏れも、そこで拾う）
  const MOTION_MIN_MS = 5;
  let lastMotionAt = -Infinity;
  let motionTimer = 0;

  function sendMotionNow() {
    if (motionTimer) { clearTimeout(motionTimer); motionTimer = 0; }
    if (!ptr.moved) return;
    ptr.moved = false;
    lastMotionAt = performance.now();
    const c = ch.motion;
    if (c && c.readyState === 'open') {
      c.send(JSON.stringify({ x: ptr.x, y: ptr.y }));
      countSent('motion', 'motion', true);
    } else {
      countSent('motion', 'motion', false);
    }
  }

  function sendMotionSoon() {
    if (motionTimer) return; // 予約済み（その時刻に最後の位置を送る）
    const wait = lastMotionAt + MOTION_MIN_MS - performance.now();
    if (wait <= 0) sendMotionNow();
    else motionTimer = setTimeout(sendMotionNow, wait);
  }

  function flushMotion() {
    if (!motionTimer) sendMotionNow(); // 予約済みなら、その時刻に送る（200 回/秒を超えないように）
    const dx = clamp16(ptr.wx), dy = clamp16(ptr.wy);
    if (dx !== 0 || dy !== 0) {
      ptr.wx -= dx; // 端数は次のフレームへ持ち越す
      ptr.wy -= dy;
      sendInput({ t: 'wheel', x: ptr.x, y: ptr.y, dx, dy });
    }
  }

  (function loop() {
    flushMotion();
    requestAnimationFrame(loop);
  })();

  function updatePos(ev) {
    [ptr.x, ptr.y] = normalize(ev.clientX, ev.clientY);
  }

  // ボタンの変化は即時、input チャネルで座標と一緒に送る
  function sendButtons(b) {
    if (b === ptr.b) return;
    ptr.b = b;
    sendInput({ t: 'button', x: ptr.x, y: ptr.y, b });
  }

  // 押下中のボタンを求める。PointerEvent.buttons の値はブラウザ・入力機器によって揺れがあり
  // （タッチやペンの pointerdown で 0 になる実装がある）、それに頼ると押下が送られない。
  // そこでイベントの種類から決める：接触中のタッチ/ペンは左ボタン、マウスの pointerdown で 0 なら button から補う。
  const BUTTON_BITS = [1, 4, 2, 8, 16]; // PointerEvent.button（0 左・1 中・2 右・3 戻る・4 進む）→ buttons のビット
  let activePointer = null;             // 押下中のポインタ（ペンは 1 本だけ扱う。タッチは touchRec で扱う）

  function buttonsOf(ev) {
    let b = ev.buttons & 0x1f;
    if (ev.pointerType === 'mouse') {
      if (ev.type === 'pointerdown' && b === 0) b = BUTTON_BITS[ev.button] || 1;
      return b;
    }
    if (ev.type === 'pointerup' || ev.type === 'pointercancel') return 0;
    return ev.pointerId === activePointer ? (b || 1) : 0;
  }

  // 例外が起きても入力の送信は止めない。内容は画面隅に出す（実機での切り分け用）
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
    sendButtons(buttonsOf(ev)); // マウスのボタンやペンのボタンなど、move でだけ変化が来る場合
    sendMotionSoon();
  });
  // マウスの移動は pointerrawupdate（Chrome。描画の単位に揃えずに届く）でも受けて、すぐ送る。
  // pointermove は描画の単位に揃えて届くので、それだけだと送信まで平均 8〜12ms 待つ（2026-12-15 の計測）。
  // 対応しないブラウザ（Safari）では、このイベントは来ない（pointermove で送る）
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
      // タッチは判定器に任せる（クリック・ドラッグ・右クリック・スクロール・拡大などに変換する。web/touch.js）
      attempt('setPointerCapture', () => video.setPointerCapture(ev.pointerId));
      touchRec.down(ev.pointerId, ev.clientX, ev.clientY, ev.isPrimary);
      return;
    }
    if (ev.pointerType !== 'mouse') {
      if (activePointer !== null && ev.pointerId !== activePointer) {
        // isPrimary は、画面に触れている指がほかにないことを表す。それでも追跡中の指が残っているなら、その指の
        // pointerup/pointercancel を取りこぼしている（アプリの行き来など）ので、追跡を初めに戻してこの指を使う
        if (!ev.isPrimary) return; // 2 本目以降の指は無視
        releaseAll('stale pointer');
        if (selftest) console.log('SELFTEST pointer reset reason=stale pointer');
      }
      activePointer = ev.pointerId;
    }
    // 送信を先に行う（後続の処理が例外を投げても押下は届く）
    updatePos(ev);
    sendButtons(buttonsOf(ev));
    lastPointerType = ev.pointerType;
    attempt('ime', () => setImeAnchor(ptr.x, ptr.y));
    attempt('hostCursor', () => hostCursor.local(ptr.x, ptr.y, ev.pointerType));
    attempt('setPointerCapture', () => video.setPointerCapture(ev.pointerId));
    // マウスは押した時点で入力欄にフォーカスする（PC のキーボードの IME のため）。タッチ/ペンではフォーカスしない：
    // タップのたびにソフトウェアキーボードが出て操作の邪魔になる（2026-12-15 の iPhone での確認）。
    // 文字を入れるときは「キーボード」のボタンを押す。物理キーボードのキーは、フォーカスがなくても送る（onDocKey）
    if (ev.pointerType === 'mouse') attempt('focus', activateInput);
  });

  // pointerup/pointercancel は、キャプチャが効かず映像の外で離した場合にも拾えるよう window で受ける
  function onPointerEnd(ev) {
    // HUD の取っ手の指は映像の操作ではない（取っ手の側で伝播を止めているが、念のため）
    if (ev.target && ev.target.id === 'hud-grip') return;
    if (selftest) console.log(`SELFTEST pointer ${ev.type} type=${ev.pointerType} id=${ev.pointerId} active=${activePointer} target=${ev.target.id || ev.target.tagName}`);
    if (ev.pointerType === 'touch') {
      if (ev.type === 'pointercancel') touchRec.cancel(ev.pointerId); // cancel の座標は当てにならない
      else touchRec.up(ev.pointerId, ev.clientX, ev.clientY);
      return;
    }
    if (ev.pointerType !== 'mouse') {
      if (ev.pointerId !== activePointer) return;
      activePointer = null;
    }
    if (ev.type === 'pointerup' && ev.target === video) updatePos(ev); // cancel の座標は当てにならない（0,0 のことがある）
    sendButtons(buttonsOf(ev));
  }
  window.addEventListener('pointerup', onPointerEnd);
  window.addEventListener('pointercancel', onPointerEnd);

  // ---------------- タッチ操作（web/touch.js の判定器の出力） ----------------

  // 2 本指のスクロールの量：ホストの画面で 100px 動かすと 1 ノッチ（120）。マウスのホイール（ブラウザの 100px）と同じ換算
  const SCROLL_PER_HOST_PX = 1.2;
  // ホストのタッチパッドの「自然なスクロール」（helper が scroll_pref で知らせる）。知らせがなければ true
  // （画面に触れて動かす操作なので、内容が指に付いて動く向きを既定にする）
  let scrollNatural = true;

  // 画面の 1 CSS px が、ホストの画面の何 px か（拡大・object-fit の縮小を含む）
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
        if (a.b) { lastPointerType = 'touch'; setImeAnchor(ptr.x, ptr.y); } // タップ・長押しの位置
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
        // 指が上へ動く（dy < 0）と、自然なスクロールでは内容が上へ動く＝下へスクロール（ホイールの dy > 0）
        const k = hostPxPerCssPx() * SCROLL_PER_HOST_PX * (scrollNatural ? -1 : 1);
        [ptr.x, ptr.y] = normalize(a.x, a.y);
        ptr.wx += a.dx * k;
        ptr.wy += a.dy * k;
        break;
      }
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

  touchRec = window.Y2Touch.createRecognizer({ emit: (a) => attempt('touch', () => onTouchAction(a)) });

  // ---------------- 映像の拡大（クライアント側だけ。ホストには送らない） ----------------
  // #video に transform（translate と scale、原点は左上）をかける。normalize は getBoundingClientRect を使うので、
  // 拡大・表示位置を反映した座標の変換になる（変換の後の矩形に対する正規化座標）
  const ZOOM_MAX = 5;
  const view = { s: 1, tx: 0, ty: 0 };
  let viewBase = { ...view };

  function clampView() {
    const W = video.clientWidth, H = video.clientHeight;
    view.s = Math.min(ZOOM_MAX, Math.max(1, view.s));
    // 拡大した映像の外側（何もない部分）が見えないように、表示位置を制限する
    view.tx = Math.min(0, Math.max(W - W * view.s, view.tx));
    view.ty = Math.min(0, Math.max(H - H * view.s, view.ty));
  }

  function applyView() {
    clampView();
    video.style.transform = view.s === 1 ? '' : `translate(${view.tx}px, ${view.ty}px) scale(${view.s})`;
    zoomBtn.hidden = view.s === 1;
    zoomBtn.textContent = `等倍（${Math.round(view.s * 100)}%）`;
    hostCursor.relayout(); // 拡大で、表示の大きさと位置が変わる
    queueImePlace();
    if (selftest) console.log(`SELFTEST zoom s=${view.s.toFixed(3)} tx=${view.tx.toFixed(1)} ty=${view.ty.toFixed(1)}`);
  }

  // ピンチ：開始時の指の中心にあった映像の点が、今の指の中心に来るようにする（中心の移動で表示位置も動く）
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
  // iOS の Safari のページ全体の拡大（ジェスチャ）を止める。映像の拡大は上の処理で行う
  for (const t of ['gesturestart', 'gesturechange', 'gestureend']) {
    document.addEventListener(t, (ev) => ev.preventDefault(), { passive: false });
  }
  video.addEventListener('contextmenu', (ev) => ev.preventDefault());
  video.addEventListener('wheel', (ev) => {
    ev.preventDefault();
    const unit = ev.deltaMode === 1 ? 40 : (ev.deltaMode === 2 ? 800 : 1);
    // 100px ≒ 1 ノッチ（120）として換算
    ptr.wx += ev.deltaX * unit * 1.2;
    ptr.wy += ev.deltaY * unit * 1.2;
    updatePos(ev);
  }, { passive: false });

  // ---------------- HUD の置き場所と詳細の開閉 ----------------
  // 普段は帯（接続の状態と、よく使うボタン）だけ。「詳細」で全項目を開く（開閉の状態は端末に保存する）。
  // 置き場所は、映像（object-fit: contain）の余白が HUD の大きさに足りるかで決める：
  //   below：縦向きなど、映像の上下に余白があるとき。HUD を下端に置き、#stage の下端を HUD の高さだけ上げる
  //          （映像の幅は画面の幅で決まるので、映像は小さくならない）。詳細まで収まらなければ、詳細だけを浮かせて映像に重ねる
  //   side：横向きなど、映像の左右に余白があるとき。HUD を右端に縦に置き、#stage の右端を HUD の幅だけ寄せる
  //   overlay：どちらも足りないとき。帯（と開いた詳細）を映像の右上に重ねる
  // HUD が覆う部分のタップは HUD が受け、それ以外は映像（ホスト）に送られる
  const stage = $('stage');
  const hud = $('hud');
  const hudBar = $('hud-bar');
  const hudDetails = $('hud-details');
  const moreBtn = $('hud-more');
  const HUD_KEY = 'y2-remote.hud.details';
  let hudState = '';

  function savedDetailsOpen() {
    try { return localStorage.getItem(HUD_KEY) === '1'; } catch (_) { return false; }
  }

  function setDetailsOpen(open, save) {
    hudDetails.hidden = !open;
    moreBtn.setAttribute('aria-expanded', String(open));
    // 文言は変えない（帯の幅を変えない）。開いていることはボタンの色（aria-expanded）で示す
    let saved = '';
    if (save) {
      try {
        localStorage.setItem(HUD_KEY, open ? '1' : '0');
        saved = ' saved=' + localStorage.getItem(HUD_KEY);
      } catch (_) {
        saved = ' saved=failed'; // プライベートブラウズなどで保存できない（開閉は効く）
      }
    }
    if (selftest) console.log(`SELFTEST hud details=${open ? 'open' : 'closed'}${save ? saved : ' (restored)'}`);
    layoutHud();
  }

  function videoAspect() {
    return video.videoWidth && video.videoHeight ? video.videoWidth / video.videoHeight : 16 / 9;
  }

  // ---- 利用者が動かした位置（取っ手のドラッグ） ----
  // 位置は、縦向き・横向きごとに「動かせる範囲の中の割合」（fx, fy：0〜1）で持つ。割合なので、画面の大きさや
  // HUD の大きさ（詳細の開閉）が変わっても、はみ出さない位置に直る（0 と 1 は端にそろえた状態のまま保たれる）。
  // 端末の保存領域（localStorage）に保存する。読み書きに失敗しても、このページを開いている間はメモリの値で動く
  const POS_KEY = 'y2-remote.hud.pos.';
  const SNAP_PX = 16; // 端からこの距離より近づけたら端にそろえる
  const hudGrip = $('hud-grip');
  const hudReset = $('hud-reset');
  const hudPos = {}; // orientation → {fx, fy}（null は自動の配置）

  function hudOrient() { return window.innerWidth > window.innerHeight ? 'landscape' : 'portrait'; }
  function clamp01(v) { return Math.min(1, Math.max(0, v)); }

  function loadHudPos(o) {
    if (o in hudPos) return hudPos[o];
    let p = null;
    try {
      const v = JSON.parse(localStorage.getItem(POS_KEY + o) || 'null');
      if (v && Number.isFinite(v.fx) && Number.isFinite(v.fy)) p = { fx: clamp01(v.fx), fy: clamp01(v.fy) };
    } catch (_) { /* 読めなければ自動の配置 */ }
    hudPos[o] = p;
    return p;
  }

  function saveHudPos(o) {
    try {
      if (hudPos[o]) localStorage.setItem(POS_KEY + o, JSON.stringify(hudPos[o]));
      else localStorage.removeItem(POS_KEY + o);
      return 'ok';
    } catch (_) {
      return 'failed'; // プライベートブラウズなど。位置はメモリの値で保たれる
    }
  }

  // HUD を置ける範囲（画面から安全領域を除いたもの）と、今の HUD の大きさで、左上の座標の範囲を返す
  function hudBounds() {
    const cs = getComputedStyle(document.documentElement);
    const sa = (n) => parseFloat(cs.getPropertyValue('--y2-sa-' + n)) || 0;
    const w = hud.offsetWidth, h = hud.offsetHeight;
    const x0 = sa('left'), y0 = sa('top');
    const x1 = Math.max(x0, window.innerWidth - sa('right') - w), y1 = Math.max(y0, window.innerHeight - sa('bottom') - h);
    return { x0, y0, x1, y1 };
  }

  function layoutHud() {
    const W = window.innerWidth, H = window.innerHeight, a = videoAspect();
    const open = !hudDetails.hidden;
    const pos = loadHudPos(hudOrient());
    hudReset.disabled = !loadHudPos('portrait') && !loadHudPos('landscape');
    if (pos) {
      // 動かした位置に置く。映像は画面全体を使い、HUD は映像に重なる（重なった部分のタップは HUD が受ける）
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
    // 置き場所ごとに HUD の大きさを測る（詳細を含むものと、帯だけのもの）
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
      if (view.s !== 1) applyView(); // 映像の領域が変わったので、拡大の表示位置を制限し直す
      if (selftest) console.log('SELFTEST hud ' + state);
    }
  }

  // HUD の中身（接続の状態の文言、警告の表示など）の大きさが変わったら置き直す（次のフレームでまとめて）
  let layoutQueued = false;
  function queueLayout() {
    if (layoutQueued) return;
    layoutQueued = true;
    requestAnimationFrame(() => {
      layoutQueued = false;
      layoutHud();
      queueImePlace(); // HUD の位置・大きさが変わったら、入力欄を HUD と重ならない位置に置き直す
    });
  }
  if (window.ResizeObserver) {
    const ro = new ResizeObserver(queueLayout);
    ro.observe(hudBar);
    ro.observe(hudDetails);
  }
  window.addEventListener('resize', queueLayout);
  window.addEventListener('orientationchange', queueLayout);
  video.addEventListener('loadedmetadata', queueLayout);
  video.addEventListener('resize', queueLayout); // 映像の解像度が変わった
  // 映像の表示の大きさ（HUD の配置・ウィンドウ・解像度）が変わったら、カーソルの大きさを作り直す
  if (window.ResizeObserver) new ResizeObserver(() => hostCursor.relayout()).observe(video);
  video.addEventListener('resize', () => hostCursor.relayout());

  // ---- 取っ手のドラッグ ----
  // 取っ手に触れた指（マウス・ペンも）は、映像のタッチ操作の判定にもホストへの入力にも渡さない：
  // 取っ手は #video の外の要素なので映像の pointer のイベントは起きず、pointerup・pointercancel は
  // ここで伝播を止める（window で受ける onPointerEnd に届かない。届いても取っ手の分は無視する）
  let hudDragging = false;
  let drag = null; // {id, dx, dy}：ドラッグ中の指と、指から HUD の左上までのずれ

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
    ev.preventDefault(); // フォーカスを移さない（ソフトウェアキーボードを閉じない）・選択を始めない
    ev.stopPropagation();
    if (drag) return; // 2 本目の指は無視
    const r = hud.getBoundingClientRect();
    // 指が DRAG_START_PX 以上動いてから動かし始める（取っ手を触っただけでは、自動の配置のままにする）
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
    hudState = ''; // 最後の位置をログに出し直す
    layoutHud();
    if (selftest) console.log(`SELFTEST hud drag end orient=${o} saved=${saved}`);
  }
  hudGrip.addEventListener('pointerup', endHudDrag);
  hudGrip.addEventListener('pointercancel', endHudDrag);
  hudGrip.addEventListener('lostpointercapture', (ev) => { if (drag && ev.pointerId === drag.id) endHudDrag(ev); });

  // 「HUD の位置を自動に戻す」：縦向き・横向きの両方の保存を消し、自動の配置に戻す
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

  // 「詳細」のボタン：押し始めでフォーカスを移さない（ソフトウェアキーボードを閉じない）
  for (const t of ['pointerdown', 'mousedown']) moreBtn.addEventListener(t, (ev) => ev.preventDefault());
  moreBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    moreBtn.blur();
    setDetailsOpen(hudDetails.hidden, true);
  });
  setDetailsOpen(savedDetailsOpen(), false);

  // ---------------- キーボードとテキスト ----------------

  const CODE_RE = /^[A-Z][A-Za-z0-9]{0,31}$/;
  const pressed = new Set();
  const TEXT_MAX = 1024; // UTF-8 バイト数の上限（IPC v1）

  function mods(ev) {
    return (ev.shiftKey ? 1 : 0) | (ev.ctrlKey ? 2 : 0) | (ev.altKey ? 4 : 0) |
      (ev.metaKey ? 8 : 0) | (ev.getModifierState && ev.getModifierState('CapsLock') ? 16 : 0);
  }

  // src は、どのイベントから送ったか（keydown、beforeinput.insertText、compositionend など）。
  // ゲートウェイの -debug のときだけログに出る（文字入力の経路の切り分け用。IPC には載らない）
  function sendKey(code, down, m, src) {
    if (!sendInput({ t: 'key', code, down, mods: m, src })) return;
    if (down) pressed.add(code); else pressed.delete(code);
  }

  // 改行・タブ以外の制御文字は送らない（ゲートウェイでも拒否される）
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

  const FOCUS_IDLE = '物理キーボードは送信中。文字入力は「キーボード」';

  function showFocus() {
    const on = document.activeElement === sink;
    document.body.classList.toggle('input-active', on);
    setStatus(ui.focus, on ? '有効（ソフトウェアキーボード・IME を送信中）' : FOCUS_IDLE, on ? 'ok' : '');
    kbdBtn.textContent = on ? 'キーボードを閉じる' : 'キーボード';
    kbdBtn.setAttribute('aria-pressed', String(on));
  }
  showFocus();
  sink.addEventListener('focus', showFocus);
  sink.addEventListener('blur', () => {
    releaseAll('blur');
    showFocus();
    attempt('preedit', () => showPreedit('')); // フォーカスが外れると変換は終わる（compositionend が来ない環境の保険）
  });
  sink.addEventListener('focus', () => attempt('ime', placeIme));

  // 「キーボード」のボタン：入力欄にフォーカスして、ソフトウェアキーボードを出す（もう一度押すと閉じる）。
  // ボタンを押した時点で入力欄からフォーカスが外れないよう、pointerdown/mousedown の既定の動作を止める。
  // それでも外れる環境のために、押し始めの時点の状態で出す・閉じるを決める
  let kbdWasOpen = false;
  for (const t of ['pointerdown', 'mousedown']) {
    kbdBtn.addEventListener(t, (ev) => {
      if (t === 'pointerdown') kbdWasOpen = document.activeElement === sink;
      ev.preventDefault();
    });
  }
  kbdBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    const open = ev.detail === 0 ? document.activeElement === sink : kbdWasOpen; // detail 0 はキーボードなどからの click
    if (open) {
      sink.blur();
    } else {
      kbdBtn.blur();
      attempt('focus', activateInput);
    }
    if (selftest) console.log('SELFTEST keyboard ' + (document.activeElement === sink ? 'open' : 'closed'));
  });

  // ---- ページが隠れた・表示に戻ったとき ----
  // 隠れたとき：押されたままの入力と指の追跡を初めに戻す（releaseAll は、送った入力があるときだけ release_all を送る）。
  // 表示に戻ったとき：もう一度初めに戻し（隠れている間の取りこぼしに備える）、Safari が止めた映像を再生し直して、
  // 新しい画面を求める
  // ページが隠れた・表示に戻ったことは、client_event（page_hidden / page_visible）でもゲートウェイに知らせる
  // （その後の切断の理由の切り分け用。監査ログの client_disconnected の last_client_event に出る）
  function onHidden(reason) {
    releaseAll(reason);
    if (selftest) console.log('SELFTEST pointer reset reason=' + reason);
    if (reason === 'visibilitychange hidden') sendClientEvent('page_hidden');
  }

  function onVisible(reason) {
    releaseAll(reason);
    if (selftest) console.log('SELFTEST pointer reset reason=' + reason);
    // ページの終了（pagehide）で閉じた接続は、戻る/進むのキャッシュから戻ったとき（pageshow）に張り直す。
    // 終了の途中（pagehide の後）に届く visibilitychange では張り直さない
    if (pageGone) return;
    if (!ws && !retryTimer && !replaced && !idleClosed) {
      connect('pageshow');
      return;
    }
    sendClientEvent('page_visible');
    if (video.srcObject) video.play().catch(() => {});
    requestKeyframe(reason);
  }

  let pageGone = false; // pagehide の後、pageshow までは接続しない
  window.addEventListener('blur', () => onHidden('window blur'));
  // ページの終了（タブを閉じる・別のページへ移る・戻る/進むのキャッシュに入る）：接続を閉じ、理由を知らせる
  window.addEventListener('pagehide', () => {
    pageGone = true;
    onHidden('pagehide');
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
  // 表示中に映像が止められた（Safari の省電力など）ときは再生し直す
  video.addEventListener('pause', () => {
    if (document.visibilityState === 'visible' && video.srcObject) video.play().catch(() => {});
  });

  // ---- 入力欄の内容の管理 ----
  // 入力欄は常に「ゼロ幅スペース 1 文字＋末尾のカーソル」にしておく。
  // - 空だと、iOS のソフトキーボードの Backspace で beforeinput/input が発生しないことがある
  // - 入力した文字を欄に溜めないので、自動修正・予測変換が置き換える対象の文字がない
  const SENTINEL = '\u200b';
  let composing = false;

  function resetSink() {
    if (composing) return; // 変換中に触ると IME が壊れる
    if (sink.value !== SENTINEL) sink.value = SENTINEL;
    try { sink.setSelectionRange(1, 1); } catch (_) { /* フォーカス前など */ }
  }
  sink.addEventListener('focus', resetSink);

  // 最後のキーボードイベントの種類を画面隅に出す（実機での切り分け用。入力した文字そのものは出さない）
  function noteKeyEvent(desc) {
    ui.kbd.textContent = desc;
    if (selftest) console.log('SELFTEST kbd ' + desc);
  }

  // ---- 物理キー（event.code が取れるもの） ----
  function onKey(ev, down) {
    // IME の変換中（keyCode 229 を含む）は送らない。確定文字列は compositionend で送る
    if (ev.isComposing || ev.keyCode === 229) {
      noteKeyEvent(`${ev.type}（変換中）`);
      return;
    }
    // code が空のもの（iPhone のソフトキーボードなど）は KEY として送らない。文字や編集操作は beforeinput で扱う
    if (!CODE_RE.test(ev.code)) {
      noteKeyEvent(`${ev.type}（code なし）`);
      return;
    }
    ev.preventDefault(); // 既定の文字入力を止める（beforeinput は発生しない）ので二重送信にならない
    // 解放は、自分が押下を送ったキーに対してだけ送る。iOS の日本語キーボードでは、変換中の押下（送らない）の
    // 解放が、変換の終了後に code=ShiftLeft などで届くことがある（2026-12-14 の実機確認）
    if (!down && !pressed.has(ev.code)) {
      noteKeyEvent(`keyup ${ev.code}（押下を送っていないため送らない）`);
      return;
    }
    noteKeyEvent(`${ev.type} ${ev.code}`);
    if (down && ev.repeat && !pressed.has(ev.code)) return;
    sendKey(ev.code, down, mods(ev), down ? 'keydown' : 'keyup');
  }
  sink.addEventListener('keydown', (ev) => onKey(ev, true));
  sink.addEventListener('keyup', (ev) => onKey(ev, false));

  // 入力欄にフォーカスがないとき（タッチの端末で、ソフトウェアキーボードを出していないとき）の物理キーボード
  // （iPad の Magic Keyboard や、PC で HUD をクリックした後など）。code の付いたキーだけを送る。
  // 文字の入力欄やボタンに向いたキー（鍵入力の欄、ボタンの Space など）は送らない。
  // IME の変換（日本語など）は入力欄がないと使えないので、「キーボード」のボタンでフォーカスしてから使う
  function onDocKey(ev, down) {
    const t = ev.target;
    if (t === sink) return; // 入力欄のキーは上で扱う
    if (t && t !== document.body && t !== document.documentElement && t !== video) return;
    onKey(ev, down);
  }
  document.addEventListener('keydown', (ev) => onDocKey(ev, true));
  document.addEventListener('keyup', (ev) => onDocKey(ev, false));

  // ---- 日本語などの IME ----
  sink.addEventListener('compositionstart', () => {
    composing = true;
    noteKeyEvent('compositionstart');
  });
  // 変換中の文字を、入力欄の位置の枠に出す（案 A。中身はゲートウェイに送らず、ログにも出さない）
  sink.addEventListener('compositionupdate', (ev) => attempt('preedit', () => showPreedit(ev.data || '')));
  sink.addEventListener('compositionend', (ev) => {
    composing = false;
    attempt('preedit', () => showPreedit(''));
    noteKeyEvent('compositionend');
    if (ev.data) sendText(ev.data, 'compositionend');
    // Safari は compositionend の後に input が来ることがあるので、欄を戻すのは次のタスクで行う
    setTimeout(resetSink, 0);
  });

  // ---- code が取れない入力（ソフトキーボード・音声入力・予測候補など） ----
  function tapKey(code, src) {
    sendKey(code, true, 0, src);
    sendKey(code, false, 0, src);
  }

  // 置き換えの対象範囲が空（カーソル位置への挿入）かどうか
  function isPlainInsert(ev) {
    const ranges = ev.getTargetRanges ? ev.getTargetRanges() : [];
    return ranges.every((r) => r.collapsed);
  }

  sink.addEventListener('beforeinput', (ev) => {
    const it = ev.inputType;
    noteKeyEvent(`beforeinput ${it}`);
    if (composing || ev.isComposing) return; // 変換中の操作は IME に任せる
    const text = ev.data ?? (ev.dataTransfer && ev.dataTransfer.getData('text/plain')) ?? '';
    const src = /^[a-z][A-Za-z]{0,39}$/.test(it) ? 'beforeinput.' + it : 'beforeinput';
    switch (it) {
      case 'insertText':
        ev.preventDefault();
        if (text) sendText(text, src);
        break;
      case 'insertReplacementText':
        // 予測候補・自動修正の置き換え。置き換え範囲が空のときだけ挿入として送る。
        // 範囲がある（すでに送った文字の置き換え）ときは、リモートと食い違うので送らない
        ev.preventDefault();
        if (text && isPlainInsert(ev)) sendText(text, src);
        else noteKeyEvent('beforeinput insertReplacementText（置き換えは送らない）');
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
        // 単語・行単位の削除も Backspace 1 回にする（リモート側の単語境界は分からないため）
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
        // 変換の途中経過と確定。確定文字列は compositionend で送るので、ここでは何もしない
        break;
      default:
        // 取り消し・書式など、リモートへ送れない操作は無視する
        ev.preventDefault();
    }
  });

  // beforeinput を取り消せなかった場合の保険：変換中でなければ欄を元に戻す。
  // beforeinput に対応していない環境のために、insertText だけはここでも送る
  const hasBeforeInput = 'onbeforeinput' in sink;
  sink.addEventListener('input', (ev) => {
    noteKeyEvent(`input ${ev.inputType || ''}`.trim());
    if (composing || ev.isComposing) return;
    if (!hasBeforeInput && ev.inputType === 'insertText' && ev.data) sendText(ev.data, 'input.insertText');
    resetSink();
  });

  // ---------------- 日本語入力：入力欄の位置と変換中の文字（2026-12-19。案 A・案 B） ----------------
  // 手元の IME の候補の窓は、フォーカスのある入力欄（#sink）の文字カーソルの位置に出る。入力欄を、最後にクリック・タップした
  // 位置（マウスではホストのカーソルの位置）の少し下に置き、変換中の文字は同じ位置の枠（#preedit）に見える形で出す。
  // 置き場所は、画面（ソフトウェアキーボードで狭まった表示領域を含む）の中で、HUD と重ならないように選ぶ。
  // 変換中は入力欄を動かさない（候補の窓が跳ばないように）
  const IME_GAP = 6;     // 基準の点と枠の間
  const IME_MARGIN = 4;  // 画面の端との間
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

  // 基準の点の画面上の座標（拡大・object-fit の余白を含めた映像の表示に合わせる。normalize の逆）
  function imeAnchorPoint() {
    const a = imeAnchor || { x: 0.5, y: 0.5 };
    const r = video.getBoundingClientRect();
    const vw = video.videoWidth || r.width, vh = video.videoHeight || r.height;
    const scale = Math.min(r.width / vw, r.height / vh) || 1;
    const cw = vw * scale, chh = vh * scale;
    return [r.left + (r.width - cw) / 2 + a.x * cw, r.top + (r.height - chh) / 2 + a.y * chh];
  }

  // 置ける範囲（表示領域。iOS ではソフトウェアキーボードの分だけ狭まる visualViewport を使う）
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

  // 入力欄と枠の位置を決める。変換中は入力欄を動かさず、枠だけを画面の中に収める
  function placeIme() {
    const bd = imeBounds();
    const h = preedit.offsetHeight || 24;
    const w = preedit.hidden ? Math.min(160, bd.r - bd.l) : preedit.offsetWidth; // 空のときは短い語の幅を見込む
    if (!composing || !imeSinkPos) {
      const [ax, ay] = imeAnchorPoint();
      const hr = hud.getBoundingClientRect();
      const hudRect = { left: hr.left, top: hr.top, right: hr.right, bottom: hr.bottom };
      // 基準の下、上の順に、HUD と重ならない位置を探す。どちらも重なれば、HUD の上（下半分にあるとき）か下に出す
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
      preedit.scrollLeft = preedit.scrollWidth; // 長いときは末尾（入力中の所）を見せる
    }
  }

  function showPreedit(text) {
    const was = !preedit.hidden;
    preedit.textContent = text;
    preedit.hidden = !text;
    if (text) placeIme();
    if (!selftest) return;
    if (text) console.log(`SELFTEST ime preedit len=${[...text].length}`); // 中身は出さない
    else if (was) console.log('SELFTEST ime preedit hidden');
  }

  if (window.visualViewport) {
    window.visualViewport.addEventListener('resize', queueImePlace);
    window.visualViewport.addEventListener('scroll', queueImePlace);
  }
  window.addEventListener('resize', queueImePlace);
  video.addEventListener('resize', queueImePlace);
  queueImePlace();

  // ---- 知らせ（数秒で消える） ----
  let toastTimer = 0;
  function showToast(text, ms, tag) {
    toast.textContent = text;
    toast.hidden = false;
    // 自己テストは、ページの時計で表示の長さを測る（試験の側の待ちに左右されないように）
    if (selftest) toast.dataset.shownAt = String(performance.now());
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toast.hidden = true;
      if (selftest) console.log('SELFTEST notice hidden ' + tag);
    }, ms);
  }

  // ホストの入力ソース（IBus のグローバルエンジン）が外から変えられ、ヘルパーが戻した（ime_reverted）。接続ごとに一度だけ知らせる
  const IME_NOTICE_MS = 6000;
  function onImeReverted() {
    if (imeNoticeShown) {
      if (selftest) console.log('SELFTEST notice ime ignored');
      return;
    }
    imeNoticeShown = true;
    showToast('ホストの入力ソースは使えません。日本語は手元の IME で変換・確定してください', IME_NOTICE_MS, 'ime');
    if (selftest) console.log('SELFTEST notice ime shown');
  }

  // ---- 無操作の切断の予告（ゲートウェイの idle_warning。予告の間に操作すれば idle_cleared で消える） ----
  let idleTimer = 0;
  function showIdleWarning(m) {
    const secs = Number.isFinite(m.remaining_s) ? Math.max(0, Math.round(m.remaining_s)) : 60;
    const deadline = performance.now() + secs * 1000;
    const tick = () => {
      const left = Math.max(0, Math.ceil((deadline - performance.now()) / 1000));
      idleWarnEl.textContent = `操作がないため、あと ${left} 秒で切断します（操作すると続きます）`;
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

  // ---------------- 再接続 ----------------
  // ページを再読み込みせずに WebRTC の接続を張り直し、クライアントの状態を初めに戻す
  // （ホーム画面に追加したアイコンから起動した場合など、再読み込みしにくいときの復旧用）。
  // 別のクライアントに置き換えられた後でも押せる（押すと、こちらが接続を取り戻す）
  reconnectBtn.addEventListener('click', (ev) => {
    ev.stopPropagation();
    reconnectBtn.blur();
    if (selftest) console.log('SELFTEST reconnect');
    sink.blur();
    releaseAll('reconnect'); // teardown でも呼ばれるが、チャネルが開いているうちに送る
    teardown('close_reconnect');
    replaced = false;
    idleClosed = false;
    lastDecoded = null;
    ui.platform.textContent = '–';
    ui.platform.className = '';
    ui.alert.hidden = true;
    ui.size.textContent = '';
    ui.echo.textContent = '';
    ui.kbd.textContent = '–';
    setStatus(kf.status, '', '');
    connect('reconnect');
  });

  // ---------------- ログアウト ----------------

  $('logout').addEventListener('click', async () => {
    releaseAll('logout');
    teardown('close_logout');
    try {
      await fetch('/api/logout', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: '{}' });
    } finally {
      location.replace('/');
    }
  });

  // ---------------- 自己テスト（#selftest、ヘッドレスブラウザでの確認用） ----------------

  function runSelftest() {
    console.log('SELFTEST control open');
    setTimeout(() => {
      ptr.x = 0.25; ptr.y = 0.75; ptr.moved = true; flushMotion();
      sendInput({ t: 'button', x: 0.25, y: 0.75, b: 1 });
      sendInput({ t: 'button', x: 0.25, y: 0.75, b: 0 });
      ptr.wy = 120; flushMotion();
      sendKey('KeyA', true, 1, 'selftest'); sendKey('KeyA', false, 1, 'selftest');
      sendText('日本語テキスト', 'selftest');
      sendKey('KeyB', true, 0, 'selftest'); // 押したまま release_all で離す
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

  // 設定「ホストのカーソルを手元で描く」を切って入れ直し、ヘルパーの描き方が embedded → client と往復し、
  // 接続が同じまま続くことを確かめる（入力は送らない。実際の helper でも使う：selftest-cdp -cursor-toggle）
  if (selftest) {
    // 日本語入力の確認（selftest-cdp -ime）：拡大の設定と、入力欄・変換中の文字・HUD の位置（中身は返さない）
    window.__y2SelftestView = (s, tx, ty) => {
      Object.assign(view, { s, tx, ty });
      applyView();
      return `${view.s},${view.tx},${view.ty}`;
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
          if (cursorMode && cursorMode.mode === m) { clearInterval(id); resolve(); } else if (performance.now() - t0 > 5000) { clearInterval(id); reject(new Error(m + ' にならない')); }
        }, 50);
      });
      try {
        if (!cursorMode) throw new Error('cursor_mode が届いていない');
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
  }

  // ホストのカーソル：手元のマウスの移動で CSS の cursor になり、ホスト側の動きで重ねて描き、
  // 設定を切ると映像に描き込む方式に（接続を切らずに）切り替わり、入れ直すと戻る
  async function selftestCursor() {
    const waitFor = (cond, ms) => new Promise((resolve, reject) => {
      const t0 = performance.now();
      const id = setInterval(() => {
        if (cond()) { clearInterval(id); resolve(); } else if (performance.now() - t0 > ms) { clearInterval(id); reject(new Error('時間切れ')); }
      }, 50);
    });
    const moveMouse = (fx, fy) => {
      const r = video.getBoundingClientRect();
      video.dispatchEvent(new PointerEvent('pointermove', { pointerType: 'mouse', bubbles: true,
        clientX: r.left + r.width * fx, clientY: r.top + r.height * fy }));
    };
    const cssApplied = () => /image-set\(|url\(/.test(getComputedStyle(video).cursor);
    if (!cursorMode || !cursorMode.modes.includes('embedded')) return;
    // ヘッドレス Chrome はマウスのない端末として始まる（タッチの描き方）。マウスの移動でマウスの描き方になる
    await waitFor(() => cursorMode.mode === 'client' && hostCursor.desc.startsWith('overlay'), 8000);
    moveMouse(0.3, 0.3);
    await waitFor(() => hostCursor.desc.startsWith('css kind=mouse'), 3000);
    console.log('SELFTEST cursor css applied=' + cssApplied());
    // ホスト側の動き（モックは 3 秒ごと）で、その位置に重ねて描く
    await waitFor(() => hostCursor.desc === 'overlay kind=mouse pos=host', 5000);
    const o = $('host-cursor').getBoundingClientRect();
    console.log(`SELFTEST cursor overlay visible=${!$('host-cursor').hidden && o.width > 0}`);
    // 設定を切る → embedded → 入れ直す → client（接続は切らない）
    const pcBefore = pc;
    curBox.click();
    await waitFor(() => cursorMode && cursorMode.mode === 'embedded', 3000);
    console.log(`SELFTEST cursor off css=${cssApplied()} overlay=${!$('host-cursor').hidden}`);
    curBox.click();
    await waitFor(() => cursorMode && cursorMode.mode === 'client', 3000);
    moveMouse(0.6, 0.4);
    await waitFor(() => hostCursor.desc.startsWith('css kind=mouse'), 3000);
    console.log(`SELFTEST cursor restored css=${cssApplied()} same_connection=${pc === pcBefore && pc.connectionState === 'connected'}`);
  }

  // 確定文字列の入れ方の切り替え：ボタンを押してクリップボード方式にし、確定文字列を送る（切り替えられなければ何もしない）
  function selftestTextMethod() {
    if (!textMethod || tmToggle.disabled || textMethod.method !== 'ibus') return;
    tmToggle.click();
    const wait = setInterval(() => {
      if (textMethod && textMethod.method === 'clipboard') {
        clearInterval(wait);
        sendText('切り替え後', 'selftest');
      }
    }, 50);
  }

  // ---------------- サーバーの設定（docs/SETTINGS.md） ----------------

  // 端末の既定値（サーバーの client_defaults）を、端末で変えていない項目に使う。端末で変えた値（localStorage）が優先する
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
    if (selftest) console.log('SELFTEST client_defaults ' + (used.join(' ') || 'none'));
  }

  // 確定待ちの帯（新しい設定で接続したとき）。残り時間を数え、期限が来たら消す
  const trialBox = $('settings-trial');
  const trialText = $('settings-trial-text');
  let trialTimer = null;
  let trialDeadline = 0;
  function showSettingsTrial(t) {
    if (!t || typeof t.remaining_ms !== 'number' || t.remaining_ms <= 0) {
      hideSettingsTrial();
      return;
    }
    trialDeadline = performance.now() + t.remaining_ms;
    const tick = () => {
      const left = Math.ceil((trialDeadline - performance.now()) / 1000);
      if (left <= 0) { hideSettingsTrial(); return; }
      trialText.textContent = `新しい設定を試しています。残り ${left} 秒で元の設定に戻ります。`;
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
  async function settingsAction(action) {
    $('settings-keep').disabled = $('settings-revert').disabled = true;
    try {
      const r = await fetch('/api/settings/' + action, { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: '{}' });
      const j = await r.json().catch(() => ({}));
      if (selftest) console.log(`SELFTEST settings_${action} status=${r.status}`);
      hideSettingsTrial();
      if (r.ok) {
        showToast(action === 'confirm' ? '新しい設定を残しました。' : '元の設定に戻します。ゲートウェイが起動し直すと、つなぎ直します。');
      } else {
        showToast(j.message || '設定の変更を確定・取り消しできませんでした。');
      }
    } catch (e) {
      noteError('settings ' + action, e);
    } finally {
      $('settings-keep').disabled = $('settings-revert').disabled = false;
    }
  }
  $('settings-keep').addEventListener('click', () => settingsAction('confirm'));
  $('settings-revert').addEventListener('click', () => settingsAction('revert'));

  // ログインしたクライアントへの情報（ホストのキー配列、端末の既定値、確定待ち）を受け取ってから接続する
  // （低遅延の再生は接続のときに決まるので、既定値を先に知る）。受け取れなければ既定のまま
  async function loadSession() {
    try {
      const r = await fetch('/api/session', { credentials: 'same-origin' });
      const s = await r.json();
      if (s.host_layout && window.Y2KeyInput) window.Y2KeyInput.setHostLayout(s.host_layout);
      applyClientDefaults(s.client_defaults);
      showSettingsTrial(s.settings_trial);
    } catch (_) { /* 既定のまま */ }
  }

  loadSession().finally(() => connect('initial'));
})();
