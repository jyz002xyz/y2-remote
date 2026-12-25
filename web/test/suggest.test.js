// Unit tests for web/suggest.js (word suggestions of the own keyboard, E1) and the quality of the English dictionary
// (web/dict/en.*.txt) on a fixed list of typing mistakes (web/test/typos-en.txt) and on mistakes made from the most
// common words by a fixed rule. Run: node --test web/test/suggest.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const S = require('../suggest.js');

const small = S.parseDict([
  '# comment',
  'the\t110', 'there\t95', 'their\t93', 'then\t94', 'they\t96', 'these\t92', 'help\t88', 'hello\t80', 'held\t82',
  'helps\t70', "don't\t77", 'done\t85', 'Monday\t76', 'I\t99', 'a\t108', 'receive\t82', 'weird\t68', 'word\t87',
  'bad line', 'x y\t5', 'é\t50',
].join('\n'));
const words = (list) => list.map((c) => c.word);

test('the dictionary: entries, comments and bad lines', () => {
  assert.equal(small.size, 18);
  assert.equal(small.byLower.get('monday')[0].w, 'Monday');
  assert.equal(small.byLower.get('the')[0].s, 11);
});

test('distance: keys next to each other, swaps, doubled letters and apostrophes cost less', () => {
  assert.equal(S.distance('the', 'the', 2), 0);
  assert.ok(S.distance('thr', 'the', 2) < S.distance('thx', 'the', 2)); // r is next to e, x is not
  assert.equal(S.distance('teh', 'the', 2), 0.7);
  assert.equal(S.distance('dont', "don't", 2), 0.3);
  assert.ok(S.distance('helllo', 'hello', 2) < 1);
  assert.equal(S.distance('abcdef', 'the', 2), Infinity);
});

test('corrections and completions, best first, at most three', () => {
  assert.deepEqual(words(S.suggest(small, 'teh')).slice(0, 1), ['the']);
  assert.equal(words(S.suggest(small, 'dont'))[0], "don't");
  assert.equal(words(S.suggest(small, 'recieve'))[0], 'receive');
  assert.deepEqual(words(S.suggest(small, 'hel')), ['help', 'held', 'hello']);
  assert.ok(S.suggest(small, 'th').length <= S.MAX_SUGGESTIONS);
  // a known word: its completions come before corrections (which need to be much more common)
  assert.equal(words(S.suggest(small, 'help'))[0], 'helps');
  assert.ok(!words(S.suggest(small, 'help')).includes('help'));
  // a word only known with a capital letter
  assert.equal(words(S.suggest(small, 'monday'))[0], 'Monday');
  // the typed word's case is kept
  assert.equal(words(S.suggest(small, 'Teh'))[0], 'The');
  assert.equal(words(S.suggest(small, 'TEH'))[0], 'THE');
  // nothing for non-words and empty input
  assert.deepEqual(S.suggest(small, ''), []);
  assert.deepEqual(S.suggest(small, '12'), []);
  assert.deepEqual(S.suggest(small, 'a b'), []);
  assert.deepEqual(S.suggest(null, 'teh'), []);
});

test('learned words: counted on use, suggested after two uses, limited, ignored when malformed', () => {
  let l = {};
  l = S.learn(l, 'Zorblax');
  assert.ok(!words(S.suggest(small, 'Zorb', l)).includes('Zorblax')); // used once: not yet
  l = S.learn(l, 'zorblax');
  assert.equal(l.zorblax.n, 2);
  assert.equal(l.zorblax.w, 'zorblax');
  assert.ok(words(S.suggest(small, 'zorb', l)).includes('zorblax'));
  assert.ok(words(S.suggest(small, 'zorblaz', l)).includes('zorblax'));
  assert.equal(S.isKnown(small, 'zorblax', l), true);
  assert.equal(S.isKnown(small, 'zorblax', {}), false);
  // not learned: too short, too long, not a word
  for (const w of ['a', 'x'.repeat(S.MAX_WORD + 1), 'ab1', 'hello world', '', null]) assert.deepEqual(S.learn({}, w), {});
  // the least used are dropped past the limit
  let big = {};
  for (let i = 0; i < S.LEARN_MAX + 5; i++) big[`w${String.fromCharCode(97 + (i % 26))}${i.toString(36).replace(/\d/g, (d) => 'abcdefghij'[d])}`] = { w: 'x', n: 1 };
  big = Object.fromEntries(Object.entries(big).map(([k]) => [k, { w: k, n: 1 }]));
  big = S.learn(big, 'keeper');
  assert.equal(Object.keys(big).length, S.LEARN_MAX);
  assert.ok(big.keeper);
  // what is read back from storage is checked
  assert.deepEqual(S.parseLearned('{"abc":{"w":"abc","n":3},"bad":{"w":"other","n":1},"x1":{"w":"x1","n":2}}'), { abc: { w: 'abc', n: 3 } });
  assert.deepEqual(S.parseLearned('not json'), {});
  assert.deepEqual(S.parseLearned('[1]'), {});
});

