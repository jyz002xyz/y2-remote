package diag

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Typed text never reaches the file: not as a key, not as data, not as a result; events in the key-input field and in
// a secure scene keep only their kind.
func TestCleanKeepsNoText(t *testing.T) {
	req := Request{
		Page: Page{Web: "0badf00d", Platform: "linux-wayland", Layout: "jp", UserAgent: "Mozilla/5.0 (iPhone)"},
		Events: []Event{
			{At: 1, Type: "keydown", Code: "Digit2", Key: "@", Target: "sink", Result: "keydown Digit2"},
			{At: 2, Type: "keydown", Code: "", Key: "Process", K229: true, Composing: true, Target: "sink", Result: "keydown (composing)"},
			{At: 3, Type: "beforeinput", InputType: "insertText", DataLen: 1, Target: "sink", Result: "beforeinput insertText"},
			{At: 4, Type: "keydown", Code: "KeyH", Key: "hunter2", Target: "keyfield", Result: "keydown KeyH"},
			{At: 5, Type: "keydown", Code: "KeyP", Key: "Shift", Target: "sink", Secure: true, Result: "keydown KeyP"},
			{At: 6, Type: "paste", Target: "sink"},
			{At: 7, Type: "input", InputType: "insertText", Target: "sink", Result: "input 日本語 secret"},
			{At: 8, Type: "keydown", Code: "KeyA", Key: "Password1", Target: "sink"},
		},
	}
	page, evs, dropped := Clean(req)
	if page != req.Page {
		t.Fatalf("page: %+v", page)
	}
	if dropped != 1 || len(evs) != 6 {
		t.Fatalf("dropped %d, kept %d", dropped, len(evs))
	}
	if evs[0].Key != "" || evs[0].Code != "digit" || evs[0].Result != "keydown digit" {
		t.Fatalf("a character key was kept or its kind lost: %+v", evs[0])
	}
	if evs[1].Key != "Process" || !evs[1].K229 || !evs[1].Composing {
		t.Fatalf("a key name or the flags were lost: %+v", evs[1])
	}
	if evs[2].DataLen != 1 || evs[2].InputType != "insertText" {
		t.Fatalf("beforeinput: %+v", evs[2])
	}
	// The times are kept in steps of 100 ms
	if _, e, _ := Clean(Request{Events: []Event{{At: 1299.7, Type: "keydown", Target: "sink"}}}); len(e) != 1 || e[0].At != 1200 {
		t.Fatalf("time: %+v", e)
	}
	if (evs[3] != Event{At: 0, Type: "keydown", Target: "keyfield"}) {
		t.Fatalf("the key-input field kept more than the kind: %+v", evs[3])
	}
	// evs[3] stands for the event of the secure scene that follows it too
	if evs[4].Result != "" {
		t.Fatalf("a result with text was kept: %+v", evs[4])
	}
	// A word sent as a "key" is not a key name: left out
	if evs[5].Key != "" || evs[5].Code != "letter" {
		t.Fatalf("a word was kept as a key: %+v", evs[5])
	}
	b, _ := json.Marshal(evs)
	for _, s := range []string{"@", "hunter2", "日本語", "secret", "Digit2", "KeyA", "KeyH", "KeyP", "Password1"} {
		if bytes.Contains(b, []byte(s)) {
			t.Fatalf("%q reached the kept events: %s", s, b)
		}
	}
}

// A run of events in the key-input field or in a secure scene is one entry: the number of keys and their times are not
// kept.
func TestCleanPrivateRun(t *testing.T) {
	var in []Event
	for i := range 8 {
		in = append(in, Event{At: float64(10 * i), Type: "keydown", Target: "keyfield"}, Event{At: float64(10*i + 5), Type: "keyup", Secure: true})
	}
	in = append(in, Event{At: 100, Type: "keydown", Code: "ShiftLeft"}, Event{At: 110, Type: "keydown", Secure: true})
	_, evs, _ := Clean(Request{Events: in})
	if len(evs) != 3 || evs[0].At != 0 || evs[1].Code != "ShiftLeft" || !evs[2].Secure {
		t.Fatalf("kept: %+v", evs)
	}
}

