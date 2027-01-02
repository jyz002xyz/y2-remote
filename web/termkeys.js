// The keyboard of the terminal (web/terminal.js, docs/TERMINAL.md): five rows made for a shell, with Esc, Tab, Ctrl, Alt
// and the arrows always in the same place, and the Japanese input. window.Y2TermKeys (and module.exports for the unit
// tests). How keys are pressed, repeated and flicked is that of the keyboard of the screen (softkeys.js createKeyPad and
// createMods, flick.js, romaji.js); what is different is that a key becomes the bytes of a terminal, not a key of the
// host.
(function (root) {
  'use strict';
  const node = typeof module !== 'undefined' && module.exports;
  const S = node ? require('./softkeys.js') : root.Y2SoftKeys;
  const F = node ? require('./flick.js') : root.Y2Flick;
  const R = node ? require('./romaji.js') : root.Y2Romaji;
  const t = (s, p) => (root.Y2I18n ? root.Y2I18n.t(s, p) : s);

  const CSI = '\x1b[';
  const HOLD_MS = 350; // holding the space bar this long turns the keyboard into a place to move the cursor on
  const SLIDE_PX = 24; // a page key slid this far types the key it is lifted from
  const SHIFTED = { '/': '?', '|': '\\', '-': '_', ',': '<', '.': '>' };
  const CODES = { Escape: '\x1b', Enter: '\r', Backspace: '\x7f', Space: ' ', Home: 'H', End: 'F', ArrowUp: 'A', ArrowDown: 'B',
    ArrowRight: 'C', ArrowLeft: 'D', PageUp: '5~', PageDown: '6~', Insert: '2~', Delete: '3~', F1: '11~', F2: '12~', F3: '13~', F4: '14~',
    F5: '15~', F6: '17~', F7: '18~', F8: '19~', F9: '20~', F10: '21~', F11: '23~', F12: '24~' };

  // rowsOf gives the keys of a page ('abc', 'num', 'sym', 'fn'), or of the 12-key layout. The top and the bottom row are
  // the same on every page. A key is { id, label, w, kind, ... }: kind 'key' (letter, ch or code), 'mod', 'page', 'ja',
  // 'layout', the keys of flick.js, 'kata' (writes the reading in katakana), and 'gap' (near: the key it belongs to)
  function rowsOf(page, flick) {
    const key = (id, label, w, o) => ({ id, label, w: w || 1, kind: 'key', ...o });
    const code = (c, label, w, o) => key('k-' + c, label, w, { code: c, repeat: /^(Backspace|Delete|Arrow|Enter|Tab|Page)/.test(c), ...o });
    const ch = (c, w) => key('c-' + c, c, w, { ch: c });
    const chars = (s) => [...s].map((c) => ch(c));
    const mod = (id, label, w) => ({ id: 'm-' + id, mod: id, label, w: w || 1, kind: 'mod' });
    const to = (p, label, w) => ({ id: 'p-' + p, page: p, label, w: w || 1, kind: 'page' });
    const gap = (near, w) => ({ id: 'g-' + near, near, w: w || 0.5, kind: 'gap' });
    const top = [code('Escape', 'Esc'), code('Tab', 'Tab'), mod('ctrl', 'Ctrl'), mod('alt', 'Alt'), ch('/'), ch('|'),
      code('ArrowLeft', '\u2190'), code('ArrowDown', '\u2193'), code('ArrowUp', '\u2191'), code('ArrowRight', '\u2192')];
    if (flick) { // the arrows and Esc are in the top row
      const own = { 'f-ArrowLeft': { id: 'f-kata', label: '\u30ab\u30ca', w: 1, kind: 'kata' }, 'f-ArrowRight': to('num', '123'), 'f-Escape': ch('-') };
      return [top, ...F.rows().map((r) => r.map((k) => own[k.id] || k))];
    }
    const bs = code('Backspace', '\u232B', 1.5);
    const shift = mod('shift', '\u21E7', 1.5);
    let rows;
    if (page === 'num') rows = [chars('1234567890'), chars('-/:;()$&@"'), [shift, to('sym', '#+='), ...chars('~|_\'*!'), bs]];
    else if (page === 'sym') rows = [chars('[]{}#%^*+='), chars('<>\\`~|&$_"'), [shift, to('num', '123'), ...chars('?!;:\'@'), bs]];
    else if (page === 'fn') {
      const f = [];
      for (let i = 1; i <= 12; i++) f.push(code('F' + i, 'F' + i));
      rows = [f.slice(0, 10), [...f.slice(10), code('Home', 'Home'), code('End', 'End'), code('PageUp', 'PgUp'), code('PageDown', 'PgDn'),
        code('Insert', 'Ins'), code('Delete', 'Del'), ...chars('~`')], [shift, ...chars('[]{}<>\\'), bs]];
    } else {
      const l = (s) => [...s].map((c) => key('k-' + c, c, 1, { letter: c }));
      rows = [l('qwertyuiop'), [gap('k-a'), ...l('asdfghjkl'), gap('k-l')], [shift, ...l('zxcvbnm'), bs]];
    }
    const all = [top, ...rows, [page === 'num' || page === 'sym' ? to('abc', 'ABC') : to('num', '123'), page === 'fn' ? to('abc', 'ABC') : to('fn', 'Fn'),
      { id: 'ja', label: '\u3042', w: 1, kind: 'ja' }, ch(','), code('Space', '', 2.5), ch('.'), ch('-'), code('Enter', '\u23CE', 1.5)]];
    const seen = new Set(); // a character may be there twice (the top row, and with its likes)
    for (const k of [...all[0], ...all[4], ...rows.flat()]) { while (seen.has(k.id)) k.id += '+'; seen.add(k.id); }
    return all;
  }

  // bytesOf gives what a key sends to the terminal, with the modifiers m ({ ctrl, alt, shift }). app: the program asked
  // for the other form of the cursor keys (DECCKM)
  function bytesOf(k, m, app) {
    const alt = (s) => (m.alt ? '\x1b' + s : s);
    if (k.letter || k.ch) {
      let c = k.letter ? (m.shift ? k.letter.toUpperCase() : k.letter) : (m.shift && SHIFTED[k.ch]) || k.ch;
      if (m.ctrl) {
        const n = c.toUpperCase().charCodeAt(0);
        if (n >= 64 && n < 96) c = String.fromCharCode(n & 31);
        else if (c === '/' || c === '-') c = '\x1f';
        else if (c === '?') c = '\x7f';
      }
      return alt(c);
    }
    if (k.code === 'Tab') return m.shift ? CSI + 'Z' : '\t';
    const v = CODES[k.code];
    if (!v) return '';
    if (/^(Escape|Enter|Backspace|Space)$/.test(k.code)) return m.ctrl && k.code === 'Space' ? '\0' : alt(v);
    const n = 1 + (m.shift ? 1 : 0) + (m.alt ? 2 : 0) + (m.ctrl ? 4 : 0);
    if (v.endsWith('~')) return CSI + (n > 1 ? v.replace('~', `;${n}~`) : v);
    return n > 1 ? `${CSI}1;${n}${v}` : (app ? '\x1bO' : CSI) + v;
  }

  // createTracker turns the movement of a finger into arrow keys: 12 px across or 26 px up and down for one. Only the
  // larger of the two directions counts: in a shell, up and down bring back other commands
  const STEP_X = 12, STEP_Y = 26, MOST = 8;
  function createTracker(arrow) {
    let x = 0, y = 0, ax = 0, ay = 0;
    return {
      start(px, py) { x = px; y = py; ax = ay = 0; },
      move(px, py) {
        const dx = px - x, dy = py - y;
        x = px; y = py;
        if (Math.abs(dx) >= Math.abs(dy)) { ax += dx; ay *= 0.5; } else { ay += dy; ax *= 0.5; }
        let n = 0;
        for (; Math.abs(ax) >= STEP_X && n < MOST; n++) { arrow(ax > 0 ? 'ArrowRight' : 'ArrowLeft'); ax -= Math.sign(ax) * STEP_X; }
        for (; Math.abs(ay) >= STEP_Y && n < MOST; n++) { arrow(ay > 0 ? 'ArrowDown' : 'ArrowUp'); ay -= Math.sign(ay) * STEP_Y; }
      },
    };
  }

  const katakana = (s) => s.replace(/[\u3041-\u3096]/g, (c) => String.fromCharCode(c.charCodeAt(0) + 0x60));

  // createJapanese is the Japanese input of the terminal. Unlike the keyboard of the screen, the text is shown at the
  // cursor of the terminal while it is composed, and Enter without a chosen candidate sends the reading as it is.
  // Nothing is learned here: what is typed in a terminal is often a command or a name.
  // opts: { convert(reading, split) -> Promise of the answer of POST /api/conv, or null when it cannot be had,
  //         send(text), changed() }
  function createJapanese(opts) {
    const comp = R.createComposer();
    let sel = -1;        // the chosen candidate; -1: none, the reading is shown
    let head = 0;        // the end of the first phrase, when it was moved with the arrows (0: as the gateway says)
    let got = null;      // { r, head, list } the answer of the gateway
    let asked = '';      // what the last question was about
    let seq = 0, wanted = null; // wanted: what to do when the candidates are there
    const len = (s) => [...s].length;
    const reading = () => comp.reading();
    // the candidates: those of the gateway, and the reading in hiragana and katakana, which are there at once
    function list() {
      const r = reading();
      if (!r) return [];
      const n = head || len(r), part = [...r].slice(0, n).join('');
      const out = got && got.r === r && got.head === head ? got.list.slice() : [];
      for (const c of [part, katakana(part)]) if (!out.some((o) => o.t === c && o.n === n)) out.push({ t: c, n });
      return out;
    }
    // valid leaves out what is no candidate for a reading of n characters, and what could act as a key
    const valid = (list, n) => (Array.isArray(list) ? list : []).filter((c) => c && typeof c.t === 'string' && c.t && c.t.length <= 256 &&
      !/[\u0000-\u001f\u007f-\u009f]/.test(c.t) && Number.isInteger(c.n) && c.n >= 1 && c.n <= n).map((c) => ({ t: c.t, n: c.n }));
    const ready = () => !!got && got.r === reading() && got.head === head;
    function ask(tries = 5) {
      const r = reading(), h = head;
      if (!r || ready() || asked === h + r) return;
      asked = h + r;
      const id = ++seq;
      opts.convert(r, h).then((j) => {
        if (id !== seq || reading() !== r || head !== h) return;
        asked = '';
        if (j) got = { r, head: h, list: valid(j.c, len(r)) }; // without an answer, the next key asks again
        const w = wanted;
        wanted = null;
        if (w) w();
        opts.changed();
        // Loading the dictionary can take longer than convert waits. What was asked for went on without the candidates;
        // they still come if nothing has changed. Not once one is chosen: it would become another one
        if (!j && tries > 1) setTimeout(() => { if (id === seq && reading() === r && head === h && sel < 0) ask(tries - 1); }, opts.retryMs || 1000);
      });
    }
    function clear() { comp.reset(''); sel = -1; head = 0; got = null; wanted = null; asked = ''; seq++; }
    // edited: the reading is another one now
    function edited() { sel = -1; head = 0; wanted = null; ask(); opts.changed(); }
    // when does f as soon as the candidates are there, after what already waits for them (Space and Enter pressed quickly)
    const when = (f) => {
      if (ready()) { f(); return; }
      const w = wanted;
      wanted = w ? () => { w(); f(); } : f;
      ask();
    };
    function commit() {
      if (comp.empty()) return;
      comp.flush();
      const r = reading();
      const c = sel >= 0 ? list()[sel] : null;
      const text = c ? c.t : r, rest = c ? [...r].slice(c.n).join('') : '';
      clear();
      if (rest) { comp.reset(rest); when(() => { sel = 0; }); }
      opts.send(text);
      opts.changed();
    }
    // commitAll: the chosen candidate, and the rest of the reading as it is
    function commitAll() { while (!comp.empty()) commit(); }
    function choose(d) {
      comp.flush();
      when(() => { const n = list().length; sel = sel < 0 && d > 0 ? 0 : (sel + d + n) % n; });
      opts.changed();
    }
    return {
      composing: () => !comp.empty(),
      reading,
      list,
      selected: () => sel,
      commit,
      commitAll,
      cancel() { clear(); opts.changed(); },
      pick(i) { if (list()[i]) { sel = i; commit(); } },
      // parts: what is shown at the cursor, [{ t, on }]
      parts() {
        const r = reading();
        if (!r) return null;
        const c = sel >= 0 ? list()[sel] : null;
        if (!c) return [{ t: r, on: false }];
        return [{ t: c.t, on: true }, { t: [...r].slice(c.n).join(''), on: false }].filter((p) => p.t);
      },
      split() { const c = sel >= 0 ? list()[sel] : null, n = c ? c.n : head; return n < len(reading()) ? n : 0; },
      type(c) { if (sel >= 0) commit(); comp.input(c); edited(); },
      put(c) { if (sel >= 0) commit(); comp.put(c); edited(); },
      change() { if (sel < 0 && comp.changeLast(F.cycle)) edited(); },
      kata() { comp.flush(); const n = len(reading()), k = katakana(reading()); sel = list().findIndex((c) => c.t === k && c.n === n); opts.changed(); },
      // key: a key without a character while something is composed; true: it was for the composition
      key(code) {
        if (comp.empty()) return false;
        switch (code) {
          case 'Space': case 'ArrowDown': case 'Tab': choose(1); return true;
          case 'ArrowUp': choose(-1); return true;
          case 'Enter': if (wanted) when(commit); else commit(); return true;
          case 'Backspace': if (sel >= 0) { sel = -1; head = 0; ask(); } else { comp.back(); edited(); } opts.changed(); return true;
          case 'Escape': if (sel >= 0) { sel = -1; head = 0; ask(); } else clear(); opts.changed(); return true;
          case 'ArrowLeft': case 'ArrowRight': {
            comp.flush();
            const all = len(reading()), c = sel >= 0 ? list()[sel] : null;
            const to = Math.max(1, Math.min(all, (c ? c.n : head || all) + (code === 'ArrowLeft' ? -1 : 1)));
            head = to === all ? 0 : to;
            sel = -1;
            when(() => { sel = 0; });
            opts.changed();
            return true;
          }
          default: return true;
        }
      },
    };
  }

  // createKeyboard draws the keyboard into opts.el and handles its touches.
  // opts: { el, strip, guide, send(data), app() (DECCKM), compose(parts or null), convert, canConvert(), onSize(), tools(strip, state) }
  function createKeyboard(opts) {
    const { el, strip, guide } = opts;
    const doc = el.ownerDocument;
    // What is decided by the time between touches goes by when the finger touched, not by when a busy page got to it
    // (as in app.js, padNow)
    const clock = () => performance.now();
    let touchAt = null;
    const now = () => touchAt ?? clock();
    const timed = (fn) => (e) => {
      const t = clock();
      touchAt = e.timeStamp > t - 10000 && e.timeStamp < t ? e.timeStamp : t; // (not from another clock)
      try { fn(e); } finally { touchAt = null; }
    };
    const mods = S.createMods([{ id: 'ctrl', code: 'ControlLeft' }, { id: 'alt', code: 'AltLeft' }, { id: 'shift', code: 'ShiftLeft' }], now);
    // Modifiers with a finger on them: they count for the keys typed meanwhile, as on a real keyboard, and then not for
    // the next one. id -> whether a key was typed
    const fingers = new Map();
    let spent = null; // the modifier that was lifted last, if it was used that way
    const on = (m) => mods.state(m) !== 'off' || fingers.has(m);
    let page = 'abc', ja = false, flick = false, buttons = new Map(), high = 5;
    let first = 0;    // the first candidate in view
    let slide = null; // where a page key was touched: { from, x, y }
    let held = null;  // the space bar held: { id, x, y, timer, on }
    const jp = createJapanese({ convert: opts.convert, send: opts.send, changed: update });
    const track = createTracker((code) => { if (!jp.key(code)) press({ kind: 'key', code }); });

    function render() {
      const f = ja && flick && page === 'abc';
      const rows = rowsOf(page, f);
      high = rows.length;
      buttons = new Map();
      el.textContent = '';
      el.classList.toggle('flick', f);
      rows.forEach((row, i) => {
        const r = doc.createElement('div');
        r.className = 'row';
        const sum = row.reduce((a, k) => a + k.w, 0);
        for (const k of row) {
          const b = doc.createElement(k.kind === 'gap' ? 'span' : 'button');
          b.className = k.kind + (k.letter || k.ch || k.kind === 'kana' ? '' : ' small') + (i === 0 ? ' fixed' : '');
          b.style.flexBasis = (k.w / sum) * 100 + '%';
          b._key = k;
          if (k.kind !== 'gap') {
            b.type = 'button';
            b.tabIndex = -1;
            b.textContent = k.label;
            buttons.set(k.id, b);
          }
          r.appendChild(b);
        }
        el.appendChild(r);
      });
      show();
    }
    const NAMES = { Backspace: () => t('Backspace'), Enter: () => t('Enter'), Space: () => t('Space'), ArrowLeft: () => t('Left'), ArrowRight: () => t('Right'),
      ArrowUp: () => t('Up'), ArrowDown: () => t('Down') };
    function show() {
      for (const b of buttons.values()) {
        const k = b._key;
        if (k.kind === 'mod') { b.dataset.state = mods.state(k.mod); b.setAttribute('aria-pressed', String(on(k.mod))); if (k.mod === 'shift') b.setAttribute('aria-label', 'Shift'); }
        if (k.kind === 'ja') { b.classList.toggle('on', ja); b.textContent = ja ? '\u3042' : 'A'; b.setAttribute('aria-pressed', String(ja)); b.setAttribute('aria-label', t('Japanese input')); }
        if (NAMES[k.code]) b.setAttribute('aria-label', NAMES[k.code]());
        if (k.letter) b.textContent = on('shift') ? k.letter.toUpperCase() : k.letter;
        if (k.ch && SHIFTED[k.ch]) b.textContent = on('shift') ? SHIFTED[k.ch] : k.ch;
      }
    }

    function showStrip() {
      strip.textContent = '';
      const composing = jp.composing();
      strip.classList.toggle('composing', composing);
      if (!composing) { first = 0; opts.tools(strip, { ja, flick, setFlick }); return; }
      const read = doc.createElement('span');
      read.className = 'read';
      read.textContent = R.readingView(jp.reading(), jp.split());
      const box = doc.createElement('div');
      box.className = 'cands';
      const n = [...jp.reading()].length, sel = jp.selected();
      jp.list().forEach((c, i) => {
        const b = doc.createElement('button');
        b.type = 'button';
        b.tabIndex = -1;
        b.textContent = c.t;
        b.className = (i === sel ? 'sel' : '') + (c.n < n ? ' part' : '');
        b.addEventListener('click', () => jp.pick(i));
        box.appendChild(b);
      });
      strip.append(read, box);
      const s = box.children[sel];
      first = s ? Math.max(0, s.offsetLeft - box.offsetLeft - 40) : 0;
      box.scrollLeft = first;
    }
    function update() { showStrip(); opts.compose(jp.parts()); }

    // the Japanese input: true when it took the key
    function jaKey(k, dir) {
      if (!ja) return false;
      if (k.kind === 'kana') { const c = F.charOf(k.kana, dir || 'c'); if (c) jp.put(c); return true; }
      if (k.kind === 'kmod') { jp.change(); return true; }
      if (k.kind === 'kata') { if (jp.composing()) jp.kata(); return true; }
      if (k.kind !== 'key' || on('ctrl') || on('alt')) return false;
      const c = k.letter || k.ch;
      if (!c) return jp.key(k.code);
      if (!jp.composing()) {
        if (!k.letter && !'-,.'.includes(c)) return false; // digits and symbols as they are
        if (on('shift')) return false; // capitals too
      }
      jp.type(c);
      return true;
    }
    function press(k) {
      jp.commitAll(); // something else follows the text
      const s = bytesOf(k, { ctrl: on('ctrl'), alt: on('alt'), shift: on('shift') }, opts.app());
      mods.dropOnce();
      for (const m of fingers.keys()) fingers.set(m, true);
      show();
      if (s) opts.send(s);
    }
    function type(k, dir) {
      if (!jaKey(k, dir)) { press(k); return; }
      if (mods.state('shift') === 'once') { mods.dropOnce(); show(); }
    }
    function setPage(p) { if (page !== p) { page = p; render(); } }
    function changed() { jp.commitAll(); page = 'abc'; render(); update(); opts.onSize(); }
    function setFlick(v) { flick = v; changed(); }
    function setJa(v) { ja = v && opts.canConvert(); changed(); }

    function showGuide(k, dir) {
      const b = buttons.get(k.id);
      if (!b) return;
      const r = b.getBoundingClientRect(), s = Math.max(36, Math.min(54, r.height)), v = doc.defaultView;
      const cx = Math.min(Math.max(r.left + r.width / 2, 1.5 * s), v.innerWidth - 1.5 * s);
      const cy = Math.min(Math.max(r.top + r.height / 2, 1.5 * s), v.innerHeight - 1.5 * s);
      guide.style.setProperty('--cell', s + 'px');
      guide.style.left = cx - 1.5 * s + 'px';
      guide.style.top = cy - 1.5 * s + 'px';
      guide.textContent = '';
      F.DIRS.forEach((d, i) => {
        if (!k.chars[i]) return;
        const c = doc.createElement('span');
        c.dataset.dir = d;
        c.textContent = k.chars[i];
        c.className = d === dir ? 'on' : '';
        guide.appendChild(c);
      });
      guide.hidden = false;
    }

    // A slide on the keys moves the cursor, as on the keyboard of the screen it moves the pointer. Not where slides are
    // flicks: there, and everywhere else too, the held space bar does
    const pad = S.createKeyPad({
      now, clock,
      dirOf: (dx, dy) => F.dir(dx, dy),
      face: () => (ja && flick && page === 'abc' ? 'apart' : 'slide'),
      emit(a) {
        const k = a.key;
        switch (a.t) {
          case 'press': {
            const b = buttons.get(k.id);
            if (b) b.classList.toggle('down', a.on);
            if (k.kind === 'mod') {
              spent = !a.on && fingers.get(k.mod) ? k.mod : null;
              if (a.on) fingers.set(k.mod, false); else fingers.delete(k.mod);
            }
            if (k.flick) { if (a.on) showGuide(k, 'c'); else guide.hidden = true; }
            // A page key changes the page where it is touched. Slid on to another key, it types that one and goes back
            if (k.kind === 'page' && a.on) { slide = { from: page, x: a.x, y: a.y }; setPage(k.page); }
            break;
          }
          case 'flick': showGuide(k, a.dir); break;
          case 'cancel': slide = null; break;
          case 'gesture': if (a.slid) steer(a.ids[0]); break;
          case 'repeat': case 'key':
            if (k.kind === 'page') {
              const s = slide;
              slide = null;
              if (!s || Math.hypot(a.x - s.x, a.y - s.y) < SLIDE_PX) break;
              const at = keyAt(a.x, a.y);
              if (at && (at.letter || at.ch)) { type(at); setPage(s.from); }
            } else if (k.kind === 'mod') { if (spent !== k.mod) mods.tap(k.mod); spent = null; show(); }
            else if (k.kind === 'ja') setJa(!ja);
            else if (k.kind === 'layout') setFlick(!flick);
            else type(k, a.dir);
            break;
        }
      },
    });
    function keyAt(x, y) {
      const e = doc.elementFromPoint(x, y);
      const b = e && e.closest('button, .gap');
      if (!b || !el.contains(b)) return null;
      return b._key.near ? (buttons.get(b._key.near) || {})._key : b._key;
    }
    // between two keys, the nearest one counts
    function near(x, y) {
      const hit = keyAt(x, y);
      if (hit) return hit;
      let best = null, d = 14;
      for (const b of buttons.values()) {
        const r = b.getBoundingClientRect();
        const n = Math.hypot(Math.max(r.left - x, 0, x - r.right), Math.max(r.top - y, 0, y - r.bottom));
        if (n < d) { d = n; best = b._key; }
      }
      return best;
    }
    function drop() { if (!held) return; clearTimeout(held.timer); held = null; el.classList.remove('track'); }
    const mine = (e) => held && held.id === e.pointerId;
    // steer: from now on this finger moves the cursor
    let last = null; // where the finger that moved last is
    function steer(id) {
      drop();
      held = { id, x: last.x, y: last.y, on: true };
      track.start(last.x, last.y);
      el.dataset.hint = t('Slide to move the cursor');
      el.classList.add('track');
    }
    el.addEventListener('pointerdown', timed((e) => {
      e.preventDefault(); // the focus stays where it is
      try { el.setPointerCapture(e.pointerId); } catch (_) { /* works without */ }
      if (held && held.on) return; // other fingers do not type meanwhile
      const k = near(e.clientX, e.clientY);
      pad.down(e.pointerId, k, e.clientX, e.clientY, e.pointerType === 'mouse');
      drop();
      if (!k || k.code !== 'Space') return;
      const h = held = { id: e.pointerId, x: e.clientX, y: e.clientY, on: false };
      S.pressTimer((timer) => { h.timer = timer; }, () => {
        pad.cancel(h.id);
        last = h;
        steer(h.id);
        if (navigator.vibrate) navigator.vibrate(10);
      }, clock, HOLD_MS);
    }));
    el.addEventListener('pointermove', timed((e) => {
      if (mine(e)) { if (held.on) { track.move(e.clientX, e.clientY); return; } held.x = e.clientX; held.y = e.clientY; }
      last = { x: e.clientX, y: e.clientY };
      pad.move(e.pointerId, e.clientX, e.clientY);
    }));
    el.addEventListener('pointerup', timed((e) => { if (mine(e)) drop(); pad.up(e.pointerId, e.clientX, e.clientY); }));
    el.addEventListener('pointercancel', (e) => { if (mine(e)) drop(); pad.cancel(e.pointerId); slide = null; });
    // (after pointerup there is nothing left to cancel) Otherwise a key whose finger is lifted elsewhere would repeat for ever
    el.addEventListener('lostpointercapture', (e) => { if (mine(e)) drop(); pad.cancel(e.pointerId); });
    el.addEventListener('touchstart', (e) => e.preventDefault(), { passive: false });

    render();
    showStrip();
    return { rows: () => high, refresh: showStrip, commit: jp.commitAll, setJa,
      // reset: nothing is left of what was being typed (the terminal ended or was closed)
      reset() { drop(); pad.reset(); jp.cancel(); mods.clear(); page = 'abc'; render(); } };
  }

  const api = { rowsOf, bytesOf, createTracker, createJapanese, createKeyboard, HOLD_MS };
  if (node) module.exports = api;
  else root.Y2TermKeys = api;
})(typeof window !== 'undefined' ? window : this);
