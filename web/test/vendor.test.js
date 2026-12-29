// The files of other projects are unchanged copies: nothing else is in web/vendor/, and the checksums are those of the
// npm packages @xterm/xterm 6.0.0 and @xterm/addon-unicode11 0.9.0.
'use strict';

const { test } = require('node:test');
const assert = require('node:assert');
const { createHash } = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');

const SUMS = {
  'xterm/LICENSE': 'b569f629d00f2626a8100df2a1798210535621e42164dfd426a6fe5aac7b0ccd',
  'xterm/LICENSE.addon-unicode11': 'e256f01188af527e4d06d21d06fbf785ae9c50d4b328bf03cbe0ba7f0aa4228f',
  'xterm/addon-unicode11.js': '72353b5178e1a7382716df1cfedf8ab070eea655d38995bb9f4f284fe56e2f2b',
  'xterm/xterm.css': '854a7c0fb70e8b1a083c16797ab827299fb18744f5ad34f227b48337e33293c6',
  'xterm/xterm.js': '14903579ff54664cd72f8e8699e6961a6272c21863ec1c3b118cdc8af5d4a972',
};

test('web/vendor holds unchanged copies only', () => {
  const dir = path.join(__dirname, '..', 'vendor');
  const got = {};
  for (const e of fs.readdirSync(dir, { recursive: true, withFileTypes: true })) {
    if (e.isDirectory()) continue;
    const f = path.join(e.parentPath, e.name);
    got[path.relative(dir, f).split(path.sep).join('/')] = createHash('sha256').update(fs.readFileSync(f)).digest('hex');
  }
  assert.deepStrictEqual(got, SUMS);
});
