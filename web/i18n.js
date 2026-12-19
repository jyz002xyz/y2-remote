// UI translation for the browser client (English and Japanese).
//
// - English is the source language: every UI string is written in English in the code and the HTML, and that English
//   text is the message key. Translations live in one file per language (web/i18n/ja.js). A key without a translation
//   is shown in English.
// - t('Text with {name}', { name: v }) returns the translated text with {name} placeholders filled in.
// - msg('Text with {name}', { name: v }) builds a message translated later; setText(el, message) shows it and shows it
//   again in the new language when the language changes (dynamic texts: connection status, HUD values, toasts).
// - Static HTML: an element with the data-i18n attribute has its text translated; data-i18n-attr="aria-label,title,
//   placeholder" translates those attributes. The English originals are remembered, so switching back works.
// - Language choice (first match wins):
//   1. the per-device choice saved in localStorage (LANG_KEY: 'en' or 'ja'; 'auto' or nothing means "not set"),
//   2. the server's client default (client_defaults.language from /api/session: 'en', 'ja' or 'auto'),
//   3. the browser language (navigator.languages / navigator.language): Japanese if it starts with "ja", else English.
//
// Loaded with <script> it defines window.Y2I18n; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';

  const SUPPORTED = ['en', 'ja'];
  const LANG_KEY = 'y2-remote.lang';

  function catalogs() {
    const g = root.Y2I18nCatalog || {};
    return g;
  }

  // normalize returns 'en' or 'ja' for a language tag, or '' when it is neither / "auto".
  function normalize(tag) {
    if (typeof tag !== 'string') return '';
    const t = tag.trim().toLowerCase();
    if (t === 'ja' || t.startsWith('ja-') || t.startsWith('ja_')) return 'ja';
    if (t === 'en' || t.startsWith('en-') || t.startsWith('en_')) return 'en';
    return '';
  }

  // browserLang picks 'ja' when the first preferred browser language is Japanese, otherwise 'en'.
  function browserLang(nav) {
    const n = nav || (typeof navigator !== 'undefined' ? navigator : null);
    if (!n) return 'en';
    const list = Array.isArray(n.languages) && n.languages.length ? n.languages : [n.language];
    return normalize(list[0]) === 'ja' ? 'ja' : 'en';
  }

  function storedPref(storage) {
    try {
      const s = storage || (typeof localStorage !== 'undefined' ? localStorage : null);
      return s ? normalize(s.getItem(LANG_KEY) || '') : '';
    } catch (_) {
      return '';
    }
  }

  // resolve decides the language from the device choice, the server default and the browser language.
  function resolve(devicePref, serverDefault, nav) {
    return normalize(devicePref) || normalize(serverDefault) || browserLang(nav);
  }

  let serverDefault = '';
  let lang = resolve(storedPref(), '', null);
  const listeners = [];

  function format(s, vars) {
    if (!vars) return s;
    return s.replace(/\{([a-zA-Z0-9_]+)\}/g, (m, k) => (Object.prototype.hasOwnProperty.call(vars, k) ? String(vars[k]) : m));
  }

  // translate returns the text of key in language l (English when there is no translation).
  function translate(l, key) {
    if (l === 'en') return key;
    const c = catalogs()[l];
    const v = c && Object.prototype.hasOwnProperty.call(c, key) ? c[key] : undefined;
    return typeof v === 'string' && v !== '' ? v : key;
  }

  function t(key, vars) {
    return format(translate(lang, key), vars);
  }

  // msg('Text with {name}', { name: v }) builds a message that is translated when it is shown (text / setText), so
  // the same message can be shown again in another language and logged in English. Values in vars may be messages
  // too (they are translated as well). Keys given to msg('...') are checked by web/test/i18n.test.js like t('...').
  function msg(key, vars) {
    return { key, vars: vars || null };
  }

  // text renders a message (or returns a plain string as is) in the current language; with en=true in English
  // (for console logs, which are always English).
  function text(m, en) {
    if (m === null || m === undefined) return '';
    if (typeof m !== 'object') return String(m);
    let vars = null;
    if (m.vars) {
      vars = {};
      for (const k of Object.keys(m.vars)) vars[k] = text(m.vars[k], en);
    }
    return format(en ? m.key : translate(lang, m.key), vars);
  }

  // setText shows m (a message or a plain string) as the text of el. Messages are remembered and shown again in the
  // new language after a language change; a plain string forgets the element. Every text change of an element shown
  // with a message must go through setText, or the next language change would bring the old message back.
  const bound = new Map();
  function setText(el, m) {
    if (!el) return;
    if (m && typeof m === 'object') bound.set(el, m);
    else bound.delete(el);
    el.textContent = text(m);
  }

  const ATTRS = ['aria-label', 'title', 'placeholder', 'alt'];

  // apply translates the static text under root (default: the whole document).
  function apply(scope) {
    const doc = typeof document !== 'undefined' ? document : null;
    if (!doc) return;
    const base = scope || doc;
    if (doc.documentElement) doc.documentElement.lang = lang;
    for (const el of base.querySelectorAll('[data-i18n]')) {
      if (el.dataset.i18nSrc === undefined) el.dataset.i18nSrc = el.textContent.trim().replace(/\s+/g, ' ');
      el.textContent = t(el.dataset.i18nSrc);
    }
    for (const el of base.querySelectorAll('[data-i18n-attr]')) {
      for (const a of el.dataset.i18nAttr.split(',').map((x) => x.trim()).filter((x) => ATTRS.includes(x))) {
        const srcKey = 'i18nSrc' + a.replace(/(^|-)([a-z])/g, (m, p, c) => c.toUpperCase());
        if (el.dataset[srcKey] === undefined) el.dataset[srcKey] = el.getAttribute(a) || '';
        if (el.dataset[srcKey]) el.setAttribute(a, t(el.dataset[srcKey]));
      }
    }
    const title = doc.querySelector('title[data-i18n-title]');
    if (title) {
      if (title.dataset.i18nSrc === undefined) title.dataset.i18nSrc = title.textContent;
      title.textContent = t(title.dataset.i18nSrc);
    }
  }

  function setLang(l) {
    const n = normalize(l) || 'en';
    if (n === lang) return;
    lang = n;
    apply();
    for (const [el, m] of bound) el.textContent = text(m);
    for (const f of listeners.slice()) {
      try { f(lang); } catch (_) { /* a listener must not break the others */ }
    }
  }

  // setDevicePref saves the per-device choice ('auto', 'en' or 'ja') and switches the language.
  function setDevicePref(p) {
    const n = normalize(p);
    try {
      if (n) localStorage.setItem(LANG_KEY, n);
      else localStorage.removeItem(LANG_KEY);
    } catch (_) { /* keep working with the in-memory value */ }
    setLang(resolve(n, serverDefault, null));
  }

  // setServerDefault applies client_defaults.language from the server (used only when the device has no choice).
  function setServerDefault(d) {
    serverDefault = normalize(d);
    setLang(resolve(storedPref(), serverDefault, null));
  }

  const api = {
    SUPPORTED, LANG_KEY, t, msg, text, setText, apply, normalize, resolve, browserLang, translate, format,
    setLang, setDevicePref, setServerDefault,
    devicePref: () => storedPref() || 'auto',
    lang: () => lang,
    onChange: (f) => listeners.push(f),
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2I18n = api;
})(typeof window !== 'undefined' ? window : globalThis);
