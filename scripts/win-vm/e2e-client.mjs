// End-to-end client for checks on a Windows test machine: headless Chrome connects to the gateway there (through an
// ssh tunnel to its loopback address), registers a test passkey with a virtual authenticator, and then takes commands
// that drive the web client: keys, committed text, clicks, screenshots. All input goes through the web client and its
// DataChannels (what is tested); nothing is injected on the host directly.
//
//   node e2e-client.mjs --url-file FILE --socket PATH [--label auto-e2e] [--chrome google-chrome]
//
// FILE holds the enrollment URL (it carries a one-time token; it is read, never printed, and the caller removes the
// file). Commands are JSON objects POSTed to http://unix:PATH:/do (curl --unix-socket PATH -d '{...}' http://x/do);
// the reply is JSON. See the ops in run() below. {"op":"quit"} removes the test passkeys with the label (through the
// /admin API of the logged-in session) and ends. Node 22 or later, no dependencies.
import { spawn } from 'node:child_process';
import { createServer } from 'node:http';
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, unlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const args = Object.fromEntries(process.argv.slice(2).reduce((a, v, i, all) => (v.startsWith('--') ? [...a, [v.slice(2), all[i + 1]]] : a), []));
if (!args['url-file'] || !args.socket) {
  console.error('usage: node e2e-client.mjs --url-file FILE --socket PATH [--label auto-e2e] [--chrome google-chrome]');
  process.exit(2);
}
const label = args.label || 'auto-e2e';
const enrollURL = readFileSync(args['url-file'], 'utf8').split(/\r?\n/).map((s) => s.trim()).find((s) => /^https?:\/\/[^ ]+\/enroll#token=[A-Za-z0-9_-]+$/.test(s));
if (!enrollURL) { console.error('the file has no enrollment URL'); process.exit(2); }
const origin = new URL(enrollURL).origin;
if (!/^http:\/\/(localhost|127\.0\.0\.1):\d+$/.test(origin)) { console.error('only a gateway on a loopback address (a tunnel) is supported'); process.exit(2); }

const MAX_SLEEP_MS = 10000; // a command's wait is capped
const sleep = (ms) => new Promise((r) => {
  const d = Number(ms);
  if (d > 0 && d <= MAX_SLEEP_MS) setTimeout(r, d);
  else setTimeout(r, d > MAX_SLEEP_MS ? MAX_SLEEP_MS : 0);
});
const log = (s) => console.log(new Date().toISOString().slice(11, 23) + ' ' + s);
const prof = mkdtempSync(join(tmpdir(), 'y2-e2e-chrome-'));
const chrome = spawn(args.chrome || 'google-chrome', [
  '--headless=new', `--user-data-dir=${prof}`, '--remote-debugging-port=0', '--no-first-run', '--no-default-browser-check',
  '--disable-extensions', '--disable-sync', '--password-store=basic', '--lang=en', '--window-size=1280,900', 'about:blank',
], { stdio: ['ignore', 'ignore', 'pipe'] });
let wsURL = null;
chrome.stderr.on('data', (d) => { const m = /DevTools listening on (ws:\/\/\S+)/.exec(String(d)); if (m) wsURL = m[1]; });

let ws, nextId = 1, session = null;
const pending = new Map();
function call(method, params = {}, sid = session) {
  const id = nextId++;
  ws.send(JSON.stringify({ id, method, params, ...(sid ? { sessionId: sid } : {}) }));
  return new Promise((res, rej) => pending.set(id, { res, rej, method }));
}
async function evaluate(expr) {
  const r = await call('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true });
  if (r.exceptionDetails) throw new Error('evaluate: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
  return r.result.value;
}
// callIn runs fn in the page with args passed as values (never spliced into the code).
async function callIn(fn, ...args) {
  const g = await call('Runtime.evaluate', { expression: 'globalThis' });
  const r = await call('Runtime.callFunctionOn', {
    objectId: g.result.objectId, functionDeclaration: fn.toString(), arguments: args.map((value) => ({ value })),
    awaitPromise: true, returnByValue: true,
  });
  if (r.exceptionDetails) throw new Error('callIn: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
  return r.result.value;
}
async function waitFor(expr, ms, what) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await evaluate(expr).catch(() => false)) return;
    await sleep(200);
  }
  throw new Error('timed out: ' + what);
}

// Key names and Windows virtual-key codes for Input.dispatchKeyEvent, by W3C code (US layout)
function keyInfo(code) {
  const named = {
    Enter: ['Enter', 13, '\r'], Tab: ['Tab', 9], Escape: ['Escape', 27], Backspace: ['Backspace', 8], Delete: ['Delete', 46],
    Space: [' ', 32, ' '], ArrowLeft: ['ArrowLeft', 37], ArrowUp: ['ArrowUp', 38], ArrowRight: ['ArrowRight', 39], ArrowDown: ['ArrowDown', 40],
    Home: ['Home', 36], End: ['End', 35], PageUp: ['PageUp', 33], PageDown: ['PageDown', 34], Insert: ['Insert', 45],
    ShiftLeft: ['Shift', 16], ControlLeft: ['Control', 17], AltLeft: ['Alt', 18], MetaLeft: ['Meta', 91],
    ShiftRight: ['Shift', 16], ControlRight: ['Control', 17], AltRight: ['Alt', 18], MetaRight: ['Meta', 92],
    Backquote: ['`', 192, '`'], Minus: ['-', 189, '-'], Equal: ['=', 187, '='], Comma: [',', 188, ','], Period: ['.', 190, '.'],
    Slash: ['/', 191, '/'], Semicolon: [';', 186, ';'], Quote: ["'", 222, "'"], BracketLeft: ['[', 219, '['], BracketRight: [']', 221, ']'],
    Backslash: ['\\', 220, '\\'], ContextMenu: ['ContextMenu', 93],
  };
  if (named[code]) return named[code];
  let m = /^Key([A-Z])$/.exec(code);
  if (m) return [m[1].toLowerCase(), m[1].charCodeAt(0), m[1].toLowerCase()];
  m = /^Digit([0-9])$/.exec(code);
  if (m) return [m[1], 48 + Number(m[1]), m[1]];
  m = /^F([0-9]{1,2})$/.exec(code);
  if (m) return [code, 111 + Number(m[1])];
  throw new Error('unknown key code ' + code);
}
// What Shift types on the US layout (KeyboardEvent.key with Shift held)
const SHIFTED = { Digit1: '!', Digit2: '@', Digit3: '#', Digit4: '$', Digit5: '%', Digit6: '^', Digit7: '&', Digit8: '*', Digit9: '(', Digit0: ')',
  Backquote: '~', Minus: '_', Equal: '+', BracketLeft: '{', BracketRight: '}', Backslash: '|', Semicolon: ':', Quote: '"', Comma: '<', Period: '>', Slash: '?' };
const MOD_BIT = { AltLeft: 1, AltRight: 1, ControlLeft: 2, ControlRight: 2, MetaLeft: 4, MetaRight: 4, ShiftLeft: 8, ShiftRight: 8 };
let held = 0;
async function keyEvent(code, down) {
  let [key, vk, text] = keyInfo(code);
  // as in a browser: a modifier's own flag is set on its keydown and already clear on its keyup
  if (MOD_BIT[code]) held = down ? held | MOD_BIT[code] : held & ~MOD_BIT[code];
  const unmodified = text;
  if (held & 8 && text) {
    text = SHIFTED[code] || text.toUpperCase();
    key = text;
  }
  const p = { type: down ? (text && !(held & 7) ? 'keyDown' : 'rawKeyDown') : 'keyUp', code, key, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk, modifiers: held };
  if (down && text && !(held & 7)) { p.text = text; p.unmodifiedText = unmodified; }
  await call('Input.dispatchKeyEvent', p);
}
async function focusSink() {
  await evaluate("document.getElementById('sink').focus(), document.activeElement && document.activeElement.id");
}

// Host pixel -> page coordinates over the video (object-fit: contain)
async function pagePoint(x, y) {
  return callIn(function (x, y) {
    const v = document.getElementById('video'); const r = v.getBoundingClientRect();
    const vw = v.videoWidth, vh = v.videoHeight; if (!vw || !vh) return null;
    const s = Math.min(r.width / vw, r.height / vh), ox = r.left + (r.width - vw * s) / 2, oy = r.top + (r.height - vh * s) / 2;
    return { x: ox + (x + 0.5) * s, y: oy + (y + 0.5) * s };
  }, Number(x), Number(y));
}
async function mouse(type, x, y, button = 'left', buttons = 0) {
  const p = await pagePoint(x, y);
  if (!p) throw new Error('no video yet');
  await call('Input.dispatchMouseEvent', { type, x: p.x, y: p.y, button: type === 'mouseMoved' ? 'none' : button, buttons, clickCount: type === 'mouseMoved' ? 0 : 1 });
}
const BTN = { left: 1, right: 2, middle: 4 };

async function status() {
  return JSON.parse(await evaluate(`JSON.stringify((() => { const t = (id) => { const e = document.getElementById(id); return e ? e.textContent.trim() : null; };
    const shown = (id) => { const e = document.getElementById(id); return !!e && !e.hidden; };
    const v = document.getElementById('video');
    return { conn: t('st-conn'), platform: t('st-platform'), size: v ? v.videoWidth + 'x' + v.videoHeight : null, frames: v && v.getVideoPlaybackQuality ? v.getVideoPlaybackQuality().totalVideoFrames : null,
      sent: t('st-sent'), lastKey: t('st-kbd'), toast: shown('toast') ? t('toast') : null,
      toastCount: shown('toast') ? (document.getElementById('toast').dataset.count || '') : null, inputBlocked: shown('input-blocked'), alert: shown('alert') ? t('alert') : null }; })())`));
}

async function run(cmd) {
  switch (cmd.op) {
    case 'status': return status();
    case 'focus': await focusSink(); return { ok: true };
    case 'key': { // press and release, with modifiers held around it: {"op":"key","code":"KeyR","mods":["MetaLeft"]}
      await focusSink();
      for (const m of cmd.mods || []) { await keyEvent(m, true); await sleep(30); }
      await keyEvent(cmd.code, true); await sleep(cmd.hold || 40); await keyEvent(cmd.code, false);
      for (const m of [...(cmd.mods || [])].reverse()) { await sleep(30); await keyEvent(m, false); }
      return { ok: true };
    }
    case 'down': await focusSink(); await keyEvent(cmd.code, true); return { ok: true };
    case 'up': await keyEvent(cmd.code, false); return { ok: true };
    case 'type': // ASCII letters, digits and spaces as keys (US positions)
      await focusSink();
      for (const ch of cmd.text) {
        const code = ch === ' ' ? 'Space' : /[0-9]/.test(ch) ? 'Digit' + ch : 'Key' + ch.toUpperCase();
        if (/[A-Z]/.test(ch)) await keyEvent('ShiftLeft', true);
        await keyEvent(code, true); await keyEvent(code, false);
        if (/[A-Z]/.test(ch)) await keyEvent('ShiftLeft', false);
        await sleep(30);
      }
      return { ok: true };
    case 'text': // committed text (TEXT), as an IME commit or a software keyboard: {"op":"text","text":"あいう"}
      await focusSink();
      if (cmd.compose) {
        await call('Input.imeSetComposition', { text: cmd.compose, selectionStart: cmd.compose.length, selectionEnd: cmd.compose.length });
        await sleep(200);
      }
      await call('Input.insertText', { text: cmd.text });
      return { ok: true };
    case 'click': { // host pixels: {"op":"click","x":640,"y":400,"button":"left"}
      const b = cmd.button || 'left';
      // a person rests on the target before clicking; the host side may decide where input goes by what is under the
      // pointer (polled every 100 ms), so the press waits as long by default ("settle", milliseconds)
      await mouse('mouseMoved', cmd.x, cmd.y); await sleep(cmd.settle ?? 250);
      await mouse('mousePressed', cmd.x, cmd.y, b, BTN[b]); await sleep(cmd.hold || 60);
      if (cmd.to) { // drag while pressed
        for (let i = 1; i <= 8; i++) { await mouse('mouseMoved', cmd.x + (cmd.to[0] - cmd.x) * i / 8, cmd.y + (cmd.to[1] - cmd.y) * i / 8, b, BTN[b]); await sleep(30); }
      }
      const [ux, uy] = cmd.to || [cmd.x, cmd.y];
      await mouse('mouseReleased', ux, uy, b, 0);
      return { ok: true };
    }
    case 'move': await mouse('mouseMoved', cmd.x, cmd.y); return { ok: true };
    case 'wheel': {
      const p = await pagePoint(cmd.x, cmd.y);
      await call('Input.dispatchMouseEvent', { type: 'mouseWheel', x: p.x, y: p.y, deltaX: cmd.dx || 0, deltaY: cmd.dy || 0 });
      return { ok: true };
    }
    case 'shot': { // a screenshot of the page (the video as shown) to cmd.path
      const r = await call('Page.captureScreenshot', { format: 'png' });
      writeFileSync(cmd.path, Buffer.from(r.data, 'base64'), { mode: 0o600 });
      return { ok: true, path: cmd.path };
    }
    case 'keyrow': { // the key row ("also without the keyboard" on): its buttons' ids and labels
      return { ok: true, buttons: JSON.parse(await evaluate(`(() => { const box = document.getElementById('keyrow-on');
        if (box && !box.checked) { box.checked = true; box.dispatchEvent(new Event('change')); }
        return JSON.stringify([...document.querySelectorAll('#keyrow button[data-id]')].map((b) => b.dataset.id + '=' + b.textContent.trim())); })()`)) };
    }
    case 'row': { // press a key row button (data-id) for "hold" ms, with the pointer: {"op":"row","id":"meta","hold":700}
      const p = await callIn(function (id) {
        const b = [...document.querySelectorAll('#keyrow button[data-id]')].find((e) => e.dataset.id === id);
        if (!b || b.offsetParent === null) return null;
        b.scrollIntoView({ block: 'nearest', inline: 'nearest' });
        const r = b.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
      }, String(cmd.id));
      if (!p) throw new Error('no key row button ' + cmd.id);
      await call('Input.dispatchMouseEvent', { type: 'mouseMoved', x: p.x, y: p.y, button: 'none' });
      await call('Input.dispatchMouseEvent', { type: 'mousePressed', x: p.x, y: p.y, button: 'left', buttons: 1, clickCount: 1 });
      await sleep(cmd.hold || 60);
      await call('Input.dispatchMouseEvent', { type: 'mouseReleased', x: p.x, y: p.y, button: 'left', buttons: 0, clickCount: 1 });
      return { ok: true, state: await callIn(function (id) {
        const b = [...document.querySelectorAll('#keyrow button[data-id]')].find((e) => e.dataset.id === id);
        return b ? (b.dataset.state || '') : '';
      }, String(cmd.id)) };
    }
    case 'paste': // the paste event of Ctrl+V on the remote screen, with text on this device's clipboard
      await focusSink();
      await callIn(function (text) {
        const dt = new DataTransfer(); dt.setData('text/plain', text);
        document.getElementById('sink').dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
        return true;
      }, String(cmd.text ?? ''));
      return { ok: true };
    case 'clipread': { // this device's clipboard (what the host sent): its length and code points
      await call('Browser.grantPermissions', { origin, permissions: ['clipboardReadWrite', 'clipboardSanitizedWrite'] }, null);
      const t = await evaluate('navigator.clipboard.readText()');
      return { ok: true, chars: [...t].length, units: [...t].map((c) => c.codePointAt(0).toString(16).padStart(4, '0')).join(' ') };
    }
    case 'trace': // what the page sent on its DataChannels since the last trace (keys and buttons; text as its length)
      return { ok: true, sent: await evaluate(`(() => {
        if (!window.__e2eSent) {
          window.__e2eSent = [];
          const send = RTCDataChannel.prototype.send;
          RTCDataChannel.prototype.send = function (d) {
            try {
              const m = typeof d === 'string' ? JSON.parse(d) : null;
              if (m && m.t !== 'motion') window.__e2eSent.push(m.t === 'text' ? { t: 'text', chars: [...m.text].length } : { t: m.t, code: m.code, down: m.down, mods: m.mods, b: m.b });
            } catch (_) { /* not JSON */ }
            return send.call(this, d);
          };
        }
        return window.__e2eSent.splice(0);
      })()`) };
    case 'release': await evaluate("document.getElementById('release') && document.getElementById('release').click(), true"); return { ok: true };
    case 'sleep': await sleep(cmd.ms || 500); return { ok: true };
    default: throw new Error('unknown op ' + cmd.op);
  }
}

// Removes the test passkeys with the label through the /admin API of the logged-in session
async function cleanup() {
  try {
    await call('Page.navigate', { url: origin + '/admin' });
    await sleep(2500);
    // admin operations need an authentication of the last 5 minutes: authenticate again with the virtual authenticator.
    // Every passkey with the label goes, also ones left by a client that ended without this cleanup
    return await callIn(async function (label) {
      /* global Y2Auth */
      await Y2Auth.login();
      const l = await Y2Auth.api('GET', '/api/credentials');
      const mine = l.credentials.filter((c) => c.label === label);
      for (const c of mine) await Y2Auth.api('POST', '/api/credentials/delete', { id: c.id });
      return 'deleted ' + mine.length + ' passkey(s) labeled ' + label;
    }, label);
  } catch (e) {
    return 'cleanup failed: ' + e.message;
  }
}

let server = null;
async function shutdown(code) {
  if (server) server.close();
  try { if (existsSync(args.socket)) unlinkSync(args.socket); } catch (_) { /* gone */ }
  try { ws && ws.close(); } catch (_) { /* closed */ }
  chrome.kill('SIGTERM');
  await sleep(800);
  rmSync(prof, { recursive: true, force: true });
  process.exit(code);
}

try {
  for (let i = 0; i < 100 && !wsURL; i++) await sleep(100);
  if (!wsURL) throw new Error('Chrome did not start');
  ws = new WebSocket(wsURL);
  await new Promise((r, j) => { ws.onopen = r; ws.onerror = j; });
  ws.onmessage = (ev) => {
    const m = JSON.parse(ev.data);
    if (m.id && pending.has(m.id)) {
      const p = pending.get(m.id); pending.delete(m.id);
      if (m.error) p.rej(new Error(p.method + ': ' + m.error.message)); else p.res(m.result);
    }
  };
  const { targetId } = await call('Target.createTarget', { url: 'about:blank' }, null);
  session = (await call('Target.attachToTarget', { targetId, flatten: true }, null)).sessionId;
  await call('Page.enable'); await call('Runtime.enable');
  // the client writes what the host copied to this device's clipboard (checked with clipread)
  await call('Browser.grantPermissions', { origin, permissions: ['clipboardReadWrite', 'clipboardSanitizedWrite'] }, null);
  await call('WebAuthn.enable', { enableUI: false });
  await call('WebAuthn.addVirtualAuthenticator', { options: {
    protocol: 'ctap2', ctap2Version: 'ctap2_1', transport: 'internal',
    hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true,
  } });
  await call('Page.navigate', { url: enrollURL });
  await waitFor("!!document.getElementById('enroll-btn') && !document.getElementById('enroll-section').hidden", 15000, 'the enrollment page');
  await evaluate("document.getElementById('enroll-btn').click(), true");
  await waitFor("location.pathname === '/' && !!document.getElementById('st-conn')", 20000, 'the client page after enrolling');
  await waitFor("(() => { const e = document.getElementById('st-conn'); return !!e && e.className.includes('ok'); })()", 30000, 'the connection');
  await waitFor("(() => { const v = document.getElementById('video'); return !!v && v.videoWidth > 0; })()", 20000, 'video');
  log('connected: ' + JSON.stringify(await status()));
} catch (e) {
  log('start failed: ' + e.message);
  log(await cleanup());
  await shutdown(1);
}

server = createServer((req, res) => {
  res.setHeader('Content-Type', 'application/json; charset=utf-8'); // replies are JSON, never HTML
  res.setHeader('X-Content-Type-Options', 'nosniff');
  let body = '';
  req.on('data', (d) => { body += d; if (body.length > 1 << 20) req.destroy(); }); // commands are small
  req.on('end', async () => {
    let out;
    try {
      const cmd = JSON.parse(body || '{}');
      if (cmd.op === 'quit') {
        const c = await cleanup();
        res.end(JSON.stringify({ ok: true, cleanup: c }) + '\n');
        log(c);
        await shutdown(0);
        return;
      }
      out = await run(cmd);
    } catch (e) {
      out = { ok: false, error: e.message };
    }
    res.end(JSON.stringify(out) + '\n');
  });
});
if (existsSync(args.socket)) unlinkSync(args.socket);
server.listen(args.socket, () => { chmodSync(args.socket, 0o600); log('ready on ' + args.socket); });
process.on('SIGTERM', async () => { log(await cleanup()); await shutdown(0); });
