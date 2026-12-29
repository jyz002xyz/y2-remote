// Unit tests for web/i18n.js and the completeness of web/i18n/ja.js.
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const WEB = path.join(__dirname, '..');
const REPO = path.join(WEB, '..');
const I = require('../i18n.js');
const ja = require('../i18n/ja.js');

// Collect the UI message keys used in the web client.
//   JS:   t('...') / t("...") / Y2I18n.t('...') / msg('...') / Y2I18n.msg('...') with a plain string literal as the
//         first argument
//   HTML: <el data-i18n>English text</el>, data-i18n-attr="aria-label,..." attributes, <title data-i18n-title>
// Dynamic keys (t(variable)) are messages that come from the gateway; they are checked against the Go sources below.
function unescapeJs(s) {
  return s.replace(/\\(['"`\\])/g, '$1').replace(/\\n/g, '\n');
}

function jsKeys(src) {
  const keys = [];
  const re = /(?<![A-Za-z0-9_$])(?:t|msg)\(\s*(?:'((?:[^'\\\n]|\\.)*)'|"((?:[^"\\\n]|\\.)*)"|`((?:[^`\\$]|\\.)*)`)/g;
  let m;
  while ((m = re.exec(src)) !== null) keys.push(unescapeJs(m[1] ?? m[2] ?? m[3]));
  return keys;
}

function decodeHtml(s) {
  return s.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&');
}

function htmlKeys(src) {
  const keys = [];
  // remove comments until none is left (a single pass could leave "<!--" behind, e.g. from "<!<!---->--")
  let noComments = src;
  for (let prev = null; prev !== noComments;) {
    prev = noComments;
    noComments = noComments.replace(/<!--[\s\S]*?-->/g, '');
  }
  const tagRe = /<([a-zA-Z0-9]+)(\s[^>]*)?>/g;
  let m;
  while ((m = tagRe.exec(noComments)) !== null) {
    const attrs = m[2] || '';
    if (/\sdata-i18n(?=[\s>=]|$)(?!-)/.test(attrs) || /\sdata-i18n-title(?=[\s>=]|$)/.test(attrs)) {
      const end = noComments.indexOf('</' + m[1], tagRe.lastIndex);
      const inner = noComments.slice(tagRe.lastIndex, end);
      assert.ok(!/[<>]/.test(inner), `data-i18n element must contain text only: <${m[1]}${attrs}>`);
      keys.push(decodeHtml(inner.trim().replace(/\s+/g, ' ')));
    }
    const am = /\sdata-i18n-attr="([^"]*)"/.exec(attrs);
    if (am) {
      for (const a of am[1].split(',').map((x) => x.trim())) {
        const v = new RegExp('\\s' + a + '="([^"]*)"').exec(attrs);
        assert.ok(v, `attribute ${a} listed in data-i18n-attr is missing: <${m[1]}${attrs}>`);
        keys.push(decodeHtml(v[1]));
      }
    }
  }
  return keys;
}

function webSources() {
  return fs.readdirSync(WEB).filter((f) => /\.(js|html)$/.test(f) && f !== 'i18n.js');
}

function usedKeys() {
  const used = new Map(); // key -> first file
  for (const f of webSources()) {
    const src = fs.readFileSync(path.join(WEB, f), 'utf8');
    for (const k of f.endsWith('.html') ? htmlKeys(src) : jsKeys(src)) if (!used.has(k)) used.set(k, f);
  }
  return used;
}

// goStrings returns every Go string literal in the gateway (messages the gateway sends to the browser).
function goStrings() {
  const out = new Set();
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.name.endsWith('.go') && !e.name.endsWith('_test.go')) {
        const src = fs.readFileSync(p, 'utf8');
        for (const m of src.matchAll(/"((?:[^"\\\n]|\\.)*)"/g)) out.add(m[1].replace(/\\"/g, '"'));
      }
    }
  };
  walk(path.join(REPO, 'gateway'));
  return out;
}

const placeholders = (s) => [...s.matchAll(/\{([a-zA-Z0-9_]+)\}/g)].map((m) => m[1]).sort();