func TestMaskCode(t *testing.T) {
	for in, want := range map[string]string{
		"KeyA": "letter", "Digit1": "digit", "Numpad7": "digit", "IntlYen": "symbol", "Backquote": "symbol", "Space": "symbol",
		"NumpadAdd": "symbol", "ShiftLeft": "ShiftLeft", "MetaRight": "MetaRight", "ArrowLeft": "ArrowLeft", "F5": "F5",
		"KanaMode": "KanaMode", "NumpadEnter": "NumpadEnter", "": "", "hunter2": "other",
	} {
		if got := maskCode(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Views (J-c) keep sizes, rectangles and states from fixed lists: other fields, unknown names and words are left out.
func TestCleanViews(t *testing.T) {
	body := `{"page":{},"events":[],"views":[
	  {"kind":"keyboard","at":1234.56,"inner_w":382,"inner_h":830,"vv_w":382,"vv_h":402.25,"vv_top":0,"vv_scale":1,
	   "keyboard_h":427.75,"segments":[{"l":0,"t":0,"w":382,"h":415},{"l":0,"t":415,"w":382,"h":415}],
	   "posture":"folded","orientation":"portrait","notebook":"segments","layout":"keyboard","focus":"sink",
	   "parts":[{"name":"stage","l":0,"t":0,"w":382,"h":300},{"name":"hunter2","l":1,"t":1,"w":1,"h":1}],
	   "safe_area":{"t":47,"r":59.04,"b":34,"l":0,"x":"zq7view"},
	   "text":"zq7view","title":"Password1"},
	  {"kind":"now","inner_w":1e9,"posture":"zq7view","layout":"Hello World","focus":"zq7view","notebook":"x"},
	  {"kind":"zq7view","inner_w":1},
	  {"kind":"now"},{"kind":"now"},{"kind":"now"}]}`
	var req Request
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	vs := CleanViews(req.Views)
	if len(vs) != maxViews {
		t.Fatalf("%d views kept, want %d (the unknown kind dropped, then the limit)", len(vs), maxViews)
	}
	v := vs[0]
	if v.Kind != "keyboard" || v.VVH != 402.3 || v.KeyboardH != 427.8 || len(v.Segments) != 2 || v.Posture != "folded" ||
		v.Notebook != "segments" || v.Focus != "sink" || len(v.Parts) != 1 || v.Parts[0].Name != "stage" ||
		v.SafeArea == nil || v.SafeArea.R != 59 || v.SafeArea.B != 34 {
		t.Fatalf("first view: %+v", v)
	}
	if w := vs[1]; w.InnerW != 0 || w.Posture != "" || w.Layout != "" || w.Focus != "" || w.Notebook != "" {
		t.Fatalf("second view kept bad values: %+v", w)
	}
	b, _ := json.Marshal(vs)
	for _, s := range []string{"zq7view", "Password1", "hunter2", "Hello"} {
		if bytes.Contains(b, []byte(s)) {
			t.Fatalf("%q reached the kept views: %s", s, b)
		}
	}
}

// The steps of connecting keep only known states, the last ones, with coarse times.
func TestCleanConnection(t *testing.T) {
	in := []ConnStep{{At: 1, State: "zq7view"}, {At: 1299.7, State: "signaling"}, {At: -5, State: "connected"}}
	got := CleanConnection(in)
	if len(got) != 2 || got[0] != (ConnStep{At: 1200, State: "signaling"}) || got[1] != (ConnStep{At: 0, State: "connected"}) {
		t.Fatalf("kept: %+v", got)
	}
	in = nil
	for i := range maxConnSteps + 5 {
		in = append(in, ConnStep{At: float64(100 * i), State: "connecting"})
	}
	if got = CleanConnection(in); len(got) != maxConnSteps || got[0].At != 500 {
		t.Fatalf("%d steps kept, the first at %v", len(got), got[0].At)
	}
	if CleanConnection(nil) != nil {
		t.Fatal("steps out of nothing")
	}
}

// What came after a slide keeps only known kinds and coarse times, the last ones.
func TestCleanAfterSlide(t *testing.T) {
	in := []AfterSlide{{Ms: 640, What: "click"}, {Ms: 10, What: "zq7key"}, {Ms: -1, What: "key"}, {Ms: 10001, What: "key"}, {Ms: 5, What: "key", Keep: -1}, {Ms: 1249, What: "backspace", Keep: 1200}}
	got := CleanAfterSlide(in)
	if len(got) != 2 || got[0] != (AfterSlide{Ms: 600, What: "click"}) || got[1] != (AfterSlide{Ms: 1200, What: "backspace", Keep: 1200}) {
		t.Fatalf("kept: %+v", got)
	}
	in = nil
	for i := range maxAfterSlide + 5 {
		in = append(in, AfterSlide{Ms: float64(100 * i), What: "key"})
	}
	if got = CleanAfterSlide(in); len(got) != maxAfterSlide || got[0].Ms != 500 {
		t.Fatalf("%d kept, the first at %v", len(got), got[0].Ms)
	}
	if CleanAfterSlide(nil) != nil {
		t.Fatal("something out of nothing")
	}
}

// A note is one line that can neither control a terminal nor turn the writing around, of MaxNote characters at most.
func TestCleanNote(t *testing.T) {
	for _, c := range [][2]string{
		{"  a  b\t", "a b"},
		{"クリックが\u3000ずれた", "クリックが\u3000ずれた"},
		{"a\x1b[2Jb\r\nc\x00\u2028d\u0085", "a [2Jb c d"},
		{"a\u202eb\u2066c\u200fd", "a b c d"},
		{"\xff\xfea", "a"},
		{strings.Repeat("あ", MaxNote+1), strings.Repeat("あ", MaxNote)},
		{"\n", ""},
	} {
		if got := CleanNote(c[0]); got != c[1] {
			t.Errorf("%q became %q, want %q", c[0], got, c[1])
		}
	}
}

func TestCleanLimitsAndBadPage(t *testing.T) {
	var evs []Event
	for i := 0; i < MaxEvents+5; i++ {
		evs = append(evs, Event{At: float64(100 * i), Type: "keyup", Code: "KeyA"})
	}
	page, kept, dropped := Clean(Request{Page: Page{Web: "../etc", Platform: "Linux Wayland", Layout: "jp\n", UserAgent: "a\tb"}, Events: evs})
	if (page != Page{}) {
		t.Fatalf("a malformed page was kept: %+v", page)
	}
	if len(kept) != MaxEvents || dropped != 5 || kept[0].At != 500 {
		t.Fatalf("kept %d (first at %v), dropped %d", len(kept), kept[0].At, dropped)
	}
}

func TestStoreLimitsAndMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := NewStore(dir)
	for i := 0; i < MaxBatches+4; i++ {
		n, err := s.Save(Request{Events: []Event{{Type: "keydown", Code: "KeyA", Target: "sink"}}}, "ref", "12345678")
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("kept %d events", n)
		}
	}
	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) != MaxBatches {
		t.Fatalf("%d lines, want %d", len(lines), MaxBatches)
	}
	var first Batch
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || first.ServerWeb != "12345678" || first.Session != "ref" {
		t.Fatalf("line: %s (%v)", lines[0], err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(s.Path())
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode().Perm())
		}
	}

	// Big batches: the file stays under MaxBytes
	big := make([]Event, MaxEvents)
	for i := range big {
		big[i] = Event{Type: "keydown", Code: "KeyA", Target: "sink", Result: strings.Repeat("x", 120)}
	}
	for i := 0; i < 80; i++ {
		if _, err := s.Save(Request{Events: big}, "ref", "12345678"); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > MaxBytes {
		t.Fatalf("size %d over %d", fi.Size(), MaxBytes)
	}
}

// A symbolic link in place of the file is refused, not followed.
func TestStoreRefusesLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege on Windows")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dir).Save(Request{Events: []Event{{Type: "keyup"}}}, "ref", ""); err == nil {
		t.Fatal("saved through a symbolic link")
	}
	if b, _ := os.ReadFile(target); string(b) != "x\n" {
		t.Fatalf("the link's target changed: %q", b)
	}
}
