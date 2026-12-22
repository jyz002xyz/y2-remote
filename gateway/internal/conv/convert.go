package conv

import (
	"sort"
	"unicode/utf8"
)

const (
	// MaxReading is the longest reading converted, in characters.
	MaxReading = 64
	// MaxCandidates is the most candidates returned.
	MaxCandidates = 16
	// beam is how many partial paths are kept at each position.
	beam = 16
	// whole is how many conversions of the whole reading are returned.
	whole = 6
	// phrasePaths is how many ways to write a given first phrase come from the paths (the rest are single words).
	phrasePaths = 8
	// costs of one character not in the dictionary: hiragana (a word should cover it) and anything else (digits,
	// Latin letters and symbols, which stay as they are)
	unknownKana  = 10000
	unknownOther = 2000
)

// Candidate is one way to write the reading, or its first N characters.
type Candidate struct {
	Text string `json:"t"`
	N    int    `json:"n"` // how many characters of the reading it covers (the rest stays to convert)
}

type node struct {
	cost     int32
	lid, rid uint16
	prev     *node
	text     string
	first    int // where the path's first word ends (characters)
	end      int // where this word ends
}

// Convert returns candidates for a reading in hiragana (other characters pass through): first the best ways to write
// the whole reading, then other words for its first word (covering fewer characters), then the reading in hiragana and
// in katakana. A reading longer than MaxReading is not converted.
func (d *Dict) Convert(reading string) []Candidate {
	return d.ConvertAt(reading, 0).Candidates
}

// Result is a conversion.
type Result struct {
	Candidates []Candidate
	End        int            // where the first phrase ends (characters)
	Rest       map[int]string // the best way to write what follows a candidate that covers that many characters
}

