package conv

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"testing"
	"time"
)

// a small dictionary: ids 0 (BOS/EOS), 1 (noun), 2 (particle), 3 (unknown)
func smallDict(t *testing.T) *Dict {
	t.Helper()
	n := 4
	cm := make([]int16, n*n)
	for i := range cm {
		cm[i] = 100
	}
	cm[1*n+2] = 0 // a particle after a noun is cheap
	cm[2*n+1] = 0
	w := &Writer{N: n, Unknown: 3, Conn: cm}
	for _, x := range []struct {
		r    string
		l, c int
		s    string
	}{
		{"わたし", 1, 3000, "私"}, {"わたし", 1, 3500, "渡し"}, {"わたし", 1, 4000, "わたし"},
		{"は", 2, 500, "は"}, {"は", 1, 6000, "歯"}, {"にほん", 1, 3000, "日本"}, {"にほんご", 1, 3000, "日本語"},
		{"ご", 1, 5000, "語"}, {"です", 2, 800, "です"},
	} {
		if err := w.Add(x.r, x.l, x.l, x.c, x.s); err != nil {
			t.Fatal(err)
		}
	}
	data, err := w.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := w.Bytes()
	if FileName(data) != FileName(again) {
		t.Fatal("the same words gave different files")
	}
	d, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestConvertSmall(t *testing.T) {
	d := smallDict(t)
	got := d.Convert("わたしはにほんごです")
	if len(got) == 0 || got[0].Text != "私は日本語です" || got[0].N != 10 {
		t.Fatalf("first candidate: %+v", got)
	}
	// the first word's other ways cover only it; the hiragana and the katakana are there
	var first, hira, kata bool
	for _, c := range got {
		first = first || (c.Text == "渡し" && c.N == 3)
		hira = hira || c.Text == "わたしはにほんごです"
		kata = kata || c.Text == "ワタシハニホンゴデス"
	}
	if !first || !hira || !kata {
		t.Fatalf("candidates %+v", got)
	}
	// characters not in the dictionary pass through
	if got := d.Convert("にほん2"); got[0].Text != "日本2" {
		t.Fatalf("with a digit: %+v", got)
	}
	if d.Convert("") != nil || d.Convert(strings.Repeat("あ", MaxReading+1)) != nil || d.Convert("\xff") != nil {
		t.Fatal("an empty, too long or invalid reading was converted")
	}
	if len(d.Convert(strings.Repeat("あ", MaxReading))) == 0 {
		t.Fatal("the longest reading was not converted")
	}
}

func TestParseRefusesBadData(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("not gzip"), gz(t, Magic), gz(t, "Y2JA0002 and more")} {
		if _, err := Parse(data); err == nil {
			t.Fatalf("%q was read", data)
		}
	}
}

