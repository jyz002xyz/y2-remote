// The "send as keystrokes" field (for lock-screen passwords and the like; decided 2026-12-15).
//
// Each typed character is converted into a keystroke on the host's keyboard layout (KeyboardEvent.code plus Shift when
// needed) and sent as KEY. The committed-text path (TEXT: IBus or clipboard) is never used.
// - The field is masked (type=password). It is cleared right after sending (also when nothing was sent because of a
//   character that cannot be typed)
// - If even one character cannot be typed on the host's layout, nothing is sent and a message says so (without saying
//   which character)
// - The content is never logged (not in the console, not on screen, not in the src sent to the gateway). src is only the
//   path name: 'keyfield.start' (the first key of one submission) and 'keyfield'; the gateway records only the number of
//   submissions in the audit log. The number of characters and keys is not recorded (so the password length is not
//   recorded; 2026-12-18)
//
// Note: if CapsLock is on at the host, upper and lower case letters are swapped (the client cannot see the lock state).
// Loaded with <script> it defines window.Y2KeyInput; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';

  // Messages for the status line: translated when shown (Y2I18n.msg); format gives the English text (unit tests)
  const msg = (key, vars) => ({ key, vars: vars || null });
  const format = (m) => m.key.replace(/\{([a-zA-Z0-9_]+)\}/g, (s, k) => (m.vars && k in m.vars ? String(m.vars[k]) : s));
  const result = (kind, m, extra) => ({ kind, text: m, message: format(m), ...extra });

  // Characters other than letters and digits, per host keyboard layout ([code, whether Shift is needed]).
  // The table lives in ipc/keychars/keychars.json and is shared with the helpers' secure input; web/keychars.js is
  // generated from it (loaded before this file by index.html; required here in Node)
  const KC = (typeof module !== 'undefined' && module.exports) ? require('./keychars.js') : root.Y2KeyChars;
  if (!KC || !KC.SYMBOLS) throw new Error('keychars.js must be loaded before keyinput.js');
  const SYMBOLS = KC.SYMBOLS;
  // The host's keyboard layout. Default us. After login, the gateway's -host-layout (host-layout in the config file)
  // arrives as host_layout in /api/session and is set with setHostLayout (web/app.js)
  let HOST_LAYOUT = 'us';
  function setHostLayout(layout) {
    if (!SYMBOLS[layout]) throw new Error('unknown keyboard layout: ' + layout);
    HOST_LAYOUT = layout;
  }
  function hostLayout() { return HOST_LAYOUT; }
  const MAX_CHARS = 128;
  // Interval between KEYs (milliseconds), to stay under the gateway's input rate limit (100 key presses per second;
  // the excess is silently dropped). One character is at most 4 events (Shift down, key down, key up, Shift up)
  const INTERVAL_MS = 15;

  // The helper's platform ('macos', 'windows', 'linux-...'), set with setHostPlatform (web/app.js)
  let HOST_PLATFORM = '';
  function setHostPlatform(platform) { HOST_PLATFORM = platform; }

  // charToKey turns one character into { code, shift } (and alt: true when Option is needed); null when it cannot be
  // typed. The table is that of Windows and Linux. A Mac's JIS keyboard differs in one key: Ro types "_" with and
  // without Shift, and the backslash is Option and the Yen key
  function charToKey(ch, layout) {
    const sym = SYMBOLS[layout];
    if (!sym) throw new Error('unknown keyboard layout: ' + layout);
    if (ch === '\\' && layout === 'jp' && HOST_PLATFORM === 'macos') return { code: 'IntlYen', shift: false, alt: true };
    if (/^[a-z]$/.test(ch)) return { code: 'Key' + ch.toUpperCase(), shift: false };
    if (/^[A-Z]$/.test(ch)) return { code: 'Key' + ch, shift: true };
    if (/^[0-9]$/.test(ch)) return { code: 'Digit' + ch, shift: false };
    const k = Object.prototype.hasOwnProperty.call(sym, ch) ? sym[ch] : null;
    return k ? { code: k[0], shift: k[1] } : null;
  }

  // toKeys turns a string into a list of { code, shift }. If even one character cannot be typed it returns
  // { ok: false, invalid: count } (not which characters, so that the content never reaches the screen or a log)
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

  // keyEvents turns a list of keys into KEYs in press/release order ({ code, down, mods }).
  // A character that needs Shift is wrapped in ShiftLeft down -> key down, key up -> ShiftLeft up (AltLeft for one that
  // needs Option; none needs both). enter adds Enter
  function keyEvents(keys, enter) {
    const out = [];
    for (const k of keys) {
      const m = k.alt ? 4 : k.shift ? 1 : 0;
      const mod = k.alt ? 'AltLeft' : 'ShiftLeft';
      if (m) out.push({ code: mod, down: true, mods: m });
      out.push({ code: k.code, down: true, mods: m });
      out.push({ code: k.code, down: false, mods: m });
      if (m) out.push({ code: mod, down: false, mods: 0 });
    }
    if (enter) {
      out.push({ code: 'Enter', down: true, mods: 0 });
      out.push({ code: 'Enter', down: false, mods: 0 });
    }
    return out;
  }

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

  // submit converts the field's content and sends it (asynchronously, with intervals). The field is cleared at once,
  // before the conversion. Returns { kind, text, message }: text is the status message to show (Y2I18n.msg; it never
  // contains the content), message its English text.
  // field is anything with { value } (an input element). sendKey(ev) sends one KEY and returns true when it was sent.
  // opts.layout is the host's keyboard layout (default HOST_LAYOUT), opts.wait the wait between keys (for tests)
  async function submit(field, enter, sendKey, opts) {
    opts = opts || {};
    const layout = opts.layout;
    const wait = opts.wait || (() => sleep(INTERVAL_MS));
    const value = field.value;
    field.value = ''; // clear at once, whether or not anything is sent
    if (!value) return result('warn', msg('Nothing to send (the field is empty)'));
    const r = toKeys(value, layout);
    if (!r.ok) {
      if (r.tooLong) return result('bad', msg('Not sent: too long (up to {max} characters)', { max: MAX_CHARS }));
      return result('bad', msg('Not sent: {n} characters cannot be typed with the host keyboard layout', { n: r.invalid }));
    }
    const evs = keyEvents(r.keys, enter);
    for (let i = 0; i < evs.length; i++) {
      if (i > 0) await wait();
      if (!sendKey(evs[i])) {
        // Sending stopped part way: the caller sends release_all so that no key stays pressed
        return result('bad', msg('The connection was lost while sending (only part of the input was sent)'), { aborted: true });
      }
    }
    return result('ok', enter
      ? msg('Sent {n} characters as keystrokes (plus Enter)', { n: r.keys.length })
      : msg('Sent {n} characters as keystrokes', { n: r.keys.length }));
  }

  // keyAsText decides how a keydown with a code (event.code) is sent from the remote screen (not the key input field;
  // docs/ARCHITECTURE.md "Keys or characters"). It returns the character to send as committed text, or null to send
  // the key position (KEY) as before:
  // - With Ctrl, Alt or Meta held (shortcuts), keys that do not produce one character (Enter, arrows, F keys, Shift,
  //   Dead, ...), keypad keys and the space bar: null (key position)
  // - A key that produces one character: the key position only when that position (and Shift) types the same character
  //   on the host's layout. Otherwise the character itself.
  //   This covers software keyboards (the iPhone keyboard sends "@" as Digit2 without Shift) and a physical keyboard
  //   whose layout differs from the host's; a physical keyboard with the host's layout keeps sending key positions
  function keyAsText(ev, layout) {
    layout = layout || HOST_LAYOUT;
    if (ev.ctrlKey || ev.altKey || ev.metaKey) return null;
    const key = typeof ev.key === 'string' ? ev.key : '';
    const chars = [...key];
    if (chars.length !== 1 || key.codePointAt(0) < 0x20 || key === '\u007f') return null;
    if (/^Numpad/.test(ev.code || '')) return null;
    if (key === ' ' && ev.code === 'Space') return null; // Shift+Space and the like keep their meaning as keys
    const k = charToKey(key, layout);
    if (k && !k.alt && k.code === ev.code && k.shift === !!ev.shiftKey) return null;
    return key;
  }

  // Secure input scenes (docs/SECURE-INPUT.md): the helper reports with input_scene whether input goes to the lock
  // screen or a password field, where it types committed text as keystrokes on the host's layout. sceneNotice returns
  // the quiet HUD text for a scene (null for normal and unknown values); refusedNotice the notice for
  // secure_input_refused (text that cannot be typed on the host's layout; nothing of it was typed)
  const SCENES = ['normal', 'locked', 'password', 'unknown'];
  // platform is the helper's platform: the macOS helper does not type on the lock screen (D5), so it gets its own text;
  // so does a Windows helper without secure_desktop (secureDesktop false: the user's helper, which cannot reach the
  // lock screen or a UAC prompt; the gateway hands over to the secure desktop helper while that one is connected)
  function sceneNotice(scene, platform, secureDesktop) {
    switch (scene) {
      case 'password': return msg('Password field: sent as keystrokes');
      case 'locked':
        if (platform === 'macos') return msg('Lock screen: input cannot be sent (unlock it on the Mac)');
        if (platform === 'windows' && !secureDesktop) {
          return msg('Lock screen or administrator prompt: input cannot be sent (use the Windows computer)');
        }
        return msg('Lock screen: sent as keystrokes');
      case 'unknown':
        if (platform === 'windows') { // it always knows the desktop, but not always the field
          return msg('Cannot tell password fields at the moment: use the key-input field for passwords');
        }
        return msg('Lock state unknown: use the key-input field for passwords');
      default: return null;
    }
  }
  // Whether what is typed in the key-input field must not carry over from one scene to another (decision D23). On Windows
  // "unknown" is only a field that cannot be told, on the same desktop, and its notice asks to use the key-input field
  function sceneEndsTyping(from, to, platform) {
    if (from === to) return false;
    const pair = [from, to];
    return !(platform === 'windows' && pair.includes('unknown') && !pair.includes('locked'));
  }
  function refusedNotice() {
    return msg('This field cannot take these characters (the Japanese keyboard or IME of this device may be on)');
  }

  // No picture: the WebRTC connection has been up for NO_VIDEO_MS (connectedAt, from performance.now(); 0 when not
  // connected) and not one video frame was decoded (decoded: framesDecoded, null when there is no video report yet).
  // The host's screen is probably off (Windows sends nothing until the screen shows something), or capture fails
  const NO_VIDEO_MS = 3000;
  function noVideo(connectedAt, now, decoded) {
    return connectedAt > 0 && now - connectedAt >= NO_VIDEO_MS && !(decoded > 0);
  }

  // Which "no picture" notice to show in the middle of the screen: 'stopped' at once when screen sharing was stopped on
  // the host, 'helper' when the gateway reports the helper as not connected (whether or not a picture came before: it is
  // out of date), 'locked' or 'screen' when the helper is connected and noVideo holds ('locked': the last scene reported
  // is the lock screen), null otherwise (not connected for NO_VIDEO_MS yet, or the helper's state not known yet).
  // helper: 'up', 'down' or anything else for unknown. After the helper came back on the same connection, connectedAt is
  // that time and decoded counts the frames since then. 'screen' names every possible cause: the helper did not say which.
  // told: the helper's reason (no_picture), '' for none. It is shown without waiting, and also for HELPER_BACK_MS while
  // the helper is away (helperGone: since when, 0 when it is not): after a failure the helper connects again
  const REASONS = ['permission', 'display_off', 'failed'];
  const HELPER_BACK_MS = 35000; // the gateway waits up to 30 seconds between attempts
  function noVideoNotice(connectedAt, now, decoded, helper, captureClosed, scene, told, helperGone) {
    if (captureClosed) return 'stopped';
    if (connectedAt > 0 && !(decoded > 0) && REASONS.includes(told) &&
      (helper === 'up' || (helper === 'down' && now - helperGone < HELPER_BACK_MS))) return scene === 'locked' ? 'locked' : told;
    if (!(connectedAt > 0) || now - connectedAt < NO_VIDEO_MS) return null;
    if (helper === 'down') return 'helper';
    if (helper === 'up' && noVideo(connectedAt, now, decoded)) return scene === 'locked' ? 'locked' : 'screen';
    return null;
  }

  // capture_closed (gateway): screen sharing was stopped on the host from outside. external: once (reconnecting
  // starts it again); repeated: several times in a row, so the helper stopped recreating it for a while. Returns the
  // notice, or null for an unknown reason. The client does not reconnect by itself. GNOME ends sharing when the screen is
  // locked, and the helper reports that scene only a moment after capture_closed: until then (and on a page that was
  // loaded later) the notice names both causes
  function captureClosedNotice(reason, scene) {
    switch (reason) {
      case 'external':
        if (scene === 'locked') return msg('Screen sharing ended because the computer was locked. Unlock it at the computer, then press "Reconnect"');
        return msg('Screen sharing ended on the computer: someone stopped it there, or the screen was locked. Press "Reconnect" to start it again');
      case 'repeated': return msg('Screen sharing was stopped on the host several times in a row. It will be possible to reconnect again in a few minutes.');
      default: return null;
    }
  }

  const api = {
    SYMBOLS, setHostLayout, hostLayout, setHostPlatform, MAX_CHARS, INTERVAL_MS, charToKey, toKeys, keyEvents, submit, keyAsText,
    SCENES, sceneNotice, sceneEndsTyping, refusedNotice, captureClosedNotice, NO_VIDEO_MS, HELPER_BACK_MS, noVideo, noVideoNotice,
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2KeyInput = api;
})(typeof window !== 'undefined' ? window : this);