test('the word being typed: letters and apostrophes, Backspace, breaks', () => {
  const t = S.createTracker();
  for (const c of 'Teh') t.char(c);
  assert.equal(t.word(), 'Teh');
  t.back();
  assert.equal(t.word(), 'Te');
  assert.deepEqual(t.char(' '), []);
  assert.equal(t.word(), '');
  assert.deepEqual(t.char("'"), []); // an apostrophe does not start a word
  assert.equal(t.word(), '');
  for (const c of "don't") t.char(c);
  assert.equal(t.word(), "don't");
  t.clear();
  assert.equal(t.word(), '');
  t.back(); // nothing known before the word
  assert.equal(t.word(), '');
  assert.deepEqual(S.replacement('teh', 'the'), { backspaces: 3, text: 'the ' });
});

test('only words of a sentence are returned for learning, not a password or passphrase', () => {
  const learned = (s) => {
    const t = S.createTracker();
    // '\n' stands for Enter, which the page passes as ''; '\b' for input that clears the word (a tap on the trackpad)
    return [...s].flatMap((c) => (c === '\b' ? t.clear() || [] : t.char(c === '\n' ? '' : c)));
  };
  assert.deepEqual(learned('see zorblax, then go. '), ['see', 'zorblax', 'then', 'go']);
  assert.deepEqual(learned('see zorblax, then go?! '), ['see', 'zorblax', 'then', 'go']);
  // a punctuation mark inside a password does not end a word, also when the line is known to be a sentence
  assert.deepEqual(learned('yes, summer.2024 winter!9 autumn.#x spring,hunter now. '), ['yes', 'now']);
  assert.deepEqual(learned('yes, summer.\n'), ['yes']);
  assert.deepEqual(learned('see zorblax,'), []); // not known yet
  assert.deepEqual(learned('correct horse battery staple\n'), []);
  assert.deepEqual(learned('correct horse battery staple!\n'), []);
  assert.deepEqual(learned('correct horse battery staple \bthen, '), ['then']); // a button instead of Enter
  assert.deepEqual(learned('correct.horse.battery.staple\n'), []);
  assert.deepEqual(learned('hunter\n'), []);
  assert.deepEqual(learned('hunter2, then '), []);
  assert.deepEqual(learned('so, 12hunter zor#blax-qux '), ['so']);
  assert.deepEqual(learned('well, yes\ncorrect horse '), ['well']); // each line has to prove itself
});

test('a word replaced by a suggestion counts like a typed one', () => {
  const t = S.createTracker();
  const type = (s) => [...s].flatMap((c) => t.char(c));
  assert.deepEqual(type('teh'), []);
  assert.deepEqual(t.replaced('the'), []);
  assert.equal(t.word(), '');
  assert.deepEqual(type('end, so'), ['the', 'end']);
  assert.deepEqual(t.replaced('some'), ['some']);
});

test('words typed before learning was turned on are not learned', () => {
  const t = S.createTracker();
  const type = (s) => [...s].flatMap((c) => t.char(c));
  assert.deepEqual(type('correct horse sta'), []);
  t.dropHeld();
  assert.equal(t.word(), 'sta');
  assert.deepEqual(type('ple, '), ['staple']);
});

test('a word that is also a property name of every object', () => {
  const l = S.learn({}, 'constructor');
  assert.equal(l.constructor.n, 1);
  assert.equal(S.suggest(S.parseDict('the\t100\nconstructed\t5\n'), 'constructe', {})[0].word, 'constructed');
  // in the dictionary, its place does not depend on what every object has
  assert.equal(S.suggest(S.parseDict('constructor\t60\nconstructors\t50\n'), 'constructo', {})[0].word, 'constructor');
  assert.equal(S.isKnown(S.parseDict('the\t100\n'), 'constructor', {}), false);
});