// gz returns s compressed (a stream that is not a whole dictionary)
func gz(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The dictionary file is checked against its name, and a link is refused.
func TestLoadChecksName(t *testing.T) {
	n := 1
	w := &Writer{N: n, Unknown: 0, Conn: []int16{0}}
	if err := w.Add("あ", 0, 0, 1, "亜"); err != nil {
		t.Fatal(err)
	}
	data, err := w.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	good := filepath.Join(dir, FileName(data))
	if err := os.WriteFile(good, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(good); err != nil {
		t.Fatal(err)
	}
	if p, err := Find(dir); err != nil || p != good {
		t.Fatalf("Find: %q %v", p, err)
	}
	bad := filepath.Join(dir, "ja.0000000000000000.bin")
	if err := os.WriteFile(bad, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Fatal("a file that does not match its name was read")
	}
	link := filepath.Join(t.TempDir(), FileName(data))
	if err := os.Symlink(good, link); err == nil {
		if _, err := Load(link); err == nil {
			t.Fatal("a link was read")
		}
	}
}

// realDict loads the dictionary in web/dict (skips when there is none).
func realDict(t testing.TB) *Dict {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "web", "dict")
	if p := os.Getenv("Y2_JA_DICT_DIR"); p != "" {
		dir = p
	}
	p, err := Find(dir)
	if err != nil || p == "" {
		t.Skipf("no Japanese dictionary in %s", dir)
	}
	d, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

type evalCase struct{ reading, want string }

func readEval(t *testing.T, path string, mozc bool) []evalCase {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []evalCase
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.Split(line, "\t")
		if mozc {
			// Mozc's evaluation.tsv: status, input, output, command, argument; "Conversion Expected" checks the first
			if len(p) >= 5 && p[3] == "Conversion Expected" {
				out = append(out, evalCase{p[1], p[4]})
			}
			continue
		}
		if len(p) == 2 {
			out = append(out, evalCase{p[0], p[1]})
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// score returns how many cases have the expected text first, and among the whole-reading candidates
func score(d *Dict, cases []evalCase) (top1, top5 int, misses []string) {
	for _, c := range cases {
		got := d.Convert(c.reading)
		var whole []string
		for _, g := range got {
			if g.N == len([]rune(c.reading)) {
				whole = append(whole, g.Text)
			}
		}
		if len(whole) > 0 && whole[0] == c.want {
			top1++
		}
		for i, w := range whole {
			if i < 5 && w == c.want {
				top5++
				break
			}
		}
		if len(whole) == 0 || whole[0] != c.want {
			first := ""
			if len(whole) > 0 {
				first = whole[0]
			}
			misses = append(misses, c.reading+" → "+first+" (want "+c.want+")")
		}
	}
	return
}

// The quality of the conversion with the real dictionary: the own list (testdata/ja-eval.tsv, readings and texts
// written for this project) must have the expected text first in at least 70 % and among the first five in at least
// 90 %. With Y2_MOZC_EVAL set to Mozc's evaluation.tsv (downloaded by scripts/dict-ja/eval.sh, not kept in the
// repository), its "Conversion Expected" cases are measured too.
func TestQuality(t *testing.T) {
	d := realDict(t)
	cases := readEval(t, filepath.Join("testdata", "ja-eval.tsv"), false)
	if len(cases) < 250 {
		t.Fatalf("only %d cases in the own list", len(cases))
	}
	top1, top5, misses := score(d, cases)
	t.Logf("own list: %d cases, first %d (%.1f%%), first five %d (%.1f%%)", len(cases), top1, pct(top1, len(cases)), top5, pct(top5, len(cases)))
	if os.Getenv("Y2_SHOW_MISSES") != "" {
		for _, m := range misses {
			t.Log("miss:", m)
		}
	}
	if pct(top1, len(cases)) < 70 || pct(top5, len(cases)) < 90 {
		t.Errorf("own list below 70 %% / 90 %%")
	}
	if p := os.Getenv("Y2_MOZC_EVAL"); p != "" {
		mc := readEval(t, p, true)
		m1, m5, _ := score(d, mc)
		t.Logf("Mozc's evaluation: %d cases, first %d (%.1f%%), first five %d (%.1f%%)", len(mc), m1, pct(m1, len(mc)), m5, pct(m5, len(mc)))
	}
}

func pct(a, b int) float64 { return 100 * float64(a) / float64(b) }

// How long a conversion takes and how much memory the loaded dictionary uses (reported, not checked: the numbers
// depend on the machine).
func TestSpeedAndMemory(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	t0 := time.Now()
	d := realDict(t)
	load := time.Since(t0)
	runtime.GC()
	runtime.ReadMemStats(&after)
	cases := readEval(t, filepath.Join("testdata", "ja-eval.tsv"), false)
	var ds []time.Duration
	all := time.Now()
	for _, c := range cases {
		s := time.Now()
		d.Convert(c.reading)
		ds = append(ds, time.Since(s))
	}
	avg := time.Since(all) / time.Duration(len(cases)) // also where the clock is coarse (Windows)
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	long := strings.Repeat("きょうはいいてんきですね", 5)
	s := time.Now()
	d.Convert(long)
	long60 := time.Since(s)
	var end runtime.MemStats
	runtime.ReadMemStats(&end)
	peak := end.Sys
	debug.FreeOSMemory()
	runtime.ReadMemStats(&end)
	// heap: what the dictionary keeps; from the OS: what the process took in all (with the peak of loading), and what
	// it still holds after giving back the free memory (about the resident size the gateway keeps)
	t.Logf("words %d, load %v, heap %.0f MiB, from the OS %.0f MiB (held after release %.0f MiB); conversion average %v, median %v, max %v, 60 characters %v",
		d.Words(), load.Round(time.Millisecond), float64(after.HeapAlloc-before.HeapAlloc)/(1<<20), float64(peak)/(1<<20),
		float64(end.Sys-end.HeapReleased)/(1<<20), avg.Round(time.Microsecond),
		ds[len(ds)/2].Round(time.Microsecond), ds[len(ds)-1].Round(time.Microsecond), long60.Round(time.Microsecond))
	runtime.KeepAlive(d)
}
