package conv

import (
	"fmt"
	"strings"
)

// Where the first phrase (bunsetsu) of a conversion ends (J3, added 2026-12-23): its first word and the particles,
// auxiliaries, suffixes and punctuation after it. The dictionary file keeps the part-of-speech ids of Mozc's id.def
// but not their names, so the ids that follow a word are listed here; cmd/dict-ja checks the list against id.def when
// it builds a dictionary. A dictionary with another number of ids (the ones of the tests) has one word per phrase.
const posCount = 2672 // the ids of id.def (0 to 2671)

type posRange struct {
	from, to uint16
	name     string // the start of the part of speech in id.def
}

// the parts of speech that belong to the phrase before them
var followers = []posRange{
	{29, 267, "助動詞,"},
	{268, 433, "助詞,"},
	{434, 576, "動詞,接尾,"},
	{857, 1840, "動詞,非自立,"},
	{1936, 2039, "名詞,接尾,"},
	{2040, 2041, "名詞,接尾可能,"},
	{2196, 2390, "形容詞,接尾,"},
	{2473, 2590, "形容詞,非自立,"},
	{2644, 2644, "記号,一般,"},
	{2645, 2654, "記号,句点,"},
	{2655, 2655, "記号,括弧閉,"},
	{2657, 2658, "記号,読点,"},
}

// words that take the next word into their phrase: a prefix (お + 茶), an opening bracket
var leaders = []posRange{
	{2596, 2642, "接頭詞,"},
	{2656, 2656, "記号,括弧開,"},
}

// a noun that becomes a verb with する (勉強 + する), する itself, and numbers (二 + 十)
var (
	suruNoun = posRange{1841, 1849, "名詞,サ変接続,"}
	suruVerb = posRange{627, 638, "動詞,自立,*,*,サ変・スル,"}
	number   = posRange{2043, 2055, "名詞,数,"}
)

func (r posRange) has(id uint16) bool { return id >= r.from && id <= r.to }

func inAny(rs []posRange, id uint16) bool {
	for _, r := range rs {
		if r.has(id) {
			return true
		}
	}
	return false
}

// joins reports whether a word with left id next belongs to the phrase of the word before it (right id prev).
func (d *Dict) joins(prev, next uint16) bool {
	if d.n != posCount {
		return false
	}
	return inAny(followers, next) || inAny(leaders, prev) ||
		(suruNoun.has(prev) && suruVerb.has(next)) || (number.has(prev) && number.has(next))
}

// CheckPOS checks one line of id.def against the lists above.
func CheckPOS(id int, pos string) error {
	all := append(append([]posRange{suruNoun, suruVerb, number}, followers...), leaders...)
	for _, r := range all {
		if in := id >= int(r.from) && id <= int(r.to); in != strings.HasPrefix(pos, r.name) {
			return fmt.Errorf("id %d is %q, but internal/conv has %s as %d to %d", id, pos, r.name, r.from, r.to)
		}
	}
	if id >= posCount {
		return fmt.Errorf("id %d: internal/conv knows ids below %d", id, posCount)
	}
	return nil
}
