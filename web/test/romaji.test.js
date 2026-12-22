// Unit tests for the romaji composer of the own keyboard's Japanese input (web/romaji.js, J1).
// Run: node --test web/test/romaji.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const R = require('../romaji.js');

function typed(s, flush) {
  const c = R.createComposer();
  for (const ch of s) c.input(ch);
  if (flush) c.flush();
  return c.reading();
}

test('plain syllables, the small kana and the long vowel mark', () => {
  assert.equal(typed('nihongo'), 'にほんご');
  assert.equal(typed('konnichiha'), 'こんにちは');
  assert.equal(typed('arigatou'), 'ありがとう');
  assert.equal(typed('kyouha'), 'きょうは');
  assert.equal(typed('shashin'), 'しゃしn');
  assert.equal(typed('shashin', true), 'しゃしん');
  assert.equal(typed('ko-hi-'), 'こーひー');
  assert.equal(typed('fairu'), 'ふぁいる');
  assert.equal(typed('pasuwa-do'), 'ぱすわーど');
  assert.equal(typed('xtuxa'), 'っぁ');
  assert.equal(typed('thi-'), 'てぃー');
  assert.equal(typed('tsukue'), 'つくえ');
  assert.equal(typed('jidousha'), 'じどうしゃ');
});

test('ん: nn, n\' and n before a consonant; っ: a doubled consonant', () => {
  assert.equal(typed('kanji'), 'かんじ');
  assert.equal(typed('minna'), 'みんな');
  assert.equal(typed('kannkei'), 'かんけい');
  assert.equal(typed('nihonn', true), 'にほん');
  assert.equal(typed('nihonn'), 'にほん'); // shown as ん before the next letter
  assert.equal(typed('honnyaku'), 'ほんやく');
  assert.equal(typed('honnya'), 'ほんや');
  assert.equal(typed("hon'ya"), 'ほんや');
  assert.equal(typed('honya'), 'ほにゃ');
  assert.equal(typed('shinbun'), 'しんぶn');
  assert.equal(typed('kitte'), 'きって');
  assert.equal(typed('zasshi'), 'ざっし');
  assert.equal(typed('matcha'), 'まtちゃ'); // "tc" is not a doubled consonant (Hepburn's "tch" is not supported)
  assert.equal(typed('kka'), 'っか');
});

test('punctuation and other characters, upper case, Backspace and reset', () => {
  assert.equal(typed('hai,sou.'), 'はい、そう。');
  assert.equal(typed('nani?'), 'なに？');
  assert.equal(typed('NIHON', true), 'にほん');
  assert.equal(typed('ver2'), 'ゔぇr2');
  const c = R.createComposer();
  for (const ch of 'kya') c.input(ch);
  assert.equal(c.reading(), 'きゃ');
  c.back();
  assert.equal(c.reading(), 'ky');
  c.back();
  c.back();
  assert.equal(c.reading(), '');
  assert.ok(c.empty());
  c.reset('ほんご');
  c.back();
  assert.equal(c.reading(), 'ほん');
  c.input('w');
  c.input('a');
  assert.equal(c.reading(), 'ほんわ');
});

test('learned pairs: counted, the last used last, only hiragana readings, at most PAIRS_MAX', () => {
  let p = {};
  p = R.learnPair(p, 'きしゃ', '記者');
  p = R.learnPair(p, 'きしゃ', '汽車');
  assert.deepEqual(R.learnedTexts(p, 'きしゃ'), ['汽車', '記者']); // as often: the last used first
  p = R.learnPair(p, 'きしゃ', '記者');
  assert.deepEqual(R.learnedTexts(p, 'きしゃ'), ['記者', '汽車']);
  assert.deepEqual(R.learnedTexts(p, 'きし'), []);
  for (const [r, t] of [['abc', 'abc'], ['きしゃ2', '記者2'], ['', '記'], ['きしゃ', ''], ['き'.repeat(25), '木'], ['き', 'a\tb'], ['はい。', 'はい。']]) {
    assert.deepEqual(R.learnPair(p, r, t), p, `${r} ${t}`);
  }
  assert.deepEqual(R.parsePairs(JSON.stringify(p)), p);
  assert.deepEqual(R.parsePairs('{"x\\ty":1,"\u304d":2,"\u304d\\t\u6728":0,"\u304d\\t\u6c17":"a","\u304d\\t\u9ec4":2.7}'), { 'き\t黄': 2 });
  for (const bad of ['', 'x', '[]', 'null', '1']) assert.deepEqual(R.parsePairs(bad), {});
  let many = R.learnPair(R.learnPair({}, 'よく', '良く'), 'よく', '良く');
  for (let i = 0; i < R.PAIRS_MAX + 5; i++) many = R.learnPair(many, 'あ', 'w' + i);
  assert.equal(Object.keys(many).length, R.PAIRS_MAX);
  assert.equal(many['よく\t良く'], 2); // used more often: kept
  assert.equal(many['あ\tw0'], undefined);
  assert.equal(many['あ\tw' + (R.PAIRS_MAX + 4)], 1);
});

test('learned pairs come first among the candidates', () => {
  const cands = [{ t: '私は', n: 4 }, { t: 'わたしは', n: 4 }, { t: '渡し', n: 3 }];
  const p = R.learnPair(R.learnPair({}, 'わたしは', '渡しは'), 'わたし', '私');
  assert.deepEqual(R.rankPairs(cands, 'わたしは', {}, 0, 3, 16), cands);
  assert.deepEqual(R.rankPairs(cands, 'わたしは', p, 0, 3, 16),
    [{ t: '渡しは', n: 4 }, { t: '私は', n: 4 }, { t: 'わたしは', n: 4 }, { t: '私', n: 3 }, { t: '渡し', n: 3 }]);
  // with the first phrase moved to 3 characters, the pair for those comes first
  assert.deepEqual(R.rankPairs([{ t: '渡し', n: 3 }, { t: '私', n: 3 }], 'わたしは', p, 3, 3, 16), [{ t: '私', n: 3 }, { t: '渡し', n: 3 }]);
  assert.equal(R.rankPairs(cands, 'わたしは', p, 0, 3, 2).length, 2);
});

test('the reading on the strip: the end of a long one; both sides of a moved phrase end', () => {
  assert.equal(R.readingView('にほんご', 0), 'にほんご');
  assert.equal(R.readingView('あいうえおかきくけこさ', 0), '…うえおかきくけこさ');
  assert.equal(R.readingView('にほんご', 3), 'にほん|ご');
  assert.equal(R.readingView('にほんご', 4), 'にほんご|');
  assert.equal(R.readingView('あいうえおかきくけこさ', 2), 'あい|うえおかきくけこ…');
  assert.equal(R.readingView('あいうえおかきくけこさしす', 8), '…えおかきく|けこさし…');
  assert.equal(R.readingView('あいうえおかきくけこさ', 11), '…うえおかきくけこさ|');
});
