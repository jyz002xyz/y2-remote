// Package conv converts a kana reading to Japanese text (kana-kanji conversion) for the client's own keyboard
// (J1, added 2026-12-22): the page sends the reading being composed, the gateway returns candidates, the page commits
// the chosen one as TEXT. It runs in the gateway so that it works the same with any host (a Windows host without a
// Japanese input method included) and so that the page does not download the dictionary.
//
// The dictionary is built from Mozc's open-source dictionary (scripts/dict-ja/build.sh, gateway/cmd/dict-ja; the
// license is web/dict/LICENSE-mozc-dictionary.txt and NOTICE). It is a file named ja.<16 hex>.bin next to the web
// files, the hex being the start of its SHA-256; it is checked against the name before it is read. The page never
// gets it (the gateway serves only the web files it lists).
//
// Nothing of a reading or of the candidates is logged or kept.
package conv

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Magic starts the file (after gzip).
const Magic = "Y2JA0001"

// MaxFileBytes is the most a dictionary file may be.
const MaxFileBytes = 64 << 20

// NameRE is the shape of a dictionary file's name.
var NameRE = regexp.MustCompile(`^ja\.([0-9a-f]{16})\.bin$`)

// entry is one word: its part-of-speech ids on the left and the right, its cost and its text.
type entry struct {
	lid, rid uint16
	cost     int16
	slen     uint16
	soff     uint32
}

// Dict is a loaded dictionary.
type Dict struct {
	n       int     // the connection matrix is n x n
	conn    []int16 // conn[rid*n+lid]: the cost of a word with left id lid after one with right id rid
	unknown uint16  // the part-of-speech id used for a character not in the dictionary
	keys    string  // the readings, sorted, one after another
	keyOff  []uint32
	entOff  []uint32 // the entries of key i are ents[entOff[i]:entOff[i+1]]
	ents    []entry
	surf    string
	maxKey  int // the longest reading in bytes
}

// Words is the number of entries.
func (d *Dict) Words() int { return len(d.ents) }

// Find returns the newest dictionary file in dir ("" when there is none).
func Find(dir string) (string, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	var best string
	var bestTime int64
	for _, de := range des {
		if !NameRE.MatchString(de.Name()) || !de.Type().IsRegular() {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue
		}
		if t := fi.ModTime().UnixNano(); best == "" || t > bestTime || (t == bestTime && de.Name() > filepath.Base(best)) {
			best, bestTime = filepath.Join(dir, de.Name()), t
		}
	}
	return best, nil
}

// Load reads a dictionary file after checking its content against its name (SHA-256). A link is refused.
func Load(path string) (*Dict, error) {
	m := NameRE.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return nil, fmt.Errorf("dictionary: unexpected name %q", filepath.Base(path))
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("dictionary: %s is not a regular file", filepath.Base(path))
	}
	if fi.Size() > MaxFileBytes {
		return nil, fmt.Errorf("dictionary: %s is too large", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:8]) != m[1] {
		return nil, fmt.Errorf("dictionary: %s does not match its name", filepath.Base(path))
	}
	return Parse(data)
}

// Parse reads a dictionary (the file's bytes, gzip).
func Parse(data []byte) (*Dict, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("dictionary: %w", err)
	}
	r := bufio.NewReaderSize(zr, 1<<16)
	magic := make([]byte, len(Magic))
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != Magic {
		return nil, errors.New("dictionary: not a dictionary file")
	}
	var hdr struct {
		N, Unknown uint16
		Keys, Ents uint32
	}
	if err := binary.Read(r, binary.LittleEndian, &hdr); err != nil {
		return nil, fmt.Errorf("dictionary: %w", err)
	}
	if hdr.N == 0 || hdr.Unknown >= hdr.N || hdr.Keys == 0 || hdr.Ents < hdr.Keys || hdr.Ents > 4<<20 {
		return nil, errors.New("dictionary: bad header")
	}
	d := &Dict{n: int(hdr.N), unknown: hdr.Unknown}
	d.conn = make([]int16, d.n*d.n)
	if err := binary.Read(r, binary.LittleEndian, d.conn); err != nil {
		return nil, fmt.Errorf("dictionary: connection costs: %w", err)
	}
	var keys, surf strings.Builder
	d.keyOff = make([]uint32, 0, hdr.Keys+1)
	d.entOff = make([]uint32, 0, hdr.Keys+1)
	d.ents = make([]entry, 0, hdr.Ents)
	prev := ""
	for i := uint32(0); i < hdr.Keys; i++ {
		key, err := readString(r)
		if err != nil {
			return nil, err
		}
		if key == "" || (i > 0 && key <= prev) {
			return nil, errors.New("dictionary: readings are not sorted")
		}
		prev = key
		d.keyOff = append(d.keyOff, uint32(keys.Len()))
		d.entOff = append(d.entOff, uint32(len(d.ents)))
		keys.WriteString(key)
		d.maxKey = max(d.maxKey, len(key))
		cnt, err := binary.ReadUvarint(r)
		if err != nil || cnt == 0 || uint64(len(d.ents))+cnt > uint64(hdr.Ents) {
			return nil, errors.New("dictionary: bad entry count")
		}
		for j := uint64(0); j < cnt; j++ {
			var e struct {
				L, R uint16
				C    int16
			}
			if err := binary.Read(r, binary.LittleEndian, &e); err != nil {
				return nil, fmt.Errorf("dictionary: %w", err)
			}
			if int(e.L) >= d.n || int(e.R) >= d.n {
				return nil, errors.New("dictionary: bad part-of-speech id")
			}
			s, err := readString(r)
			if err != nil {
				return nil, err
			}
			if s == "" {
				s = key // the text is the reading itself
			}
			if len(s) > 0xffff {
				return nil, errors.New("dictionary: text too long")
			}
			d.ents = append(d.ents, entry{lid: e.L, rid: e.R, cost: e.C, slen: uint16(len(s)), soff: uint32(surf.Len())})
			surf.WriteString(s)
		}
	}
	if uint32(len(d.ents)) != hdr.Ents {
		return nil, errors.New("dictionary: entry count does not match")
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return nil, errors.New("dictionary: data after the end")
	}
	d.keyOff = append(d.keyOff, uint32(keys.Len()))
	d.entOff = append(d.entOff, uint32(len(d.ents)))
	d.keys, d.surf = keys.String(), surf.String()
	return d, nil
}

