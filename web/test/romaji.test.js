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
