// 「キー入力として送る」欄（ロック画面のパスワードなど。2026-12-15 決定）。
//
// 入力した文字を 1 文字ずつ、ホストのキー配列に合わせたキー入力（KeyboardEvent.code と、必要なら Shift）に変換して
// KEY として送る。確定文字列（TEXT：IBus・クリップボード）の経路は一切通さない。
// - 入力欄は伏せ字（type=password）。送信の直後に（入力できない文字で送らなかったときも）消去する
// - ホストのキー配列で入力できない文字が 1 つでもあれば、何も送らずにその旨を表示する（どの文字かは表示しない）
// - 内容はログに出さない（console・画面の表示・ゲートウェイへの src のいずれにも載せない）。src は経路の名前
//   'keyfield.start'（1 回の送信の最初のキー）と 'keyfield' だけで、ゲートウェイは送信の回数だけを監査ログに残す。
//   文字数とキーの件数は残さない（パスワードの長さを残さないため。2026-12-18）
//
// 注意：ホスト側で CapsLock が有効だと、英字の大文字と小文字が入れ替わる（ロックの状態はクライアントから分からない）。
// ブラウザから <script> で読み込むと window.Y2KeyInput、Node から require すると module.exports になる（単体テスト用）。
(function (root) {
  'use strict';

  // ホストのキー配列ごとの、英字・数字以外の文字の対応（[code, Shift が要るか]）。
  // jp：日本語配列（xkb の jp、jp(common) と jp(106)。/usr/share/X11/xkb/symbols/jp）。
  //   code は物理的な位置（US 配列の名前）。¥ キー（AE13）＝ IntlYen、ろ キー（AB11）＝ IntlRo、
  //   ] キー（AC12、evdev の BKSL）＝ Backslash。~ は Shift+0 と Shift+^ の両方にあるが、OADG109A（Shift+0 が空）
  //   でも入力できる Shift+^ を使う。\ は ろ と ¥ の両方にあるが ろ を使う
  // us：US 配列（xkb の us）
  const SYMBOLS = {
    jp: {
      ' ': ['Space', false],
      '!': ['Digit1', true], '"': ['Digit2', true], '#': ['Digit3', true], '$': ['Digit4', true],
      '%': ['Digit5', true], '&': ['Digit6', true], "'": ['Digit7', true], '(': ['Digit8', true],
      ')': ['Digit9', true],
      '-': ['Minus', false], '=': ['Minus', true], '^': ['Equal', false], '~': ['Equal', true],
      '|': ['IntlYen', true],
      '@': ['BracketLeft', false], '`': ['BracketLeft', true],
      '[': ['BracketRight', false], '{': ['BracketRight', true],
      ';': ['Semicolon', false], '+': ['Semicolon', true],
      ':': ['Quote', false], '*': ['Quote', true],
      ']': ['Backslash', false], '}': ['Backslash', true],
      ',': ['Comma', false], '<': ['Comma', true], '.': ['Period', false], '>': ['Period', true],
      '/': ['Slash', false], '?': ['Slash', true],
      '\\': ['IntlRo', false], '_': ['IntlRo', true],
    },
    us: {
      ' ': ['Space', false],
      '!': ['Digit1', true], '@': ['Digit2', true], '#': ['Digit3', true], '$': ['Digit4', true],
      '%': ['Digit5', true], '^': ['Digit6', true], '&': ['Digit7', true], '*': ['Digit8', true],
      '(': ['Digit9', true], ')': ['Digit0', true],
      '-': ['Minus', false], '_': ['Minus', true], '=': ['Equal', false], '+': ['Equal', true],
      '[': ['BracketLeft', false], '{': ['BracketLeft', true], ']': ['BracketRight', false], '}': ['BracketRight', true],
      '\\': ['Backslash', false], '|': ['Backslash', true],
      ';': ['Semicolon', false], ':': ['Semicolon', true], "'": ['Quote', false], '"': ['Quote', true],
      '`': ['Backquote', false], '~': ['Backquote', true],
      ',': ['Comma', false], '<': ['Comma', true], '.': ['Period', false], '>': ['Period', true],
      '/': ['Slash', false], '?': ['Slash', true],
    },
  };
  // ホストのキー配列。既定は us。ゲートウェイの -host-layout（設定ファイルの host-layout）を、ログインの後に
  // /api/session の host_layout で受け取り、setHostLayout で変える（web/app.js）
  let HOST_LAYOUT = 'us';
  function setHostLayout(layout) {
    if (!SYMBOLS[layout]) throw new Error('未知のキー配列: ' + layout);
    HOST_LAYOUT = layout;
  }
  function hostLayout() { return HOST_LAYOUT; }
  const MAX_CHARS = 128;
  // KEY の間隔（ミリ秒）。ゲートウェイの入力のレート制限（押下は毎秒 100、超えた分は黙って捨てる）を
  // 超えないようにする。1 文字は最大 4 イベント（Shift の押下・キーの押下・解放・Shift の解放）
  const INTERVAL_MS = 15;

  // charToKey は 1 文字を { code, shift } にする。入力できない文字は null
  function charToKey(ch, layout) {
    const sym = SYMBOLS[layout];
    if (!sym) throw new Error('未知のキー配列: ' + layout);
    if (/^[a-z]$/.test(ch)) return { code: 'Key' + ch.toUpperCase(), shift: false };
    if (/^[A-Z]$/.test(ch)) return { code: 'Key' + ch, shift: true };
    if (/^[0-9]$/.test(ch)) return { code: 'Digit' + ch, shift: false };
    const k = Object.prototype.hasOwnProperty.call(sym, ch) ? sym[ch] : null;
    return k ? { code: k[0], shift: k[1] } : null;
  }

  // toKeys は文字列を { code, shift } の列にする。入力できない文字が 1 つでもあれば
  // { ok: false, invalid: 個数 } を返す（どの文字かは返さない。表示やログに内容を出さないため）
  function toKeys(s, layout) {
    layout = layout || HOST_LAYOUT;
    const keys = [];
    let invalid = 0;
    for (const ch of s) {
      const k = charToKey(ch, layout);
      if (k) keys.push(k); else invalid++;
    }
    if (invalid) return { ok: false, invalid };
    if (keys.length > MAX_CHARS) return { ok: false, tooLong: true };
    return { ok: true, keys };
  }

  // keyEvents はキーの列を、押下・解放の順の KEY の列（{ code, down, mods }）にする。
  // Shift が要る文字は、ShiftLeft の押下 → キーの押下・解放 → ShiftLeft の解放で囲む。enter なら最後に Enter
  function keyEvents(keys, enter) {
    const out = [];
    for (const k of keys) {
      const m = k.shift ? 1 : 0;
      if (k.shift) out.push({ code: 'ShiftLeft', down: true, mods: 1 });
      out.push({ code: k.code, down: true, mods: m });
      out.push({ code: k.code, down: false, mods: m });
      if (k.shift) out.push({ code: 'ShiftLeft', down: false, mods: 0 });
    }
    if (enter) {
      out.push({ code: 'Enter', down: true, mods: 0 });
      out.push({ code: 'Enter', down: false, mods: 0 });
    }
    return out;
  }

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

  // submit は欄の内容を変換して送る（非同期。間隔を空けて送る）。欄は、変換の前に、すぐに消去する。
  // 戻り値は表示用の文言と種類（内容は含まない）。
  // field は { value } を持つもの（input 要素）。sendKey(ev) は KEY を 1 つ送り、送れたら true を返す。
  // opts.layout はホストのキー配列（既定 HOST_LAYOUT）、opts.wait は間隔の待ち（テスト用）
  async function submit(field, enter, sendKey, opts) {
    opts = opts || {};
    const layout = opts.layout;
    const wait = opts.wait || (() => sleep(INTERVAL_MS));
    const value = field.value;
    field.value = ''; // 送るかどうかによらず、すぐに消す
    if (!value) return { kind: 'warn', message: '入力が空です' };
    const r = toKeys(value, layout);
    if (!r.ok) {
      if (r.tooLong) return { kind: 'bad', message: `長すぎるため送信しませんでした（${MAX_CHARS} 文字まで）` };
      return { kind: 'bad', message: `ホストのキー配列で入力できない文字が ${r.invalid} 文字あるため、送信しませんでした` };
    }
    const evs = keyEvents(r.keys, enter);
    for (let i = 0; i < evs.length; i++) {
      if (i > 0) await wait();
      if (!sendKey(evs[i])) {
        // 途中で送れなくなった：押したままのキーが残らないよう、呼び出し側で release_all を送る
        return { kind: 'bad', message: '送信の途中で接続が切れました（入力は途中までです）', aborted: true };
      }
    }
    return { kind: 'ok', message: `${r.keys.length} 文字をキー入力として送信しました` + (enter ? '（Enter 付き）' : '') };
  }

  const api = { SYMBOLS, setHostLayout, hostLayout, MAX_CHARS, INTERVAL_MS, charToKey, toKeys, keyEvents, submit };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2KeyInput = api;
})(typeof window !== 'undefined' ? window : this);