test('every UI string used in web/ has a Japanese translation', () => {
  const missing = [...usedKeys()].filter(([k]) => !Object.prototype.hasOwnProperty.call(ja, k)).map(([k, f]) => `${f}: ${k}`);
  assert.deepEqual(missing, [], 'missing in web/i18n/ja.js');
});

test('every Japanese translation is used (by web/ or as a gateway message)', () => {
  const used = usedKeys();
  const go = goStrings();
  const unused = Object.keys(ja).filter((k) => !used.has(k) && !go.has(k));
  assert.deepEqual(unused, [], 'unused keys in web/i18n/ja.js');
});

test('translations keep the placeholders and are not empty', () => {
  for (const [k, v] of Object.entries(ja)) {
    assert.equal(typeof v, 'string', k);
    assert.notEqual(v.trim(), '', k);
    assert.deepEqual(placeholders(v), placeholders(k), `placeholders differ: ${k}`);
  }
});

test('UI strings in the source are English (no Japanese outside the catalog)', () => {
  const jaRe = /[\u3040-\u30ff\u3400-\u9fff\uff00-\uffef]/;
  for (const [k, f] of usedKeys()) assert.ok(!jaRe.test(k), `${f}: key is not English: ${k}`);
});

test('language resolution: device choice, then server default, then browser language', () => {
  const nav = (l) => ({ languages: [l], language: l });
  assert.equal(I.resolve('', '', nav('ja-JP')), 'ja');
  assert.equal(I.resolve('', '', nav('ja')), 'ja');
  assert.equal(I.resolve('', '', nav('en-US')), 'en');
  assert.equal(I.resolve('', '', nav('fr-FR')), 'en');
  assert.equal(I.resolve('', '', { languages: [], language: 'ja-JP' }), 'ja');
  assert.equal(I.resolve('', 'ja', nav('en-US')), 'ja');
  assert.equal(I.resolve('', 'auto', nav('ja-JP')), 'ja');
  assert.equal(I.resolve('', 'en', nav('ja-JP')), 'en');
  assert.equal(I.resolve('en', 'ja', nav('ja-JP')), 'en');
  assert.equal(I.resolve('ja', 'en', nav('en-US')), 'ja');
  assert.equal(I.resolve('auto', 'ja', nav('en-US')), 'ja');
  assert.equal(I.resolve('xx', 'yy', nav('zz')), 'en');
});

// Japanese characters: kana, kanji, CJK punctuation (ideographic comma, full stop, corner brackets and so on) and
// fullwidth forms (fullwidth parentheses, colon and so on). Script extensions are used, like grep -P '\p{Han}', so
// shared characters such as the middle dot (U+00B7, also used in Japanese text) count as well
const JA_CHARS = /[\p{Script_Extensions=Hiragana}\p{Script_Extensions=Katakana}\p{Script_Extensions=Han}\u3000-\u303f\uff00-\uffef]/u;
// The only Japanese allowed outside the catalog: the name of the language in the language select of index.html
const ALLOWED_JA = /<option value="ja" lang="ja">\u65e5\u672c\u8a9e<\/option>/g;

test('no Japanese characters in web/ outside web/i18n/ja.js (except the language name in the select)', () => {
  const files = [];
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) {
        if (p !== path.join(WEB, 'vendor')) walk(p); // files of other projects, unchanged (vendor.test.js)
      }
      // the romaji table of the Japanese input (and its tests) is data in kana, not UI text
      else if (/\.(js|html|css)$/.test(e.name) && ![path.join(WEB, 'i18n', 'ja.js'), path.join(WEB, 'romaji.js'),
        path.join(WEB, 'test', 'romaji.test.js'), path.join(WEB, 'flick.js'), path.join(WEB, 'test', 'flick.test.js'),
        path.join(WEB, 'test', 'terminal.test.js')].includes(p)) files.push(p);
    }
  };
  walk(WEB);
  assert.ok(files.includes(path.join(WEB, 'app.js')) && files.includes(path.join(WEB, 'index.html')));
  const found = [];
  for (const f of files) {
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    lines.forEach((line, i) => {
      const rest = path.basename(f) === 'index.html' ? line.replace(ALLOWED_JA, '') : line;
      if (JA_CHARS.test(rest)) found.push(`${path.relative(REPO, f)}:${i + 1}: ${line.trim()}`);
    });
  }
  assert.deepEqual(found, []);
  // The one allowed exception is really there (and only once)
  const index = fs.readFileSync(path.join(WEB, 'index.html'), 'utf8');
  assert.equal((index.match(ALLOWED_JA) || []).length, 1);
});

