// The terminal (docs/TERMINAL.md): a shell of the host, drawn over the screen in the same page, because it goes through
// the same connection. app.js loads this file, termkeys.js, webauthn.js and xterm.js when the terminal is opened for the
// first time, and only offers it when the gateway has terminals (/api/session: shell). window.Y2Terminal (and
// module.exports for the unit tests).
//
// The channel "terminal": binary messages are the bytes of the terminal, text messages are JSON.
//   to the host:   begin | open { assertion, cols, rows } | resize { cols, rows } | close
//   from the host: challenge { options } | opened { resumed, keeps } | error { code } | ended { code }
(function (root) {
  'use strict';
  const node = typeof module !== 'undefined' && module.exports;
  const I = node ? require('./i18n.js') : root.Y2I18n;
  const t = I.t;

  const CHUNK = 8192;             // bytes in one message (the gateway takes 16 KiB)
  const PASTE_MAX = 100000;       // characters pasted at once (the gateway holds 256 KiB that the program has not read)
  const ANSWER_MS = 50000;        // a challenge is answered within this time (the host waits for 60 s)
  const CONVERT_MS = 2000;       // without the candidates by then, the reading is used as it is
  const FROZEN_MAX = 2 << 20;     // output held back while text is selected
  const FONT_MIN = 8, FONT_MAX = 28;
  const NEWEST = '\x1b[24;9~';    // to the newest line (gateway/internal/shell/tmux.conf, User0)

  // ---- Without the page (unit tests) ----
  // reason: what a code of the host means for the person who uses the terminal
  function reason(code) {
    switch (code) {
      case 'not_allowed': return t('This passkey may not open terminals. Allow it on the computer: y2-remotectl shell allow');
      case 'locked': return t('The computer is locked, or nobody is logged in to it. Unlock it first.');
      case 'verify': return t('The passkey was not accepted, or it took too long.');
      case 'too_many': return t('Too many terminals, or too many tries. Wait a moment.');
      case 'start': return t('The shell could not be started. The log of y2-remote-shell.service says why.');
      case 'unavailable': return t('The service for terminals is not running on the computer (y2-remote-shell.service).');
      case 'stopped': return t('Sharing was stopped on the computer.');
      case 'exited': return t('The shell ended.');
      case 'closed_on_host': return t('The terminal was disconnected on the computer.');
      case 'service_stopped': return t('The service for terminals was stopped on the computer.');
      default: return t('The terminal was disconnected.');
    }
  }

  // cleanPaste takes out what could act as a key (control characters) and tells how many there were
  // Characters that change how the text around them looks (another direction, no width) are taken out, too: what is shown
  // before it is pasted has to be what the shell gets. What belongs to an emoji stays. What looks like a space, but is none
  // to a shell, becomes one and counts as well (not the wide space of Japanese, which is seen)
  function cleanPaste(raw) {
    const all = [...String(raw).replace(/\r\n?/g, '\n')];
    const pic = (i) => /\p{Extended_Pictographic}/u.test(all[i] || '');
    const emoji = (i) => (all[i] === '\ufe0f' && (pic(i - 1) || (/[0-9#*]/.test(all[i - 1] || '') && all[i + 1] === '\u20e3')))
      || (all[i] === '\u200d' && pic(i + 1) && (pic(i - 1) || /\p{Emoji_Modifier}/u.test(all[i - 1] || '') || (all[i - 1] === '\ufe0f' && pic(i - 2))));
    let removed = 0;
    const kept = all.map((c, i) => {
      if (c === '\n' || c === '\t' || c === ' ' || c === '\u3000' || emoji(i)) return c;
      if (/[\p{Zs}\u2800]/u.test(c)) { removed++; return ' '; }
      if (/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Default_Ignorable_Code_Point}]/u.test(c)) { removed++; return ''; }
      return c;
    });
    const text = kept.join('').replace(/\n+$/, '');
    return { text, lines: text.split('\n'), removed };
  }
  // Text with letters that are written from right to left: a page shows what is between them in another order
  const turns = (s) => /[\u0590-\u08ff\ufb1d-\ufdff\ufe70-\ufefc\u{10800}-\u{10fff}\u{1e800}-\u{1efff}]/u.test(s);

  // chunks splits bytes into messages
  function chunks(bytes) {
    const out = [];
    for (let i = 0; i < bytes.length; i += CHUNK) out.push(bytes.subarray(i, i + CHUNK));
    return out;
  }

  // kindOf: characters of the same kind next to each other are selected together by a long press
  function kindOf(c) {
    if (/\s/.test(c)) return 0;
    if (/[\u3041-\u309f]/.test(c)) return 1;
    if (/[\u30a0-\u30ff]/.test(c)) return 2;
    if (/[\u3400-\u9fff\u3005]/.test(c)) return 3;
    return /[\w./:@%+~=-]/.test(c) ? 4 : 5;
  }

  // wheel: n lines up (negative) or down for a program that has the mouse (SGR form), at a cell counted from 0
  function wheel(n, col, row) { return `\x1b[<${n < 0 ? 64 : 65};${col + 1};${row + 1}M`.repeat(Math.min(Math.abs(n), 50)); }

  const THEMES = {
    dark: { background: '#101418', foreground: '#e6e6e6', selectionBackground: '#3f6ea8', selectionInactiveBackground: '#3f6ea8' },
    light: { background: '#fbfbf8', foreground: '#1f2328', selectionBackground: '#a9cdf5', selectionInactiveBackground: '#a9cdf5',
      black: '#24292f', red: '#b3261e', green: '#0b6b2e', yellow: '#7a5200', blue: '#0a4fa8', magenta: '#7d3caf', cyan: '#0b6470', white: '#57606a',
      brightBlack: '#57606a', brightRed: '#b3261e', brightGreen: '#0b6b2e', brightYellow: '#7a5200', brightBlue: '#0a4fa8', brightMagenta: '#7d3caf',
      brightCyan: '#0b6470', brightWhite: '#24292f' },
  };

  const store = {
    get(k) { try { return localStorage.getItem('y2-remote.term-' + k); } catch (_) { return null; } },
    set(k, v) { try { localStorage.setItem('y2-remote.term-' + k, v); } catch (_) { /* private mode */ } },
  };

  // ---- xterm.js under the page's Content-Security-Policy ----
  // The policy forbids style elements and style attributes made by scripts. xterm.js is used as it is published; these
  // give it a document whose "style" elements put their text into a constructed style sheet, and whose spans take a
  // style attribute through the CSSOM. Both are allowed, so the policy stays as strict as before.
  function strictDocument() {
    const sheets = [];
    const make = Document.prototype.createElement;
    const setText = Object.getOwnPropertyDescriptor(Node.prototype, 'textContent');
    function setAttribute(name, value) {
      if (name === 'style') this.style.cssText = value;
      else Element.prototype.setAttribute.call(this, name, value);
    }
    function createElement(name) {
      const n = String(name).toLowerCase();
      if (n !== 'style') {
        const e = make.call(document, name);
        if (n === 'span') e.setAttribute = setAttribute;
        return e;
      }
      const e = make.call(document, 'div'), sheet = new CSSStyleSheet();
      e.hidden = true;
      sheets.push(sheet);
      document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
      Object.defineProperty(e, 'textContent', { get: () => '', set(v) { sheet.replaceSync(v); setText.set.call(e, ''); } });
      return e;
    }
    const doc = new Proxy(document, {
      get(d, k) {
        if (k === 'createElement') return createElement;
        const v = Reflect.get(d, k, d);
        return typeof v === 'function' ? v.bind(d) : v;
      },
      set: (d, k, v) => Reflect.set(d, k, v, d),
    });
    return {
      doc,
      // during: a part of xterm.js uses the page's document whatever it is given
      during(f) { document.createElement = createElement; try { return f(); } finally { delete document.createElement; } },
      dispose() { document.adoptedStyleSheets = document.adoptedStyleSheets.filter((s) => !sheets.includes(s)); },
    };
  }

  const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; };
  function button(text, fn, cls, name) {
    const b = el('button', cls, text);
    b.type = 'button';
    if (name) { b.setAttribute('aria-label', name); b.title = name; }
    b.addEventListener('click', fn);
    return b;
  }

  // open draws the terminal over the page and asks for the passkey. Returns { connected(), lost(), close(), ends(), ... }.
  // opts: { channel() -> the RTCDataChannel (open or opening) or null, canConvert() -> bool, onState() (ends() may be
  // another now), held() -> whether nothing may be typed for now, onClose(), log(text) }
  function open(opts) {
    const log = opts.log || (() => {});
    const held = () => !!(opts.held && opts.held());
    const touch = navigator.maxTouchPoints > 0;
    const root = el('section');
    root.id = 'term';
    root.setAttribute('role', 'dialog');
    root.setAttribute('aria-label', t('Terminal'));
    const top = el('div', 'top'), bar = el('div', 'bar'), view = el('div', 'view'), screen = el('div', 'screen');
    const line = el('div', 'curline'), compBox = el('div', 'compose'), cur = el('div', 'cur'), layer = el('div', 'touch');
    const ha = el('div', 'handle a'), hb = el('div', 'handle b'), menu = el('div', 'selmenu');
    const bottom = el('div', 'bottom'), strip = el('div', 'strip'), pad = el('div', 'kbd'), guide = el('div', 'flickguide');
    const sheetEl = el('div', 'sheet'), toastEl = el('div', 'toast');
    toastEl.setAttribute('role', 'status');
    const unwide = button('\u25BE', () => setRoomy(false), 'unwide', t('Show the bar'));
    const newest = button(t('Newest'), () => { stopGlide(); toBottom(true); }, 'newest');
    for (const e of [line, compBox, cur, ha, hb, menu, unwide, newest, guide, sheetEl, toastEl]) e.hidden = true;
    view.append(screen, line, compBox, cur, layer, ha, hb, menu, unwide, newest);
    top.append(bar, view);
    bottom.append(strip, pad);
    root.append(top, bottom, guide, sheetEl, toastEl);

    // The rest of the page cannot be reached meanwhile: neither by touch nor by keys (those would go to the host).
    // Except the way back from a zoom of the whole page (app.js, showPageFit), which sends nothing to the host
    const others = [...document.body.children].filter((e) => !e.inert && e.id !== 'page-fit' && !/^(SCRIPT|LINK|STYLE)$/.test(e.tagName));
    if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
    for (const e of others) e.inert = true;
    document.body.appendChild(root);

    // ---- The terminal ----
    let fontSize = Math.max(FONT_MIN, Math.min(FONT_MAX, parseFloat(store.get('font')) || (touch ? 13 : 15)));
    let light = store.get('light') === '1';
    const strict = strictDocument();
    const term = new window.Terminal({
      fontSize, fontFamily: 'Menlo, ui-monospace, "SF Mono", "DejaVu Sans Mono", "Noto Sans Mono CJK JP", "Hiragino Sans", monospace',
      lineHeight: 1.15, scrollback: 5000, allowProposedApi: true, cursorBlink: false, cursorInactiveStyle: 'block', macOptionIsMeta: true,
      documentOverride: strict.doc, linkHandler: { activate() {} }, // links of programs are not opened by a tap
    });
    term.loadAddon(new window.Unicode11Addon.Unicode11Addon());
    term.unicode.activeVersion = '11';
    strict.during(() => term.open(screen));
    if (touch) term.textarea.setAttribute('inputmode', 'none'); // the keyboard below is used, not that of the device
    const core = term._core;
    core._renderService._renderer.value._rowFactory._document = strict.doc; // (it was given the page's document)
    const wc = (c) => Math.max(0, core.unicodeService.wcwidth(c.codePointAt(0)));
    const cell = () => { const c = core._renderService.dimensions.css.cell; return { w: c.width || 8, h: c.height || 16 }; };
    const buf = () => term.buffer.active;
    const alt = () => buf().type === 'alternate';
    const focus = () => { if (sheetEl.hidden) term.focus(); };

    // The cursor: a band over its line with a mark at the left, and a block that does not blink. Easier to find on a small
    // screen than the block of xterm.js, which is not drawn
    let curAt = null, drawing = 0;
    function look() {
      const th = THEMES[light ? 'light' : 'dark'];
      term.options.theme = { ...th, cursor: 'rgba(0, 0, 0, 0)', cursorAccent: th.foreground };
      root.classList.toggle('light', light);
      drawCursor();
    }
    function drawCursor() {
      drawing = 0;
      const c = cell(), b = buf();
      const p = curAt || { row: b.baseY + b.cursorY - b.viewportY, col: Math.min(b.cursorX, term.cols - 1), over: 0 };
      const hidden = state !== 'open' || (!curAt && (core.coreService.isCursorHidden || p.row < 0 || p.row >= term.rows));
      cur.hidden = line.hidden = hidden;
      if (hidden) return;
      const l = curAt ? null : b.getLine(b.viewportY + p.row), k = l && l.getCell(p.col);
      const y = (p.row - p.over) * c.h;
      const w = curAt ? 3 : (k && k.getWidth() === 2 ? 2 : 1) * c.w; // while text is composed, narrow: it hides nothing
      Object.assign(cur.style, { left: p.col * c.w - (curAt ? 1.5 : 0) + 'px', top: y + 'px', width: w + 'px', height: c.h + 'px',
        fontSize: fontSize + 'px', lineHeight: c.h + 'px', fontFamily: term.options.fontFamily });
      cur.textContent = k ? k.getChars() : '';
      Object.assign(line.style, { top: y + 'px', height: c.h + 'px' });
    }
    const redraw = () => { if (!drawing) drawing = requestAnimationFrame(drawCursor); };
    term.onCursorMove(redraw); term.onWriteParsed(redraw); term.onScroll(redraw); term.onResize(redraw);

    // ---- The channel ----
    // state: 'ask' (the passkey is asked for), 'starting', 'open', 'ended'
    let state = 'ask', ch = null, closed = false, keeps = true;
    let challenge = null, until = 0, atOnce = false, prompting = null;
    const enc = new TextEncoder();
    function tell(m) { if (ch && ch.readyState === 'open') ch.send(JSON.stringify(m)); }
    // While the connection is interrupted, what is typed would wait in the browser and reach the shell later, when the
    // screen may show another question: it is dropped, and the page says so. As with the input of the screen (app.js)
    let away = false;
    function interrupted(on) {
      away = on;
      if (on && state === 'open') toast(t('No connection. What you type now is not sent.'), 60000);
      else toastEl.hidden = true;
    }
    // The gateway dropped what was typed just before the page noticed the interruption
    function dropped() {
      if (state === 'open') toast(t('The connection was interrupted. What you typed meanwhile was not sent.'), 5000);
    }
    function send(data) {
      if (closed || state !== 'open' || !ch || ch.readyState !== 'open') return;
      if (away) { interrupted(true); return; }
      if (held()) return; // the button over the page says so
      for (const c of chunks(enc.encode(data))) ch.send(c);
    }
    function type(data) { dropSelection(); toBottom(false); send(data); }
    term.onData(send); // a physical keyboard, pasted text, and the terminal's own answers to the host
    term.onBinary((s) => { if (state === 'open' && !away && !held() && ch && ch.readyState === 'open') ch.send(Uint8Array.from(s, (c) => c.charCodeAt(0))); });

    // begin asks the host for a challenge. The passkey prompt itself needs a tap in some browsers, so the challenge is
    // there before the button is pressed
    function begin() {
      challenge = null;
      state = 'ask';
      const c = opts.channel();
      if (c === false) { ask(t('Go back to the screen and press "Reconnect" there. Then open the terminal again.')); return; }
      if (!c) { ask(t('There is no connection to the computer. It is tried again by itself.')); return; }
      if (c !== ch) {
        ch = c;
        ch.binaryType = 'arraybuffer';
        ch.onmessage = (ev) => { if (ch === c && !closed) receive(ev.data); };
        ch.onclose = () => { if (ch === c) lost(); };
      }
      if (ch.readyState === 'open') tell({ type: 'begin' });
      else ch.onopen = () => { if (ch === c && state === 'ask') tell({ type: 'begin' }); };
      ask('');
    }
    function receive(data) {
      if (typeof data !== 'string') { if (state === 'open') output(new Uint8Array(data)); return; }
      let m;
      try { m = JSON.parse(data); } catch (_) { return; }
      log('terminal message ' + m.type + (m.code ? ' code=' + m.code : ''));
      switch (m.type) {
        case 'challenge':
          if (state !== 'ask' || !m.options) return;
          challenge = m.options;
          until = performance.now() + ANSWER_MS;
          if (atOnce) verify(); else ask('');
          break;
        case 'opened':
          if (state !== 'starting') return;
          state = 'open';
          keeps = m.keeps === true;
          opts.onState();
          closeSheet();
          term.reset();
          tell({ type: 'resize', cols: term.cols, rows: term.rows }); // it may have changed while the passkey was asked for
          redraw();
          if (!keeps) toast(t('Without tmux on the computer, the terminal ends when you leave it or the connection is lost.'), 5000);
          break;
        case 'error': end(reason(m.code)); break;
        case 'ended': if (state === 'open') end(reason(m.code)); break;
      }
    }
    async function verify() {
      atOnce = false;
      if (!challenge || performance.now() > until) { atOnce = true; begin(); return; }
      const o = challenge;
      challenge = null;
      state = 'starting';
      ask('');
      const abort = prompting = new AbortController();
      let cred;
      try {
        cred = await navigator.credentials.get({ ...Y2Auth.requestOptions(o), signal: abort.signal });
        if (!cred) throw new Error('no credential');
      } catch (e) {
        if (prompting === abort && !closed && state === 'starting') { state = 'ask'; ask(I.text(Y2Auth.describeError(e))); }
        return;
      }
      if (prompting !== abort || closed || state !== 'starting') return;
      prompting = null;
      tell({ type: 'open', assertion: Y2Auth.credentialJSON(cred), cols: term.cols, rows: term.rows });
    }
    // ask shows the card with the button for the passkey
    function ask(problem) {
      const wait = state === 'starting' || (!challenge && !problem);
      sheet(t('Open a terminal'), (b) => {
        b.append(el('p', '', t('In a terminal, everything can be done that you can do on the computer. That is why it asks for your passkey every time.')));
        if (problem) b.append(el('p', 'warn', problem));
      }, [[wait ? t('One moment…') : t('Use the passkey'), verify, 'main'], [t('Back to the screen'), close, '']]);
      sheetEl.querySelector('.main').disabled = wait;
    }
    function end(why) {
      if (state === 'ended') return;
      state = 'ended';
      opts.onState();
      challenge = null;
      atOnce = false;
      if (prompting) { prompting.abort(); prompting = null; }
      kbd.reset();
      dropSelection();
      frozen = []; frozenSize = 0;
      // What was printed last does not stay on the device for whoever has it next. Output that waits to be drawn comes
      // before the second one
      term.reset();
      term.write('', () => { if (state === 'ended' && !closed) { term.reset(); redraw(); } });
      sheet(t('No terminal'), (b) => b.append(el('p', '', why)), [[t('Open it again'), () => { atOnce = true; begin(); }, 'main'], [t('Back to the screen'), close, '']]);
      redraw();
    }
    function lost() {
      if (closed) return;
      interrupted(false); // the next connection starts anew
      ch = null;
      if (state === 'ended') return;
      const was = state === 'open';
      end(was && keeps ? t('The connection was interrupted. What runs in the terminal goes on.') : t('The connection was interrupted.'));
    }
    function connected() { if (state === 'ask' && !challenge) begin(); }
    function close() {
      if (closed) return;
      if (state === 'open' && !keeps) {
        sheet(t('End the terminal?'), (b) => b.append(el('p', '', t('Without tmux on the computer, what runs in it ends too.'))),
          [[t('End it'), () => { keeps = true; close(); }, 'main'], [t('Cancel'), closeSheet, '']]);
        return;
      }
      closed = true;
      kbd.reset(); // a key that is held would repeat after the keyboard is gone
      if (prompting) prompting.abort();
      tell({ type: 'close' });
      if (ch) { ch.onmessage = ch.onclose = ch.onopen = null; }
      stopGlide();
      clearInterval(edge); clearTimeout(longTimer); clearTimeout(toastTimer); cancelAnimationFrame(drawing);
      watch.disconnect();
      window.removeEventListener('resize', onResize);
      for (const n of GUARDED) window.removeEventListener(n, guard, true);
      for (const n of DROPS) window.removeEventListener(n, noDrop, true);
      term.dispose();
      strict.dispose();
      root.remove();
      for (const e of others) e.inert = false;
      opts.onClose();
    }

    // Output. While text is selected the picture stands still, or the text would move away under the finger
    let frozen = [], frozenSize = 0;
    function output(bytes) {
      if (!sel) { term.write(bytes); return; }
      frozen.push(bytes);
      frozenSize += bytes.length;
      if (frozenSize > FROZEN_MAX) dropSelection();
    }

    // ---- Keys that miss the terminal ----
    // The key handlers of app.js listen on the document: without this, a key pressed while a button of the terminal had
    // the focus, or nothing, would be typed on the screen of the host
    const GUARDED = ['keydown', 'keyup', 'keypress', 'beforeinput', 'paste', 'copy', 'cut'];
    function guard(e) {
      if (root.contains(e.target) && e.target !== root) return;
      e.stopImmediatePropagation();
      if (e.type === 'keydown') focus();
      if (e.cancelable && !(e.metaKey || e.ctrlKey)) e.preventDefault();
    }
    for (const n of GUARDED) window.addEventListener(n, guard, true);
    // Files dropped here would go to the clipboard of the screen's host, behind the terminal
    const DROPS = ['dragenter', 'dragover', 'drop'];
    function noDrop(e) {
      e.preventDefault();
      e.stopImmediatePropagation();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'none';
    }
    for (const n of DROPS) window.addEventListener(n, noDrop, true);
    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown') return true;
      kbd.commit();
      if (e.ctrlKey && e.shiftKey && e.code === 'KeyC') { e.preventDefault(); const s = term.getSelection(); if (s) copy(s); return false; }
      if (e.ctrlKey && e.shiftKey && e.code === 'KeyV') return false; // the browser pastes
      if (!/^(Shift|Control|Alt|Meta)/.test(e.code)) { dropSelection(); scrolled = 0; showNewest(); }
      return true;
    });

    // ---- Size and arrangement ----
    let hideKbd = !touch, half = false, side = store.get('side') !== '0', roomy = false, fitting = 0;
    function place() {
      const W = root.clientWidth, H = root.clientHeight, low = H < 480;
      root.classList.toggle('low', low);
      root.classList.toggle('wide', roomy);
      unwide.hidden = !roomy;
      let seg = null;
      try { seg = window.viewport && window.viewport.segments; } catch (_) { /* not there */ }
      const split = hideKbd ? null : window.Y2Layout.splitOf(seg, half, 0.5, W, H);
      // A phone held sideways: the keyboard goes to the right. Below, it would leave the terminal a few lines
      const beside = low && W >= 620 && side && !hideKbd;
      root.classList.toggle('beside', beside);
      const rows = kbd.rows(), stripH = low ? 30 : roomy ? 34 : 38;
      let rowH = Math.floor(Math.max(38, Math.min(50, Math.floor(H * 0.058))) * (roomy ? 0.92 : 1));
      if (beside) rowH = Math.max(31, Math.min(56, Math.floor((H - stripH - 12) / rows)));
      else if (low) rowH = Math.floor(155 / rows);
      else if (split) rowH = Math.max(34, Math.min(64, Math.floor((split.bottom.height - stripH - 10) / rows)));
      root.style.setProperty('--row-h', rowH + 'px');
      root.style.setProperty('--strip-h', stripH + 'px');
      pad.hidden = hideKbd;
      root.style.gridTemplateRows = beside ? 'minmax(0, 1fr)' : split ? `${split.bottom.top}px 1fr` : 'minmax(0, 1fr) auto';
    }
    function fit() {
      cancelAnimationFrame(fitting);
      fitting = requestAnimationFrame(() => {
        if (closed) return;
        place();
        const box = view.getBoundingClientRect(), c = cell();
        if (!(box.width > 0 && box.height > 0)) return;
        const cols = Math.max(20, Math.min(500, Math.floor((box.width - 8) / c.w))), rows = Math.max(3, Math.min(200, Math.floor(box.height / c.h)));
        if (cols !== term.cols || rows !== term.rows) {
          dropSelection();
          term.resize(cols, rows);
          if (state === 'open') tell({ type: 'resize', cols, rows });
          log(`terminal size cols=${cols} rows=${rows}`);
        }
        compose(parts);
      });
    }
    function setRoomy(on) { roomy = on; kbd.refresh(); fit(); }
    function setKbd(on) { hideKbd = !on; kbd.refresh(); fit(); focus(); }
    function setFont(n) {
      n = Math.max(FONT_MIN, Math.min(FONT_MAX, Math.round(n * 2) / 2));
      if (n === fontSize) return;
      fontSize = n;
      term.options.fontSize = n;
      store.set('font', String(n));
      toast(t('Text size {n}', { n }));
      requestAnimationFrame(fit);
    }

    // ---- Text being composed: at the cursor, going on in the next line at the right edge ----
    let parts = null;
    function compose(p) {
      parts = p;
      compBox.textContent = '';
      compBox.hidden = !p;
      screen.style.transform = compBox.style.transform = '';
      curAt = null;
      redraw();
      if (!p) return;
      const c = cell(), b = buf();
      let row = b.baseY + b.cursorY - b.viewportY, col = b.cursorX;
      for (const q of p) {
        for (const x of q.t) {
          const w = wc(x);
          if (col + w > term.cols) { col = 0; row++; }
          const s = el('span', q.on ? 'on' : '', x);
          Object.assign(s.style, { left: col * c.w + 'px', top: row * c.h + 'px', width: w * c.w + 'px', height: c.h + 'px', lineHeight: c.h + 'px', fontSize: fontSize + 'px' });
          compBox.appendChild(s);
          col += w;
        }
      }
      if (col >= term.cols) { col = 0; row++; }
      const over = Math.max(0, row - term.rows + 1);
      curAt = { row, col, over };
      if (over) screen.style.transform = compBox.style.transform = `translateY(${-over * c.h}px)`;
    }

    // ---- Scrolling ----
    // With tmux the output of before is on the host: the movement of the finger goes there as the wheel (tmux.conf)
    let scrolled = 0; // about how many lines above the newest one
    function scrollLines(n, x, y) {
      if (term.modes.mouseTrackingMode !== 'none') {
        const p = posAt(x, y);
        dropSelection();
        send(wheel(n, p.x, p.y - buf().viewportY));
        scrolled = Math.max(0, scrolled - n);
      } else if (alt()) {
        const app = term.modes.applicationCursorKeysMode;
        send(((app ? '\x1bO' : '\x1b[') + (n < 0 ? 'A' : 'B')).repeat(Math.min(Math.abs(n), 50)));
      } else {
        term.scrollLines(n);
        scrolled = buf().baseY - buf().viewportY;
      }
      showNewest();
    }
    function toBottom(tellHost) {
      if (tellHost && alt()) send(NEWEST);
      if (!alt()) term.scrollToBottom();
      scrolled = 0;
      showNewest();
    }
    const showNewest = () => { newest.hidden = scrolled < (alt() ? term.rows : 1) || !!sel; };

    // ---- Selection ----
    let sel = null; // { a, b }: the first and the last cell ({ x, y }, y counted from the start of the buffer)
    const lineOf = (y) => buf().getLine(y);
    function posAt(x, y) {
      const r = screen.getBoundingClientRect(), c = cell();
      const col = Math.max(0, Math.min(term.cols - 1, Math.floor((x - r.left) / c.w)));
      const row = Math.max(0, Math.min(term.rows - 1, Math.floor((y - r.top) / c.h)));
      return { x: col, y: row + buf().viewportY };
    }
    const before = (p, q) => p.y < q.y || (p.y === q.y && p.x <= q.x);
    const widthAt = (p) => { const l = lineOf(p.y), k = l && l.getCell(p.x); return k ? k.getWidth() : 1; };
    function setSelection(a, b) {
      if (!before(a, b)) [a, b] = [b, a];
      if (widthAt(a) === 0 && a.x > 0) a = { x: a.x - 1, y: a.y }; // the right half of a wide character
      if (widthAt(b) === 2) b = { x: Math.min(term.cols - 1, b.x + 1), y: b.y };
      sel = { a, b };
      term.select(a.x, a.y, (b.y - a.y) * term.cols + b.x - a.x + 1);
      showHandles();
      showNewest();
    }
    function dropSelection() {
      if (!sel) return;
      sel = null;
      term.clearSelection();
      showHandles();
      const f = frozen;
      frozen = []; frozenSize = 0;
      for (const b of f) term.write(b);
    }
    function wordAt(p) {
      const l = lineOf(p.y);
      const at = (x) => { const k = l && l.getCell(x); return k ? (k.getWidth() === 0 && x > 0 ? at(x - 1) : k.getChars() || ' ') : ' '; };
      const k = kindOf(at(p.x));
      let a = p.x, b = p.x;
      while (a > 0 && kindOf(at(a - 1)) === k) a--;
      while (b < term.cols - 1 && kindOf(at(b + 1)) === k) b++;
      return [{ x: a, y: p.y }, { x: b, y: p.y }];
    }
    function showHandles() {
      const c = cell(), v = buf().viewportY;
      const put = (h, p, last) => {
        h.hidden = !p || p.y < v || p.y >= v + term.rows;
        if (!h.hidden) { h.style.left = (p.x + (last ? 1 : 0)) * c.w + 'px'; h.style.top = (p.y - v + (last ? 1 : 0)) * c.h + 'px'; }
      };
      put(ha, sel && sel.a, false);
      put(hb, sel && sel.b, true);
      menu.hidden = !sel || dragging;
      if (menu.hidden) return;
      const H = view.clientHeight, y1 = (sel.a.y - v) * c.h, y2 = (sel.b.y - v + 1) * c.h;
      menu.style.top = (y1 - 52 > 0 ? y1 - 52 : y2 + 74 < H ? y2 + 30 : Math.max(4, H / 2 - 22)) + 'px';
      menu.style.left = Math.max(4, Math.min(view.clientWidth - menu.offsetWidth - 4, ((sel.a.x + sel.b.x) / 2) * c.w - menu.offsetWidth / 2)) + 'px';
    }
    menu.append(button(t('Copy'), () => { const s = term.getSelection(); dropSelection(); if (s) copy(s); focus(); }),
      button(t('Whole line'), () => {
        let a = sel.a.y, b = sel.b.y;
        while (a > 0 && lineOf(a) && lineOf(a).isWrapped) a--;
        while (lineOf(b + 1) && lineOf(b + 1).isWrapped) b++;
        setSelection({ x: 0, y: a }, { x: term.cols - 1, y: b });
      }), button(t('Cancel'), () => { dropSelection(); focus(); }));

    // ---- Fingers ----
    // One finger scrolls; held, it selects a word, and moved on, more. Two change the size of the text. A mouse selects
    const LONG = 420, SLOP = 10;
    const fingers = new Map();
    let act = null, dragging = false, longTimer = 0, rest = 0, speed = 0, glide = 0, pinch = null, edge = 0;
    function scrollBy(px, x, y) {
      const h = cell().h;
      rest += px;
      const n = Math.trunc(rest / h);
      if (!n) return;
      rest -= n * h;
      scrollLines(n, x, y);
    }
    function stopGlide() { cancelAnimationFrame(glide); glide = 0; }
    function startGlide(x, y) {
      let last = performance.now();
      const step = (now) => {
        const dt = Math.min(40, now - last);
        last = now;
        scrollBy(speed * dt, x, y);
        speed *= Math.pow(0.996, dt);
        glide = Math.abs(speed) > 0.03 ? requestAnimationFrame(step) : 0;
      };
      glide = requestAnimationFrame(step);
    }
    function dragTo(x, y) {
      const yy = y + (act.dy || 0);
      if (act.fixed) setSelection(act.fixed, posAt(x, yy));
      clearInterval(edge);
      edge = 0;
      const r = view.getBoundingClientRect();
      const dir = yy < r.top + 14 ? -1 : yy > r.bottom - 14 ? 1 : 0;
      if (dir && act.fixed && !alt()) edge = setInterval(() => { term.scrollLines(dir); setSelection(act.fixed, posAt(x, yy)); }, 60);
    }
    function endDrag() { clearInterval(edge); edge = 0; dragging = false; showHandles(); }
    layer.addEventListener('pointerdown', (e) => {
      e.preventDefault();
      try { layer.setPointerCapture(e.pointerId); } catch (_) { /* works without */ }
      stopGlide();
      focus();
      if (e.button > 0) return;
      fingers.set(e.pointerId, { x: e.clientX, y: e.clientY });
      clearTimeout(longTimer);
      if (fingers.size === 2) {
        const [p, q] = [...fingers.values()];
        pinch = { d: Math.hypot(p.x - q.x, p.y - q.y), size: fontSize };
        act = { t: 'pinch' };
        return;
      }
      if (fingers.size > 2) return;
      rest = 0; speed = 0;
      act = { t: 'wait', mouse: e.pointerType === 'mouse', x: e.clientX, y: e.clientY, ly: e.clientY, at: performance.now(), had: !!sel };
      if (!act.mouse) {
        window.Y2SoftKeys.pressTimer((timer) => { longTimer = timer; }, () => {
          if (!act || act.t !== 'wait') return;
          const word = wordAt(posAt(act.x, act.y));
          act = { t: 'select', word, fixed: null };
          dragging = true;
          setSelection(...word);
          if (navigator.vibrate) navigator.vibrate(10);
        }, () => performance.now(), LONG);
      }
    });
    layer.addEventListener('pointermove', (e) => {
      const f = fingers.get(e.pointerId);
      if (!f || !act) return;
      f.x = e.clientX; f.y = e.clientY;
      if (act.t === 'pinch' && pinch && fingers.size >= 2) {
        const [p, q] = [...fingers.values()];
        // Only a larger picture meanwhile; the size of the terminal changes once, when the fingers lift
        pinch.to = Math.max(FONT_MIN, Math.min(FONT_MAX, Math.round(pinch.size * 2 * Math.hypot(p.x - q.x, p.y - q.y) / Math.max(20, pinch.d)) / 2));
        screen.style.transform = `scale(${pinch.to / pinch.size})`;
        toast(t('Text size {n}', { n: pinch.to }));
        return;
      }
      if (act.t === 'wait' && Math.hypot(e.clientX - act.x, e.clientY - act.y) > (act.mouse ? 4 : SLOP)) {
        clearTimeout(longTimer);
        if (act.mouse) { act = { t: 'handle', fixed: posAt(act.x, act.y) }; dragging = true; } else { act.t = 'scroll'; act.ly = e.clientY; }
      }
      if (act.t === 'scroll') {
        const now = performance.now(), dy = act.ly - e.clientY;
        speed = 0.6 * speed + 0.4 * (dy / Math.max(1, now - act.at));
        act.ly = e.clientY; act.at = now;
        scrollBy(dy, e.clientX, e.clientY);
      } else if (act.t === 'handle') dragTo(e.clientX, e.clientY);
      else if (act.t === 'select') {
        const p = posAt(e.clientX, e.clientY), [a, b] = act.word;
        if (before(a, p) && before(p, b)) { act.fixed = null; setSelection(a, b); return; }
        act.fixed = before(p, a) ? b : a;
        dragTo(e.clientX, e.clientY);
      }
    });
    function lift(e) {
      if (!fingers.delete(e.pointerId)) return;
      clearTimeout(longTimer);
      if (!act) return;
      if (pinch) { const n = pinch.to; pinch = null; compose(parts); if (n) setFont(n); }
      if (act.t === 'scroll' && performance.now() - act.at < 60 && Math.abs(speed) > 0.2) startGlide(e.clientX, e.clientY);
      else if (act.t === 'wait' && e.type === 'pointerup') { if (act.had) dropSelection(); else if (hideKbd && !act.mouse) setKbd(true); }
      else if (act.t === 'select' || act.t === 'handle') endDrag();
      if (fingers.size === 0 || act.t !== 'pinch') act = null;
    }
    layer.addEventListener('pointerup', lift);
    layer.addEventListener('pointercancel', lift);
    layer.addEventListener('wheel', (e) => { e.preventDefault(); scrollBy(e.deltaMode === 1 ? e.deltaY * cell().h : e.deltaY, e.clientX, e.clientY); }, { passive: false });
    layer.addEventListener('touchstart', (e) => e.preventDefault(), { passive: false });
    for (const [h, last] of [[ha, false], [hb, true]]) {
      h.addEventListener('pointerdown', (e) => {
        e.preventDefault(); e.stopPropagation();
        if (!sel) return;
        h.setPointerCapture(e.pointerId);
        const r = screen.getBoundingClientRect(), c = cell(), p = last ? sel.b : sel.a;
        // the finger is below or above the text it moves, so that the text is in view
        act = { t: 'handle', fixed: last ? sel.a : sel.b, dy: r.top + (p.y - buf().viewportY + 0.5) * c.h - e.clientY };
        dragging = true;
        showHandles();
      });
      h.addEventListener('pointermove', (e) => { if (act && act.t === 'handle') dragTo(e.clientX, e.clientY); });
      const up = () => { if (act && act.t === 'handle') { act = null; endDrag(); } };
      h.addEventListener('pointerup', up);
      h.addEventListener('pointercancel', up);
      h.addEventListener('touchstart', (e) => e.preventDefault(), { passive: false });
    }
    root.addEventListener('contextmenu', (e) => { if (!e.target.closest('textarea, .preview')) e.preventDefault(); });
    root.addEventListener('gesturestart', (e) => e.preventDefault());

    // ---- Copy and paste ----
    async function copy(text) {
      try {
        await navigator.clipboard.writeText(text);
        toast(t('Copied'));
      } catch (_) {
        sheet(t('Copy it by hand'), (b) => {
          b.append(el('p', '', t('This browser did not allow copying. Hold the text below, select all of it, and copy it.')));
          const a = el('textarea', 'big'); a.value = text; a.readOnly = true; b.append(a);
        }, [[t('Close'), closeSheet, '']]);
      }
    }
    async function paste() {
      kbd.commit();
      let s = null;
      try { s = await navigator.clipboard.readText(); } catch (_) { /* by hand */ }
      if (closed || state !== 'open') return;
      if (s !== null) { askPaste(s); return; }
      let area;
      sheet(t('Paste'), (b) => {
        b.append(el('p', '', t('Hold the field below and choose Paste. You see the text again before it goes to the terminal.')));
        area = el('textarea', 'big');
        b.append(area);
      }, [[t('Go on'), () => { const v = area.value; closeSheet(); askPaste(v); }, 'main'], [t('Cancel'), closeSheet, '']]);
      area.focus();
    }
    // Several lines, and text that had invisible characters, are shown before they go
    function askPaste(raw) {
      const p = cleanPaste(raw);
      if (!p.text || state !== 'open') return;
      if (p.text.length > PASTE_MAX) { toast(t('This is too much text to paste at once.')); return; }
      const put = (s) => { closeSheet(); dropSelection(); toBottom(false); term.paste(s); focus(); };
      if (p.lines.length < 2 && !p.removed && !turns(p.text)) { put(p.text); return; }
      sheet(t('Paste {n} lines?', { n: p.lines.length }), (b) => {
        if (p.removed) b.append(el('p', 'warn', t('{n} invisible characters were taken out or became spaces.', { n: p.removed })));
        const pre = el('div', 'preview');
        p.lines.slice(0, 1000).forEach((l, i) => { const d = el('div'); d.append(el('i', '', String(i + 1)), document.createTextNode(l || ' ')); pre.append(d); });
        if (p.lines.length > 1000) pre.append(el('div', '', p.lines.slice(1000).join('\n'))); // all of it can be read; without numbers, it is drawn faster
        b.append(pre, el('p', 'weak', t('A shell waits for Enter before it runs them. Some other programs take each line at once.')));
      }, [[t('Paste'), () => put(p.text), 'main'], [t('Paste as one line'), () => put(p.lines.join(' ')), ''], [t('Cancel'), closeSheet, '']]);
    }
    term.textarea.addEventListener('paste', (e) => {
      e.preventDefault(); e.stopImmediatePropagation();
      askPaste(e.clipboardData ? e.clipboardData.getData('text/plain') : '');
    }, true);

    // ---- Sheets and notices ----
    let toastTimer = 0;
    function toast(s, ms) {
      toastEl.textContent = s;
      toastEl.hidden = false;
      clearTimeout(toastTimer);
      toastTimer = setTimeout(() => { toastEl.hidden = true; }, ms || 1600);
    }
    function sheet(title, fill, buttons) {
      sheetEl.textContent = '';
      const card = el('div', 'card'), body = el('div', 'body'), foot = el('div', 'foot');
      fill(body);
      for (const [text, fn, cls] of buttons) foot.append(button(text, fn, cls));
      card.append(el('h2', '', title), body, foot);
      sheetEl.append(card);
      sheetEl.hidden = false;
      const m = foot.querySelector('.main') || foot.querySelector('button');
      if (m) m.focus({ preventScroll: true });
    }
    function closeSheet() { sheetEl.hidden = true; sheetEl.textContent = ''; focus(); }
    function options() {
      kbd.commit();
      const low = root.clientHeight < 480 && root.clientWidth >= 620;
      sheet(t('Terminal'), (b) => {
        const row = (text, on, fn) => { const x = button(text, () => { closeSheet(); fn(); }, 'wide'); x.setAttribute('aria-pressed', String(on)); b.append(x); };
        row(t('Light background'), light, () => { light = !light; store.set('light', light ? '1' : '0'); look(); });
        if (low) row(t('Keyboard at the side'), side, () => { side = !side; store.set('side', side ? '1' : '0'); fit(); });
        else row(t('Keyboard in the lower half'), half, () => { half = !half; hideKbd = false; kbd.refresh(); fit(); });
        b.append(el('p', 'weak', keeps ? t('“Screen” leaves the terminal running. It is there again the next time.')
          : t('Without tmux on the computer, the terminal ends when you leave it or the connection is lost.')));
      }, [[t('Close'), closeSheet, '']]);
    }

    // ---- The bar and the keyboard ----
    const tool = (text, fn, name) => { const b = button(text, () => { fn(); }, '', name); b.addEventListener('pointerdown', (e) => e.preventDefault()); return b; };
    bar.append(tool('\u2039 ' + t('Screen'), close, t('Back to the screen')), el('span', 'fill'), tool('A\u2212', () => setFont(fontSize - 1), t('Smaller text')),
      tool('A+', () => setFont(fontSize + 1), t('Larger text')), tool(t('Paste'), paste), tool('\u2922', () => setRoomy(true), t('Hide this bar')), tool('\u2026', options, t('More')));
    async function convert(r, split) {
      const stop = new AbortController();
      const timer = setTimeout(() => stop.abort(), CONVERT_MS);
      try {
        for (;;) {
          const res = await fetch('/api/conv', { method: 'POST', credentials: 'same-origin', signal: stop.signal,
            headers: window.Y2Session.headers({ 'Content-Type': 'application/json' }), body: JSON.stringify(split ? { r, s: split } : { r }) });
          if (res.ok) return await res.json();
          if (stop.signal.aborted || (res.status !== 503 && res.status !== 429)) return null;
          await new Promise((next) => setTimeout(next, 300)); // the dictionary is being loaded, or too many questions
        }
      } catch (_) {
        return null; // the reading and its katakana are still offered
      } finally {
        clearTimeout(timer);
      }
    }
    const kbd = window.Y2TermKeys.createKeyboard({
      el: pad, strip, guide, send: type, app: () => term.modes.applicationCursorKeysMode, compose, convert, canConvert: () => opts.canConvert(), onSize: fit,
      tools(s, st) {
        const add = (text, fn, name) => { const b = tool(text, fn, name); b.tabIndex = -1; s.append(b); };
        if (hideKbd) { add('\u2328 ' + t('Keyboard'), () => setKbd(true)); return; }
        if (st.ja) add(st.flick ? 'ABC' : '12', () => st.setFlick(!st.flick), st.flick ? t('QWERTY keys') : t('12-key layout'));
        s.append(el('span', 'fill'));
        add('\u2328\u2193', () => setKbd(false), t('Hide the keyboard'));
      },
    });

    const onResize = () => { kbd.refresh(); fit(); };
    window.addEventListener('resize', onResize);
    const watch = new ResizeObserver(fit);
    watch.observe(view);
    look();
    fit();
    begin();
    // drop: what is being composed on its keyboard is not sent any more.
    // ends: whether what runs in it ends when the page goes away
    return { connected, interrupted, dropped, lost, close, drop: () => kbd.reset(), ends: () => state === 'open' && !keeps };
  }

  const api = { open, reason, cleanPaste, turns, chunks, kindOf, wheel };
  if (node) module.exports = api;
  else root.Y2Terminal = api;
})(typeof window !== 'undefined' ? window : this);
