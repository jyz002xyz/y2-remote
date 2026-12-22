// Accuracy of swipe typing (web/swipe.js) on recorded swipes. Run by swipe-eval.sh, which downloads them:
//   node swipe-eval.js WEB_DIR SWIPES.jsonl LAYOUT.json [STEP]     (STEP: every STEP-th swipe; default 1)
// Each swipe has the word it was meant to be and its points ({ x, y } from 0 to 1 over the keyboard); LAYOUT has the
// centers of the keys. Words are compared without case and apostrophes. Words that cannot be swiped (one key) and
// words with other characters are left out.
'use strict';
const fs = require('fs');
const path = require('path');
const [webDir, file, layoutFile, stepArg] = process.argv.slice(2);
const web = path.resolve(webDir);
const SG = require(path.join(web, 'suggest.js'));
const SW = require(path.join(web, 'swipe.js'));

const dictFile = fs.readdirSync(path.join(web, 'dict')).find((f) => /^en\.[0-9a-f]{16}\.txt$/.test(f));
const dict = SG.parseDict(fs.readFileSync(path.join(web, 'dict', dictFile), 'utf8'));
let t0 = performance.now();
const index = SW.buildIndex(dict);
const indexMs = performance.now() - t0;
const kb = { keys: {}, w: 0, h: 0 };
for (const k of JSON.parse(fs.readFileSync(layoutFile, 'utf8')).keys) {
  kb.keys[k.letter] = { x: k.cx, y: k.cy };
  kb.w = 2 * k.rx;
  kb.h = 2 * k.ry;
}

const plain = (w) => w.toLowerCase().replace(/[^a-z]/g, '');
const all = { n: 0, first: 0, three: 0 }, known = { n: 0, first: 0, three: 0 };
const times = [];
const lines = fs.readFileSync(file, 'utf8').split('\n').slice(0, -1); // the last line may be cut off
for (let i = 0; i < lines.length; i += Number(stepArg || 1)) {
  const r = JSON.parse(lines[i]);
  const want = plain(r.word);
  if (SW.pathOf(want).length < 2 || /[^A-Za-z'.,!?"]/.test(r.word)) continue;
  t0 = performance.now();
  const got = SW.decode(index, r.data, kb, {}).map((c) => plain(c.word));
  times.push(performance.now() - t0);
  const inDict = dict.byLower.has(want) || dict.byLower.has(r.word.toLowerCase().replace(/[^a-z']/g, ''));
  for (const s of inDict ? [all, known] : [all]) {
    s.n++;
    if (got[0] === want) s.first++;
    if (got.slice(0, 3).includes(want)) s.three++;
  }
}
times.sort((a, b) => a - b);
const pct = (a, b) => (100 * a / b).toFixed(1) + ' %';
const show = (name, s) => console.log(`${name}: ${s.n} swipes, first ${pct(s.first, s.n)}, first three ${pct(s.three, s.n)}`);
show('all words', all);
show('words in the dictionary', known);
console.log(`one swipe: median ${times[times.length >> 1].toFixed(1)} ms, 95 % within ${times[Math.floor(times.length * 0.95)].toFixed(1)} ms; index ${indexMs.toFixed(0)} ms`);
