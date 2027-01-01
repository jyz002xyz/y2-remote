// Package diag keeps input diagnostics that a client sends when asked to ("Save diagnostics" in the HUD, added
// 2026-12-22): the kinds of the last keyboard events, how each was sent, and the page's version, so that a key's path
// through the clients (for example a client inside a remote desktop) can be read afterwards without copying anything
// from the screen.
//
// What is kept is checked again here, whatever the page sent: never a typed character, inserted text, clipboard
// content or a secret. The one exception is the note that the person writes for it, in a field of its own (Note). A key is kept only when it names a key (Shift, Process); a character only counts (data_len),
// and the code of a key that enters a character is replaced with its kind (letter, digit, symbol).
// Of the events in the key-input field or in a secure scene only the kind of the first one of a run is kept. Views
// (J-c) are sizes, rectangles and states from fixed lists, nothing else. The file holds at most MaxBatches saves
// and MaxBytes, the oldest dropped first. It is readable by the gateway's user only (0600) on Linux and macOS; on
// Windows by the gateway's account, SYSTEM and administrators (diag_windows.go).
package diag

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	MaxEvents  = 30        // events kept from one save
	MaxBatches = 30        // saves kept in the file
	MaxBytes   = 256 << 10 // size of the file
	MaxNote    = 200       // characters of the person's own note
	FileName   = "diag.jsonl"
)

// Event is one keyboard or input event as the page reports it.
type Event struct {
	At        float64 `json:"at"`                   // milliseconds since the page was loaded, in steps of 100 (not the rhythm of typing)
	Type      string  `json:"type"`                 // keydown, keyup, beforeinput, input, compositionstart/update/end
	Code      string  `json:"code,omitempty"`       // KeyboardEvent.code; letter, digit or symbol for a key that enters a character
	Key       string  `json:"key,omitempty"`        // KeyboardEvent.key, only when it names a key
	Composing bool    `json:"composing,omitempty"`  // isComposing
	K229      bool    `json:"k229,omitempty"`       // keyCode 229 (the IME is handling the key)
	InputType string  `json:"input_type,omitempty"` // InputEvent.inputType
	DataLen   int     `json:"data_len,omitempty"`   // how many characters the event carried (never the characters)
	Target    string  `json:"target,omitempty"`     // sink (the input field), keyfield (the key-input field), other
	Secure    bool    `json:"secure,omitempty"`     // a secure scene was shown on the host
	Result    string  `json:"result,omitempty"`     // what the page did with it (as in the Keys row, in English)
}

// Page is what the page says about itself.
type Page struct {
	Web       string `json:"web,omitempty"`        // the web version the page was loaded with
	Platform  string `json:"platform,omitempty"`   // the host's platform the helper reported
	Layout    string `json:"layout,omitempty"`     // the host keyboard layout
	UserAgent string `json:"user_agent,omitempty"` // the browser
}