// ConvertAt is Convert with the end of the first phrase given (J3): with split 0 the candidates are those of Convert,
// and End is where the first phrase of the best one ends; with split 1 to the reading's length no word crosses that
// position, all candidates are ways to write the first split characters, and End is split. No candidates: not
// converted.
func (d *Dict) ConvertAt(reading string, split int) (res Result) {
	if reading == "" || !utf8.ValidString(reading) || utf8.RuneCountInString(reading) > MaxReading ||
		split < 0 || split > utf8.RuneCountInString(reading) {
		return Result{}
	}
	pos := make([]int, 0, len(reading)+1) // byte offset of each character
	for i := range reading {
		pos = append(pos, i)
	}
	L := len(pos)
	pos = append(pos, len(reading))
	lat := make([][]*node, L+1)
	lat[0] = []*node{{}}
	for i := 0; i < L; i++ {
		lat[i] = prune(lat[i])
		if len(lat[i]) == 0 {
			continue
		}
		last := L
		if i < split {
			last = split
		}
		for j := i + 1; j <= last; j++ {
			k := reading[pos[i]:pos[j]]
			if len(k) > d.maxKey {
				break
			}
			idx, more := d.lookup(k)
			if idx >= 0 {
				for e := d.entOff[idx]; e < d.entOff[idx+1]; e++ {
					en := &d.ents[e]
					w := d.text(en)
					for _, p := range lat[i] {
						lat[j] = append(lat[j], d.step(p, en.lid, en.rid, int32(en.cost), w, j))
					}
				}
			}
			if !more {
				break
			}
		}
		r, _ := utf8.DecodeRuneInString(reading[pos[i]:])
		uc := int32(unknownOther)
		if isHiragana(r) {
			uc = unknownKana
		}
		for _, p := range lat[i] {
			lat[i+1] = append(lat[i+1], d.step(p, d.unknown, d.unknown, uc, string(r), i+1))
		}
	}
	ends := lat[L]
	for _, p := range ends {
		p.cost += int32(d.conn[int(p.rid)*d.n])
	}
	sort.SliceStable(ends, func(a, b int) bool { return ends[a].cost < ends[b].cost })
	out := make([]Candidate, 0, MaxCandidates)
	seen := map[Candidate]bool{}
	add := func(c Candidate) {
		if len(out) < MaxCandidates && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if split > 0 {
		d.firstPhrase(lat[split], ends, reading[:pos[split]], split, add)
		return Result{Candidates: out, End: split, Rest: restAfter(ends, split)}
	}
	for _, p := range ends {
		if len(out) == whole {
			break
		}
		add(Candidate{Text: p.text, N: L})
	}
	if len(ends) > 0 && ends[0].first < L {
		f := ends[0].first
		for _, w := range d.words(reading[:pos[f]]) {
			add(Candidate{Text: w, N: f})
		}
	}
	add(Candidate{Text: reading, N: L})
	add(Candidate{Text: Katakana(reading), N: L})
	if len(ends) == 0 { // (cannot be: every character has a word of its own at least)
		return Result{Candidates: out, End: L}
	}
	end := d.phraseEnd(ends[0])
	return Result{Candidates: out, End: end, Rest: restAfter(ends, ends[0].first, end)}
}

// restAfter returns what the best path writes after each of the positions (ends of its words), leaving out the end.
func restAfter(ends []*node, at ...int) map[int]string {
	out := map[int]string{}
	if len(ends) == 0 {
		return out
	}
	for p := ends[0]; p.prev != nil; p = p.prev {
		for _, n := range at {
			if p.end == n && p != ends[0] {
				out[n] = ends[0].text[len(p.text):]
			}
		}
	}
	return out
}

// firstPhrase adds the ways to write the first phrase (reading, n characters): the one of the best path first, then
// those of the paths that end where it does (at), by how well they go with what follows it on the best path, then the
// dictionary's other words for the reading, then the reading in hiragana and in katakana. ends: the whole paths, best
// first.
func (d *Dict) firstPhrase(at, ends []*node, reading string, n int, add func(Candidate)) {
	next := 0 // the left id of the word after the phrase (0: the end)
	if len(ends) > 0 {
		p := ends[0]
		for ; p.end > n; p = p.prev {
			next = int(p.lid)
		}
		add(Candidate{Text: p.text, N: n})
	}
	at = append([]*node(nil), at...)
	follow := func(p *node) int32 { return p.cost + int32(d.conn[int(p.rid)*d.n+next]) }
	if len(ends) > 0 && ends[0].end == n { // the phrase is the whole reading: the costs have the end in them already
		follow = func(p *node) int32 { return p.cost }
	}
	sort.SliceStable(at, func(a, b int) bool { return follow(at[a]) < follow(at[b]) })
	paths := map[string]bool{}
	for _, p := range at {
		if len(paths) == phrasePaths {
			break
		}
		paths[p.text] = true
		add(Candidate{Text: p.text, N: n})
	}
	words := d.words(reading)
	if len(words) > MaxCandidates-phrasePaths-3 { // room for the two below
		words = words[:MaxCandidates-phrasePaths-3]
	}
	for _, w := range words {
		add(Candidate{Text: w, N: n})
	}
	add(Candidate{Text: reading, N: n})
	add(Candidate{Text: Katakana(reading), N: n})
}

// words returns the dictionary's words for exactly this reading, the likeliest at the start of a sentence first.
func (d *Dict) words(reading string) []string {
	idx, _ := d.lookup(reading)
	if idx < 0 {
		return nil
	}
	type alt struct {
		c int32
		t string
	}
	var alts []alt
	for e := d.entOff[idx]; e < d.entOff[idx+1]; e++ {
		en := &d.ents[e]
		alts = append(alts, alt{int32(d.conn[en.lid]) + int32(en.cost), d.text(en)})
	}
	sort.SliceStable(alts, func(a, b int) bool { return alts[a].c < alts[b].c })
	out := make([]string, 0, len(alts))
	seen := map[string]bool{}
	for _, a := range alts {
		if !seen[a.t] {
			seen[a.t] = true
			out = append(out, a.t)
		}
	}
	return out
}

// phraseEnd returns where the first phrase of a path ends (characters).
func (d *Dict) phraseEnd(p *node) int {
	var words []*node // the path's words, last first
	for ; p.prev != nil; p = p.prev {
		words = append(words, p)
	}
	i := len(words) - 1
	for i > 0 && d.joins(words[i].rid, words[i-1].lid) {
		i--
	}
	return words[i].end
}

func (d *Dict) step(p *node, lid, rid uint16, cost int32, w string, end int) *node {
	n := &node{cost: p.cost + int32(d.conn[int(p.rid)*d.n+int(lid)]) + cost, lid: lid, rid: rid, prev: p, text: p.text + w, first: p.first, end: end}
	if p.prev == nil {
		n.first = end
	}
	return n
}

// prune keeps the best paths ending at one position: one per text and right id, at most beam.
func prune(ns []*node) []*node {
	if len(ns) <= 1 {
		return ns
	}
	sort.SliceStable(ns, func(a, b int) bool { return ns[a].cost < ns[b].cost })
	type key struct {
		t string
		r uint16
	}
	seen := make(map[key]bool, len(ns))
	out := ns[:0]
	for _, n := range ns {
		k := key{n.text, n.rid}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, n)
		if len(out) == beam {
			break
		}
	}
	return out
}

func isHiragana(r rune) bool { return r >= 0x3041 && r <= 0x309f }

// Katakana returns s with hiragana changed to katakana.
func Katakana(s string) string {
	b := []rune(s)
	for i, r := range b {
		if r >= 0x3041 && r <= 0x3096 {
			b[i] = r + 0x60
		}
	}
	return string(b)
}
