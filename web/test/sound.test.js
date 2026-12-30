// Unit tests for web/sound.js (the computer's sound: off until switched on, and what is asked of the gateway).
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = fs.readFileSync(path.join(__dirname, '..', 'sound.js'), 'utf8');

// page runs sound.js with just enough of a browser. mobile: a phone; refuse: the browser does not allow the sound
function page({ mobile = false, refuse = false, connected = true } = {}) {
  const element = () => {
    const on = {};
    return { hidden: true, checked: false, text: '', addEventListener: (n, f) => { on[n] = f; }, fire: (n) => on[n]() };
  };
  const document = Object.assign(element(), { visibilityState: 'visible' });
  const audio = {
    paused: true, setAttribute() {},
    play() {
      if (refuse) return Promise.reject(Object.assign(new Error('no'), { name: 'NotAllowedError' }));
      this.paused = false;
      return Promise.resolve();
    },
    pause() { this.paused = true; },
  };
  document.createElement = () => audio;
  const navigator = { audioSession: { type: 'auto' } };
  const media = Object.assign(element(), { matches: mobile });
  const window = { matchMedia: () => media };
  vm.runInNewContext(src, { window, document, navigator, MediaStream: class {} });
  const p = { box: element(), row: element(), mark: element(), note: element(), sent: [], document, audio, navigator, window, connected };
  p.snd = window.Y2Sound.create({
    box: p.box, row: p.row, mark: p.mark, note: p.note, log() {}, msg: (s) => s,
    setText: (el, s) => { el.text = s; },
    send: (on) => { if (p.connected) p.sent.push(on); return p.connected; },
  });
  p.flip = (on) => { p.box.checked = on; p.box.fire('change'); };
  p.becomes = (phone) => { media.matches = phone; media.fire('change'); };
  p.hide = (yes) => { document.visibilityState = yes ? 'hidden' : 'visible'; document.fire('visibilitychange'); };
  return p;
}

const transceivers = (snd) => {
  const l = [];
  snd.offer({ addTransceiver: (kind, o) => l.push([kind, o.direction]) });
  return l;
};

test('without the permission of the gateway there is no audio line and no switch', () => {
  const p = page();
  assert.deepEqual(transceivers(p.snd), []);
  p.snd.available(true);
  assert.equal(p.row.hidden, true);
  p.snd.allow(true);
  assert.deepEqual(transceivers(p.snd), [['audio', 'recvonly']]);
  p.snd.available(true);
  assert.equal(p.row.hidden, false);
  p.snd.available(false);
  assert.equal(p.row.hidden, true);
});

test('nothing is asked for until the switch is on, and the mark is there while the computer records', () => {
  const p = page();
  p.snd.allow(true);
  p.snd.track({});
  p.snd.opened();
  assert.deepEqual(p.sent, []);
  assert.equal(p.audio.paused, true);
  p.flip(true);
  assert.deepEqual(p.sent, [true]);
  assert.equal(p.audio.paused, false);
  assert.equal(p.navigator.audioSession.type, 'playback');
  assert.equal(p.mark.hidden, true, 'the computer has not said that it sends it');
  p.snd.state(true);
  assert.equal(p.mark.hidden, false);
  assert.equal(p.mark.text, 'Sound on');
  p.snd.slow(true);
  assert.equal(p.mark.hidden, false, 'the computer goes on recording during a pause');
  assert.equal(p.mark.text, 'Sound paused');
  assert.match(p.note.text, /^Paused/);
  p.snd.slow(false);
  assert.equal(p.mark.hidden, false);
  assert.equal(p.mark.text, 'Sound on');
  assert.equal(p.note.text, '');
  p.snd.stop();
  assert.deepEqual(p.sent, [true, false]);
  assert.equal(p.box.checked, false);
  assert.equal(p.mark.hidden, true);
  assert.equal(p.audio.paused, true);
  assert.equal(p.navigator.audioSession.type, 'auto');
});

test('a new connection asks again, only if the switch is still on', () => {
  const p = page();
  p.snd.track({});
  p.flip(true);
  p.snd.state(true);
  p.snd.opened();
  assert.deepEqual(p.sent, [true, true]);
  assert.equal(p.mark.hidden, true, 'until the computer says so again');
  p.connected = false;
  p.flip(false);
  p.connected = true;
  p.snd.opened();
  assert.deepEqual(p.sent, [true, true]);
});

