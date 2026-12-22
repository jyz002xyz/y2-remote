// Package diag keeps input diagnostics that a client sends when asked to ("Save diagnostics" in the HUD, added
// 2026-12-22): the kinds of the last keyboard events, how each was sent, and the page's version, so that a key's path
// through the clients (for example a client inside a remote desktop) can be read afterwards without copying anything
// from the screen.
//
// What is kept is checked again here, whatever the page sent: never a typed character, inserted text, clipboard
// content or a secret. A key is kept only when it names a key (Shift, Process); a character only counts (data_len).
// Events in the key-input field or in a secure scene keep only their kind. The file holds at most MaxBatches saves
// and MaxBytes, the oldest dropped first. It is readable by the gateway's user only (0600) on Linux and macOS; on
// Windows by the gateway's account, SYSTEM and administrators (diag_windows.go).
package diag

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const (
	MaxEvents  = 30        // events kept from one save
	MaxBatches = 30        // saves kept in the file
	MaxBytes   = 256 << 10 // size of the file
	FileName   = "diag.jsonl"
)

// Event is one keyboard or input event as the page reports it.
type Event struct {
	At        float64 `json:"at"`                   // milliseconds since the page was loaded
	Type      string  `json:"type"`                 // keydown, keyup, beforeinput, input, compositionstart/update/end
	Code      string  `json:"code,omitempty"`       // KeyboardEvent.code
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

// Request is the body of POST /api/diag.
type Request struct {
	Page   Page    `json:"page"`
	Events []Event `json:"events"`
}

// Batch is one line of the file.
type Batch struct {
	Time      string  `json:"time"`
	Session   string  `json:"session"`    // audit.Ref of the login session
	ServerWeb string  `json:"server_web"` // the web version the gateway serves now
	Page      Page    `json:"page"`
	Events    []Event `json:"events"`
	Dropped   int     `json:"dropped,omitempty"` // events over MaxEvents
}

var (
	reCode      = regexp.MustCompile(`^[A-Za-z0-9]{0,32}$`)
	reFKey      = regexp.MustCompile(`^F([1-9]|1[0-9]|2[0-4])$`)
	reInputType = regexp.MustCompile(`^[A-Za-z]{0,40}$`)
	reResult    = regexp.MustCompile(`^[A-Za-z0-9 ():,._/+-]{0,120}$`)
	reWeb       = regexp.MustCompile(`^[0-9a-f]{8}$`)
	rePlatform  = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	reLayout    = regexp.MustCompile(`^[a-z]{0,8}$`)
	reUA        = regexp.MustCompile(`^[ -~]{0,200}$`)
	types       = map[string]bool{"keydown": true, "keyup": true, "beforeinput": true, "input": true,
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
	for _, e := range evs {
		if !types[e.Type] {
			dropped++
			continue
		}
		c := Event{At: max(0, e.At), Type: e.Type, Target: "other"}
		if targets[e.Target] {
			c.Target = e.Target
		}
		c.Secure = e.Secure
		if c.Secure || c.Target == "keyfield" {
			out = append(out, c) // only the kind
			continue
		}
		if reCode.MatchString(e.Code) {
			c.Code = e.Code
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
			c.Result = e.Result
		}
		out = append(out, c)
	}
	return p, out, dropped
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
		Page: page, Events: evs, Dropped: dropped})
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