// ---- the quality of the English dictionary ----

function loadDict() {
  const dir = path.join(__dirname, '..', 'dict');
  const files = fs.existsSync(dir) ? fs.readdirSync(dir).filter((f) => /^en\.[0-9a-f]{16}\.txt$/.test(f)) : [];
  assert.equal(files.length, 1, 'one English dictionary in web/dict');
  return { name: files[0], dict: S.parseDict(fs.readFileSync(path.join(dir, files[0]), 'utf8')) };
}

// the share of mistakes for which the intended word is among the three suggestions
function top3(dict, pairs) {
  let hit = 0;
  const misses = [];
  for (const [typo, want] of pairs) {
    if (words(S.suggest(dict, typo)).includes(want)) hit++;
    else misses.push(typo);
  }
  return { rate: hit / pairs.length, misses };
}

test('the English dictionary: its name matches its content, its size', () => {
  const { name, dict } = loadDict();
  const crypto = require('node:crypto');
  const b = fs.readFileSync(path.join(__dirname, '..', 'dict', name));
  assert.equal(crypto.createHash('sha256').update(b).digest('hex').slice(0, 16), name.slice(3, 19));
  assert.ok(dict.size > 40000 && dict.size < 100000, `words: ${dict.size}`);
  assert.ok(b.length < 1.5e6, `bytes: ${b.length}`);
  for (const w of ['the', 'I', "don't", 'Monday', 'keyboard']) assert.ok(dict.byLower.has(w.toLowerCase()), w);
});

test('quality: the fixed list of typing mistakes', () => {
  const { dict } = loadDict();
  const pairs = fs.readFileSync(path.join(__dirname, 'typos-en.txt'), 'utf8').split('\n')
    .filter((l) => l && !l.startsWith('#')).map((l) => l.split(' '));
  assert.ok(pairs.length >= 150);
  const t0 = Date.now();
  const r = top3(dict, pairs);
  const ms = (Date.now() - t0) / pairs.length;
  console.log(`# fixed list: ${pairs.length} mistakes, intended word in the top 3: ${(r.rate * 100).toFixed(1)}%, ${ms.toFixed(1)} ms each; missed: ${r.misses.join(' ')}`);
  assert.ok(r.rate >= 0.85, `top 3: ${r.rate}`);
});

test('quality: mistakes made by rule from the most common words', () => {
  const { dict } = loadDict();
  // the 1500 most common lower-case words of four letters or more; one mistake each by a fixed rule (no randomness):
  // a key next to the intended one, a dropped letter, two letters swapped, a doubled letter
  const NEAR = { a: 's', b: 'v', c: 'x', d: 's', e: 'r', f: 'd', g: 'f', h: 'j', i: 'o', j: 'k', k: 'l', l: 'k', m: 'n', n: 'm',
    o: 'p', p: 'o', q: 'w', r: 't', s: 'a', t: 'r', u: 'y', v: 'c', w: 'e', x: 'z', y: 'u', z: 'x' };
  const common = [...dict.byLower.values()].map((l) => l[0]).filter((e) => /^[a-z]{4,}$/.test(e.w))
    .sort((p, q) => q.s - p.s || (p.w < q.w ? -1 : 1)).slice(0, 1500);
  const pairs = [];
  common.forEach((e, i) => {
    const w = e.w, k = 1 + (i % (w.length - 2)); // a position inside the word
    let typo;
    switch (i % 4) {
      case 0: typo = w.slice(0, k) + NEAR[w[k]] + w.slice(k + 1); break;
      case 1: typo = w.slice(0, k) + w.slice(k + 1); break;
      case 2: typo = w.slice(0, k) + w[k + 1] + w[k] + w.slice(k + 2); break;
      default: typo = w.slice(0, k) + w[k] + w.slice(k);
    }
    if (typo !== w && !dict.byLower.has(typo)) pairs.push([typo, w]);
  });
  const r = top3(dict, pairs);
  console.log(`# by rule: ${pairs.length} mistakes, intended word in the top 3: ${(r.rate * 100).toFixed(1)}%`);
  assert.ok(r.rate >= 0.8, `top 3: ${r.rate}`);
});