test('without a connection there is no mark, and the switch stays for the next one', () => {
  const p = page();
  p.snd.track({});
  p.flip(true);
  p.snd.state(true);
  p.snd.closed();
  assert.equal(p.mark.hidden, true);
  assert.equal(p.box.checked, true);
  assert.deepEqual(p.sent, [true]);
});

test('leaving the page and a stop on the computer switch the sound off for good', () => {
  const app = fs.readFileSync(path.join(__dirname, '..', 'app.js'), 'utf8');
  assert.match(app, /addEventListener\('pagehide', \(\) => \{\n\s*pageGone = true;[^}]*sound\.stop\(\);[^}]*teardown\(/);
  assert.match(app, /function onCaptureClosed\(reason\) \{[^}]*sound\.stop\(\);/);
  assert.match(app, /function teardown\(closeEvent\) \{[^}]*sound\.closed\(\);/);
});

test('the browser refuses: the switch goes back to off, and the note says why', async () => {
  const p = page({ refuse: true });
  p.snd.track({});
  p.flip(true);
  await new Promise(setImmediate);
  assert.equal(p.box.checked, false);
  assert.deepEqual(p.sent, [true, false]);
  assert.match(p.note.text, /did not allow/);
});

test('the computer cannot send it: the note says so', () => {
  const p = page();
  p.snd.track({});
  p.flip(true);
  p.snd.state(false);
  assert.match(p.note.text, /cannot send/);
  p.snd.state(true);
  assert.equal(p.note.text, '');
});

test('a phone that is put away stops the sound; a computer does not', () => {
  const p = page({ mobile: true });
  p.snd.track({});
  p.hide(true);
  p.hide(false);
  assert.deepEqual(p.sent, []);
  p.flip(true);
  p.hide(true);
  assert.deepEqual(p.sent, [true, false]);
  assert.equal(p.audio.paused, true);
  p.snd.state(false);
  assert.equal(p.note.text, '');
  p.snd.opened(); // connected again while hidden
  assert.deepEqual(p.sent, [true, false]);
  p.hide(false);
  assert.deepEqual(p.sent, [true, false, true]);
  assert.equal(p.audio.paused, false);

  const d = page();
  d.snd.track({});
  d.flip(true);
  d.hide(true);
  assert.deepEqual(d.sent, [true]);
  assert.equal(d.audio.paused, false);
});

test('a tablet that loses or gets its keyboard is judged by what it is now', () => {
  const p = page();
  p.snd.track({});
  p.flip(true);
  p.becomes(true);
  assert.deepEqual(p.sent, [true], 'the page is seen');
  p.hide(true);
  assert.deepEqual(p.sent, [true, false]);
  p.becomes(false);
  assert.deepEqual(p.sent, [true, false], 'still put away');
  p.hide(false);
  assert.deepEqual(p.sent, [true, false, true]);
  p.hide(true);
  assert.deepEqual(p.sent, [true, false, true], 'with the keyboard, it goes on');
  p.becomes(true); // taken off while the page is hidden
  assert.deepEqual(p.sent, [true, false, true, false]);
  assert.equal(p.audio.paused, true);
  p.hide(false);
  assert.deepEqual(p.sent, [true, false, true, false, true]);
});

test('switched off while the phone is put away: it does not come back', () => {
  const p = page({ mobile: true });
  p.snd.track({});
  p.flip(true);
  p.hide(true);
  p.snd.stop();
  p.hide(false);
  p.flip(true);
  assert.deepEqual(p.sent, [true, false, false, true]);
  assert.equal(p.audio.paused, false);
  p.snd.opened();
  assert.equal(p.sent.length, 5, 'not away any more');
});

test('stereo is asked for on the line of Opus only, once', () => {
  const { stereo } = page().window.Y2Sound;
  const sdp = 'a=rtpmap:111 opus/48000/2\r\na=fmtp:111 minptime=10;useinbandfec=1\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 x=1\r\n';
  const want = sdp.replace('useinbandfec=1', 'useinbandfec=1;stereo=1');
  assert.equal(stereo(sdp), want);
  assert.equal(stereo(want), want);
  assert.equal(stereo('a=rtpmap:96 H264/90000\r\na=fmtp:96 x=1\r\n'), 'a=rtpmap:96 H264/90000\r\na=fmtp:96 x=1\r\n');
});