// Rect is a rectangle in CSS pixels.
type Rect struct {
	L float64 `json:"l"`
	T float64 `json:"t"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// View is the page's geometry at one moment (J-c, added 2026-12-22: how much room the iOS keyboard leaves on a
// folded iPhone Duo). Sizes and states only, no content.
type View struct {
	Kind        string  `json:"kind"`                  // now, or keyboard: the last moment the iOS keyboard was open
	At          float64 `json:"at"`                    // milliseconds since the page was loaded
	InnerW      float64 `json:"inner_w"`               // window.innerWidth
	InnerH      float64 `json:"inner_h"`               // window.innerHeight
	VVW         float64 `json:"vv_w"`                  // visualViewport width
	VVH         float64 `json:"vv_h"`                  // visualViewport height
	VVTop       float64 `json:"vv_top"`                // visualViewport offsetTop
	VVScale     float64 `json:"vv_scale"`              // visualViewport scale
	KeyboardH   float64 `json:"keyboard_h"`            // what the keyboard is taken to cover: innerHeight - vv height
	Segments    []Rect  `json:"segments,omitempty"`    // window.viewport.segments (at most 4)
	Posture     string  `json:"posture,omitempty"`     // navigator.devicePosture.type
	Orientation string  `json:"orientation,omitempty"` // portrait, landscape
	Notebook    string  `json:"notebook,omitempty"`    // the notebook layout's source: segments, manual ("": off)
	Layout      string  `json:"layout,omitempty"`      // the HUD's layout (notebook, keyboard, ...)
	Focus       string  `json:"focus,omitempty"`       // sink (the input field: the iOS keyboard), keyfield, other, none
	Parts       []Part  `json:"parts,omitempty"`       // where the page's parts are (at most 10)
	SafeArea    *Insets `json:"safe_area,omitempty"`   // env(safe-area-inset-*)
}

// Insets are the four safe-area insets in CSS pixels.
type Insets struct {
	T float64 `json:"t"`
	R float64 `json:"r"`
	B float64 `json:"b"`
	L float64 `json:"l"`
}

// Part is one part of the page and its rectangle.
type Part struct {
	Name string `json:"name"` // stage, bar, strip, keyboard, pad, row, video (the picture), top, bottom (the split)
	Rect
}

// ConnStep is one step of connecting: the page shows plain words for them, and this tells which one it was.
type ConnStep struct {
	At    float64 `json:"at"`    // milliseconds since the page was loaded, in steps of 100
	State string  `json:"state"` // signaling, signaling_open, signaling_closed, or RTCPeerConnection.connectionState
}

// AfterSlide is what the next touch on the page's own keyboard was after a slide that moved the pointer (2026-12-31), to
// see whether the time in which it clicks is right. Which key was touched is never said, only whether it was Backspace.
type AfterSlide struct {
	Ms   float64 `json:"ms"`   // since the finger that slid was lifted
	What string  `json:"what"` // click, again (the second of a double click), key, backspace, left, right (the buttons), keys (back to typing)
	Keep float64 `json:"keep"` // the time chosen in ms, to tell a touch just before the keys typed again from one just after; 0: until the button
}

// Request is the body of POST /api/diag.
type Request struct {
	Page       Page         `json:"page"`
	Events     []Event      `json:"events"`
	Views      []View       `json:"views,omitempty"`
	Connection []ConnStep   `json:"connection,omitempty"`
	AfterSlide []AfterSlide `json:"after_slide,omitempty"`
	Note       string       `json:"note,omitempty"`
}

// Batch is one line of the file.
type Batch struct {
	Time      string  `json:"time"`
	Note      string  `json:"note,omitempty"` // what the person wrote about it, for themselves (2027-01-01)
	Session   string  `json:"session"`        // audit.Ref of the login session
	ServerWeb string  `json:"server_web"`     // the web version the gateway serves now
	Page      Page    `json:"page"`
	Events    []Event `json:"events"`
	Views     []View  `json:"views,omitempty"`
	Dropped   int     `json:"dropped,omitempty"` // events over MaxEvents

	Connection []ConnStep `json:"connection,omitempty"`

	AfterSlide []AfterSlide `json:"after_slide,omitempty"`
}

const (
	maxConnSteps  = 20
	maxAfterSlide = 30
	maxAfterMs    = 10000

	maxViews    = 4
	maxSegments = 4
	maxParts    = 10
)

var (
	viewKinds    = setOf("now", "keyboard")
	postures     = setOf("continuous", "folded")
	orientations = setOf("portrait", "landscape")
	notebooks    = setOf("segments", "manual")
	focuses      = setOf("sink", "keyfield", "other", "none")
	partNames    = setOf("stage", "bar", "strip", "keyboard", "pad", "row", "video", "top", "bottom")
	reLayoutName = regexp.MustCompile(`^[a-z-]{0,16}$`)
	connStates   = setOf("signaling", "signaling_open", "signaling_closed", "new", "connecting", "connected", "disconnected", "failed", "closed")
)

var afterKinds = setOf("click", "again", "key", "backspace", "left", "right", "keys")

// CleanAfterSlide keeps the last touches of a known kind, with times in steps of 100 ms, as for the events (not the rhythm of typing).
func CleanAfterSlide(as []AfterSlide) []AfterSlide {
	var out []AfterSlide
	for _, a := range as {
		if afterKinds[a.What] && a.Ms >= 0 && a.Ms <= maxAfterMs && a.Keep >= 0 && a.Keep <= maxAfterMs {
			out = append(out, AfterSlide{Ms: 100 * math.Floor(a.Ms/100), What: a.What, Keep: 100 * math.Floor(a.Keep/100)})
		}
	}
	return out[max(0, len(out)-maxAfterSlide):]
}

// CleanNote keeps one line of printable characters, at most MaxNote of them.
func CleanNote(s string) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, ""), func(r rune) bool { return !unicode.IsPrint(r) && r != '\u3000' || r == ' ' }), " ")
	if r := []rune(s); len(r) > MaxNote {
		s = string(r[:MaxNote])
	}
	return s
}

// CleanConnection keeps the last steps with known states.
func CleanConnection(steps []ConnStep) []ConnStep {
	var out []ConnStep
	for _, s := range steps {
		if connStates[s.State] {
			out = append(out, ConnStep{At: 100 * math.Floor(max(0, s.At)/100), State: s.State})
		}
	}
	return out[max(0, len(out)-maxConnSteps):]
}

// px keeps a size within reason, to a tenth of a pixel (NaN and the like become 0)
func px(v float64) float64 {
	if v != v || v < -100000 || v > 100000 {
		return 0
	}
	return math.Round(v*10) / 10
}

func cleanRect(r Rect) Rect { return Rect{L: px(r.L), T: px(r.T), W: px(r.W), H: px(r.H)} }

// CleanViews keeps the views' numbers and known states only.
func CleanViews(vs []View) []View {
	out := []View{}
	for _, v := range vs {
		if len(out) == maxViews {
			break
		}
		if !viewKinds[v.Kind] {
			continue
		}
		c := View{Kind: v.Kind, At: max(0, px(v.At)), InnerW: px(v.InnerW), InnerH: px(v.InnerH), VVW: px(v.VVW), VVH: px(v.VVH),
			VVTop: px(v.VVTop), VVScale: px(v.VVScale), KeyboardH: px(v.KeyboardH)}
		for _, s := range v.Segments {
			if len(c.Segments) == maxSegments {
				break
			}
			c.Segments = append(c.Segments, cleanRect(s))
		}
		if postures[v.Posture] {
			c.Posture = v.Posture
		}
		if orientations[v.Orientation] {
			c.Orientation = v.Orientation
		}
		if notebooks[v.Notebook] {
			c.Notebook = v.Notebook
		}
		if reLayoutName.MatchString(v.Layout) {
			c.Layout = v.Layout
		}
		if focuses[v.Focus] {
			c.Focus = v.Focus
		}
		for _, p := range v.Parts {
			if len(c.Parts) == maxParts {
				break
			}
			if partNames[p.Name] {
				c.Parts = append(c.Parts, Part{Name: p.Name, Rect: cleanRect(p.Rect)})
			}
		}
		if s := v.SafeArea; s != nil {
			c.SafeArea = &Insets{T: px(s.T), R: px(s.R), B: px(s.B), L: px(s.L)}
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var (
	reCode      = regexp.MustCompile(`^[A-Za-z0-9]{0,32}$`)
	reFKey      = regexp.MustCompile(`^F([1-9]|1[0-9]|2[0-4])$`)
	reInputType = regexp.MustCompile(`^[A-Za-z]{0,40}$`)
	reResult    = regexp.MustCompile(`^[A-Za-z0-9 ():,._/+-]{0,120}$`)
	reWord      = regexp.MustCompile(`[A-Za-z0-9]+`)
	// The codes of keys that enter characters
	reLetterCode = regexp.MustCompile(`^Key[A-Z]$`)
	reDigitCode  = regexp.MustCompile(`^(Digit|Numpad)[0-9]$`)
	reSymbolCode = regexp.MustCompile(`^(Backquote|Minus|Equal|BracketLeft|BracketRight|Backslash|Semicolon|Quote|Comma|Period|Slash|Space|Intl[A-Z][A-Za-z0-9]*|Numpad(Add|Subtract|Multiply|Divide|Decimal|Comma|Equal))$`)
	reWeb        = regexp.MustCompile(`^[0-9a-f]{8}$`)
	rePlatform   = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	reLayout     = regexp.MustCompile(`^[a-z]{0,8}$`)
	reUA         = regexp.MustCompile(`^[ -~]{0,200}$`)
	types        = map[string]bool{"keydown": true, "keyup": true, "beforeinput": true, "input": true,
		"compositionstart": true, "compositionupdate": true, "compositionend": true}
	targets = map[string]bool{"sink": true, "keyfield": true, "other": true}
	// keyNames are the KeyboardEvent.key values kept (named keys only, so that no word can be kept as a "key")
	keyNames = setOf("Alt", "AltGraph", "CapsLock", "Control", "Fn", "Meta", "NumLock", "Shift", "Enter", "Tab",
		"Backspace", "Delete", "Escape", "Insert", "Home", "End", "PageUp", "PageDown", "ArrowUp", "ArrowDown",
		"ArrowLeft", "ArrowRight", "Process", "Unidentified", "Dead", "Compose", "Convert", "NonConvert", "KanaMode",
		"HiraganaKatakana", "Hankaku", "Zenkaku", "ZenkakuHankaku", "Eisu", "Alphanumeric", "Romaji", "KanjiMode",
		"Hiragana", "Katakana", "Lang1", "Lang2", "ContextMenu", "AudioVolumeMute", "AudioVolumeDown",
		"AudioVolumeUp", "MediaPlayPause")
)

func setOf(s ...string) map[string]bool {
	m := make(map[string]bool, len(s))
	for _, v := range s {
		m[v] = true
	}
	return m
}

// ErrInvalid is returned for a body that is not diagnostics.
var ErrInvalid = errors.New("not diagnostics")

// Clean keeps only what may be kept (see the package comment). An event of an unknown kind is dropped; a field that
// does not look as expected is left out.
func Clean(req Request) (Page, []Event, int) {
	p := Page{}
	if reWeb.MatchString(req.Page.Web) {
		p.Web = req.Page.Web
	}
	if rePlatform.MatchString(req.Page.Platform) {
		p.Platform = req.Page.Platform
	}
	if reLayout.MatchString(req.Page.Layout) {
		p.Layout = req.Page.Layout
	}
	if reUA.MatchString(req.Page.UserAgent) {
		p.UserAgent = req.Page.UserAgent
	}
	evs := req.Events
	dropped := 0
	if len(evs) > MaxEvents {
		dropped = len(evs) - MaxEvents
		evs = evs[len(evs)-MaxEvents:]
	}
	out := make([]Event, 0, len(evs))
	private := false // the last event was in the key-input field or in a secure scene
	for _, e := range evs {
		if !types[e.Type] {
			dropped++
			continue
		}
		c := Event{At: 100 * math.Floor(max(0, e.At)/100), Type: e.Type, Target: "other"}
		if targets[e.Target] {
			c.Target = e.Target
		}
		c.Secure = e.Secure
		if c.Secure || c.Target == "keyfield" {
			// Only that there was such input: the first event of a run, so that neither the number of keys nor their
			// times are kept
			if !private {
				out = append(out, c)
			}
			private = true
			continue
		}
		private = false
		if reCode.MatchString(e.Code) {
			c.Code = maskCode(e.Code)
		}
		if keyNames[e.Key] || reFKey.MatchString(e.Key) {
			c.Key = e.Key
		}
		c.Composing, c.K229 = e.Composing, e.K229
		if reInputType.MatchString(e.InputType) {
			c.InputType = e.InputType
		}
		c.DataLen = min(max(e.DataLen, 0), 1<<20)
		if reResult.MatchString(e.Result) {
			c.Result = reWord.ReplaceAllStringFunc(e.Result, maskChar)
		}
		out = append(out, c)
	}
	return p, out, dropped
}

// maskChar replaces the code of a key that enters a character with the kind of the key.
func maskChar(code string) string {
	switch {
	case reLetterCode.MatchString(code):
		return "letter"
	case reDigitCode.MatchString(code):
		return "digit"
	case reSymbolCode.MatchString(code):
		return "symbol"
	}
	return code
}

// maskCode is maskChar for the code field, where a code that is not known to be harmless is left out too.
func maskCode(code string) string {
	if m := maskChar(code); m != code {
		return m
	}
	name := strings.TrimSuffix(strings.TrimSuffix(code, "Left"), "Right")
	if code == "" || keyNames[code] || keyNames[name] || reFKey.MatchString(code) || code == "NumpadEnter" {
		return code
	}
	return "other"
}

// Store appends batches to the file in dir.
type Store struct {
	dir string
	mu  sync.Mutex
	now func() time.Time
}

func NewStore(dir string) *Store { return &Store{dir: dir, now: time.Now} }

// Path is where the batches are kept.
func (s *Store) Path() string { return filepath.Join(s.dir, FileName) }

// Save cleans req, appends it as one line and drops the oldest lines over the limits. It returns the number of events
// kept.
func (s *Store) Save(req Request, session, serverWeb string) (int, error) {
	page, evs, dropped := Clean(req)
	line, err := json.Marshal(Batch{Time: s.now().UTC().Format(time.RFC3339Nano), Session: session, ServerWeb: serverWeb,
		Page: page, Events: evs, Views: CleanViews(req.Views), Dropped: dropped, Connection: CleanConnection(req.Connection),
		AfterSlide: CleanAfterSlide(req.AfterSlide), Note: CleanNote(req.Note)})
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := readFile(s.Path())
	if err != nil {
		return 0, fmt.Errorf("diagnostics: %w", err)
	}
	lines := bytes.Split(bytes.TrimRight(old, "\n"), []byte("\n"))
	if len(old) == 0 {
		lines = nil
	}
	lines = append(lines, line)
	for len(lines) > 1 && (len(lines) > MaxBatches || size(lines) > MaxBytes) {
		lines = lines[1:]
	}
	data := append(bytes.Join(lines, []byte("\n")), '\n')
	if err := writeFile(s.dir, s.Path(), data); err != nil {
		return 0, fmt.Errorf("diagnostics: %w", err)
	}
	return len(evs), nil
}

func size(lines [][]byte) int {
	n := 0
	for _, l := range lines {
		n += len(l) + 1
	}
	return n
}
