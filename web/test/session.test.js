// Unit tests for web/session.js (keeping the second session secret and sending it with requests).
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');

// A minimal localStorage
const store = new Map();
global.localStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: (k) => store.delete(k),
};
const S = require('../session.js');

test('without a binding, nothing extra is sent', () => {
  S.clear();
  assert.equal(S.get(), null);
  assert.deepEqual(S.headers({ 'Content-Type': 'application/json' }), { 'Content-Type': 'application/json' });
  assert.deepEqual(S.wsProtocols(), ['y2-remote.v1']);
});

test('a kept binding is sent as a header and a WebSocket subprotocol', () => {
  S.set('abc_DEF-123');
  assert.equal(store.get('y2-remote.binding'), 'abc_DEF-123');
  assert.deepEqual(S.headers(), { 'X-Y2-Binding': 'abc_DEF-123' });
  assert.deepEqual(S.wsProtocols(), ['y2-remote.v1', 'y2-binding.abc_DEF-123']);
  const h = { 'Content-Type': 'application/json' };
  S.headers(h);
  assert.deepEqual(h, { 'Content-Type': 'application/json' }, 'the given headers object is not modified');
});

test('clearing removes the binding', () => {
  S.set('x');
  S.clear();
  assert.equal(store.has('y2-remote.binding'), false);
  assert.equal(S.get(), null);
});

test('it keeps working in memory when localStorage fails', () => {
  const saved = global.localStorage;
  global.localStorage = {
    getItem: () => { throw new Error('denied'); },
    setItem: () => { throw new Error('denied'); },
    removeItem: () => { throw new Error('denied'); },
  };
  try {
    S.set('mem');
    assert.equal(S.get(), 'mem');
    S.clear();
    assert.equal(S.get(), null);
  } finally {
    global.localStorage = saved;
  }
});