test('the language select offers auto, en and ja and is not translated itself', () => {
  const index = fs.readFileSync(path.join(WEB, 'index.html'), 'utf8');
  const sel = /<select id="lang-select"[^>]*>([\s\S]*?)<\/select>/.exec(index);
  assert.ok(sel, 'index.html has <select id="lang-select">');
  const values = [...sel[1].matchAll(/<option value="([^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(values, ['auto', 'en', 'ja']);
  assert.ok(!/<option value="ja"[^>]*data-i18n/.test(sel[1]), 'the Japanese language name is not translated');
});

test('every page loads the catalog and web/i18n.js before its other scripts', () => {
  for (const page of ['index.html', 'login.html', 'admin.html']) {
    const src = fs.readFileSync(path.join(WEB, page), 'utf8');
    const scripts = [...src.matchAll(/<script\s+src="([^"]+)"/gi)].map((m) => m[1]);
    assert.deepEqual(scripts.slice(0, 2), ['/i18n/ja.js', '/i18n.js'], page);
  }
});

test('no page has the same id twice', () => {
  for (const page of ['index.html', 'login.html', 'admin.html']) {
    const src = fs.readFileSync(path.join(WEB, page), 'utf8');
    const ids = [...src.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]);
    assert.ok(ids.length > 0, page);
    assert.deepEqual(ids.filter((id, i) => ids.indexOf(id) !== i), [], page);
  }
});

test('msg and text: messages are translated when shown, in English for logs, with nested messages', () => {
  const m = I.msg('Switch to {name}', { name: I.msg('Clipboard') });
  assert.deepEqual(m, { key: 'Switch to {name}', vars: { name: { key: 'Clipboard', vars: null } } });
  assert.equal(I.text(m, true), 'Switch to Clipboard');
  assert.equal(I.text('plain'), 'plain');
  assert.equal(I.text(null), '');
  assert.equal(I.text(I.msg('Sent {n} characters as keystrokes', { n: 3 }), true), 'Sent 3 characters as keystrokes');
});

test('setText shows a message again in the new language after a language change; plain strings are forgotten', () => {
  const store = new Map();
  global.localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  };
  global.Y2I18nCatalog = { ja };
  try {
    const a = { textContent: '' };
    const b = { textContent: '' };
    I.setDevicePref('en');
    I.setText(a, I.msg('Switch to {name}', { name: I.msg('Clipboard') }));
    I.setText(b, I.msg('Connected'));
    I.setText(b, 'plain text');
    assert.equal(a.textContent, 'Switch to Clipboard');
    let changed = null;
    I.onChange((l) => { changed = l; });
    I.setDevicePref('ja');
    assert.equal(changed, 'ja');
    assert.equal(I.devicePref(), 'ja');
    assert.equal(a.textContent, ja['Switch to {name}'].replace('{name}', ja.Clipboard));
    assert.equal(b.textContent, 'plain text', 'an element given a plain string is not re-rendered');
    I.setDevicePref('auto');
    assert.equal(I.devicePref(), 'auto');
    I.setServerDefault('ja');
    assert.equal(I.lang(), 'ja', 'with no device choice the server default applies');
    I.setDevicePref('en');
    assert.equal(I.lang(), 'en', 'the device choice wins over the server default');
    assert.equal(a.textContent, 'Switch to Clipboard');
  } finally {
    delete global.localStorage;
    delete global.Y2I18nCatalog;
  }
});

test('translate falls back to English and formats placeholders', () => {
  assert.equal(I.translate('en', 'Connected'), 'Connected');
  assert.equal(I.translate('ja', 'A string that has no translation 1234'), 'A string that has no translation 1234');
  assert.equal(I.format('{n} fps ({w}x{h})', { n: 30, w: 1920, h: 1080 }), '30 fps (1920x1080)');
  assert.equal(I.format('keep {unknown}', {}), 'keep {unknown}');
});