func readString(r *bufio.Reader) (string, error) {
	n, err := binary.ReadUvarint(r)
	if err != nil || n > 1024 {
		return "", errors.New("dictionary: bad string")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", fmt.Errorf("dictionary: %w", err)
	}
	return string(b), nil
}

func (d *Dict) key(i int) string { return d.keys[d.keyOff[i]:d.keyOff[i+1]] }

func (d *Dict) text(e *entry) string { return d.surf[e.soff : e.soff+uint32(e.slen)] }

// lookup returns the index of the reading k, and whether some reading starts with k.
func (d *Dict) lookup(k string) (idx int, prefix bool) {
	nk := len(d.keyOff) - 1
	i := sort.Search(nk, func(i int) bool { return d.key(i) >= k })
	if i == nk {
		return -1, false
	}
	ki := d.key(i)
	if ki == k {
		return i, true
	}
	return -1, strings.HasPrefix(ki, k)
}

// Writer builds a dictionary file (gateway/cmd/dict-ja). Entries may be added in any order.
type Writer struct {
	N, Unknown int
	Conn       []int16
	words      map[string][]wentry
}

type wentry struct {
	l, r uint16
	c    int16
	s    string
}

// Add adds a word.
func (w *Writer) Add(reading string, lid, rid, cost int, text string) error {
	if reading == "" || text == "" || lid < 0 || rid < 0 || lid >= w.N || rid >= w.N ||
		lid > math.MaxUint16 || rid > math.MaxUint16 || cost < math.MinInt16 || cost > math.MaxInt16 {
		return fmt.Errorf("bad word %q", reading)
	}
	if w.words == nil {
		w.words = map[string][]wentry{}
	}
	w.words[reading] = append(w.words[reading], wentry{uint16(lid), uint16(rid), int16(cost), text})
	return nil
}

// Bytes returns the file's content (gzip, the same bytes for the same words).
func (w *Writer) Bytes() ([]byte, error) {
	if w.N <= 0 || w.N > 0xffff || len(w.Conn) != w.N*w.N || w.Unknown < 0 || w.Unknown >= w.N {
		return nil, errors.New("bad connection matrix")
	}
	keys := make([]string, 0, len(w.words))
	ents := 0
	for k, v := range w.words {
		keys = append(keys, k)
		ents += len(v)
		sort.SliceStable(v, func(i, j int) bool {
			if v[i].c != v[j].c {
				return v[i].c < v[j].c
			}
			if v[i].s != v[j].s {
				return v[i].s < v[j].s
			}
			if v[i].l != v[j].l {
				return v[i].l < v[j].l
			}
			return v[i].r < v[j].r
		})
	}
	sort.Strings(keys)
	if w.N > math.MaxUint16 || w.Unknown > math.MaxUint16 || len(keys) > math.MaxUint32 || ents > math.MaxUint32 {
		return nil, errors.New("too many words")
	}
	var raw bytes.Buffer
	raw.WriteString(Magic)
	hdr := struct {
		N, Unknown uint16
		Keys, Ents uint32
	}{uint16(w.N), uint16(w.Unknown), uint32(len(keys)), uint32(ents)}
	_ = binary.Write(&raw, binary.LittleEndian, hdr)
	_ = binary.Write(&raw, binary.LittleEndian, w.Conn)
	var tmp [binary.MaxVarintLen64]byte
	putString := func(s string) {
		raw.Write(tmp[:binary.PutUvarint(tmp[:], uint64(len(s)))])
		raw.WriteString(s)
	}
	for _, k := range keys {
		putString(k)
		v := w.words[k]
		raw.Write(tmp[:binary.PutUvarint(tmp[:], uint64(len(v)))])
		for _, e := range v {
			_ = binary.Write(&raw, binary.LittleEndian, struct {
				L, R uint16
				C    int16
			}{e.l, e.r, e.c})
			if e.s == k {
				putString("")
			} else {
				putString(e.s)
			}
		}
	}
	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// FileName is the name a dictionary file with this content gets.
func FileName(data []byte) string {
	sum := sha256.Sum256(data)
	return "ja." + hex.EncodeToString(sum[:8]) + ".bin"
}
