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
	cost  int32
	rid   uint16
	prev  *node
	text  string
	first int // where the path's first word ends (characters)
}

// Convert returns candidates for a reading in hiragana (other characters pass through): first the best ways to write
// the whole reading, then other words for its first word (covering fewer characters), then the reading in hiragana and
// in katakana. A reading longer than MaxReading is not converted.
func (d *Dict) Convert(reading string) []Candidate {
	if reading == "" || !utf8.ValidString(reading) || utf8.RuneCountInString(reading) > MaxReading {
		return nil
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
		for j := i + 1; j <= L; j++ {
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
	for _, p := range ends {
		if len(out) == whole {
			break
		}
		add(Candidate{Text: p.text, N: L})
	}
	if len(ends) > 0 && ends[0].first < L {
		f := ends[0].first
		if idx, _ := d.lookup(reading[:pos[f]]); idx >= 0 {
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
			for _, a := range alts {
				add(Candidate{Text: a.t, N: f})
			}
		}
	}
	add(Candidate{Text: reading, N: L})
	add(Candidate{Text: Katakana(reading), N: L})
	return out
}

func (d *Dict) step(p *node, lid, rid uint16, cost int32, w string, end int) *node {
	n := &node{cost: p.cost + int32(d.conn[int(p.rid)*d.n+int(lid)]) + cost, rid: rid, prev: p, text: p.text + w, first: p.first}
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
