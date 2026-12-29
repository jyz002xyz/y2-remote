package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/inject"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/scene"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeLock is a lock state source whose state the test sets.
type fakeLock struct {
	mu   sync.Mutex
	l    scene.Lock
	fn   func(scene.Lock)
	done bool
}

func (f *fakeLock) Read(context.Context) scene.Lock {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.l
}
func (f *fakeLock) Watch(fn func(scene.Lock)) {
	f.mu.Lock()
	f.fn = fn
	f.mu.Unlock()
}
func (f *fakeLock) Close() {
	f.mu.Lock()
	f.done = true
	f.mu.Unlock()
}

// set changes the state without a signal (the helper only sees it when it reads the state).
func (f *fakeLock) set(l scene.Lock) {
	f.mu.Lock()
	f.l = l
	f.mu.Unlock()
}

// signal changes the state and reports it like a D-Bus signal.
func (f *fakeLock) signal(l scene.Lock) {
	f.set(l)
	f.mu.Lock()
	fn := f.fn
	f.mu.Unlock()
	fn(l)
}

// sentMsgs records messages the helper sends to the gateway.
type sentMsgs struct {
	mu   sync.Mutex
	msgs []ipc.Message
}

func (s *sentMsgs) send(m ipc.Message) error {
	if err := m.Validate(); err != nil {
		panic(err)
	}
	s.mu.Lock()
	s.msgs = append(s.msgs, m)
	s.mu.Unlock()
	return nil
}

// controls returns and forgets the CONTROL kinds sent (with the scene for input_scene).
func (s *sentMsgs) controls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.msgs {
		if c, ok := m.(*ipc.Control); ok {
			k := c.Kind
			if c.Scene != "" {
				k += ":" + c.Scene
			}
			out = append(out, k)
		}
	}
	s.msgs = nil
	return out
}

type secureEnv struct {
	h    *helper
	cp   *capture
	l    *link
	s    *fakeSession
	lock *fakeLock
	sent *sentMsgs
	logs *bytes.Buffer
}

func newSecureEnv(t *testing.T, layout string) *secureEnv {
	t.Helper()
	e := &secureEnv{s: &fakeSession{}, lock: &fakeLock{l: scene.Unlocked}, sent: &sentMsgs{}, logs: &bytes.Buffer{}}
	h := newTestHelper(t, "clipboard", nil, nil)
	h.log = slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.openLock = func() scene.LockSource { return e.lock }
	h.downloadDir = t.TempDir()
	e.h = h
	e.l = &link{send: e.sent.send, layout: layout, detected: ipc.LayoutJP}
	e.cp = &capture{sess: e.s, in: inject.New(e.s, h.log, h.paste)}
	h.setupText(e.cp)
	h.startClipboard(e.cp, e.l)
	t.Cleanup(func() { e.cp.scene.Close(); e.cp.clip.Close() })
	e.logs.Reset() // only what input writes is checked
	return e
}

func (e *secureEnv) key(code string, down bool) {
	e.h.handle(e.l, e.cp, &ipc.Key{Seq: ipc.Seq{N: 1}, Code: code, Down: down})
}

func (e *secureEnv) text(s string) {
	e.h.handle(e.l, e.cp, &ipc.Text{Seq: ipc.Seq{N: 1}, Text: s})
}

// The scene is reported at capture start and on every change, in order
func TestSceneReported(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.cp.scene.SetPassword(true)
	e.lock.signal(scene.Locked)
	e.lock.signal(scene.Unlocked)
	e.cp.scene.SetPassword(false)
	e.lock.signal(scene.LockUnknown)
	want := []string{"input_scene:normal", "input_scene:password", "input_scene:locked", "input_scene:password",
		"input_scene:normal", "input_scene:unknown"}
	if got := e.sent.controls(); !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if strings.Contains(e.logs.String(), "scene") {
		t.Fatalf("scene changes were logged:\n%s", e.logs)
	}
}

// In a password field, committed text is typed as keystrokes on the host layout; nothing is logged, the clipboard is
// not used, and only secure_input_sends is counted
func TestPasswordFieldTypesKeystrokes(t *testing.T) {
	for _, c := range []struct {
		layout string
		want   []string // evdev keys for "a@B"
	}{
		// jp: @ is the key right of P (BracketLeft, 26) without Shift
		{ipc.LayoutJP, []string{"30 true", "30 false", "26 true", "26 false", "42 true", "48 true", "48 false", "42 false"}},
		// us: @ is Shift+2 (Digit2, 3)
		{ipc.LayoutUS, []string{"30 true", "30 false", "42 true", "3 true", "3 false", "42 false", "42 true", "48 true", "48 false", "42 false"}},
	} {
		t.Run(c.layout, func(t *testing.T) {
			e := newSecureEnv(t, c.layout)
			e.cp.scene.SetPassword(true)
			e.sent.controls()
			e.text("a@B")
			if got := e.s.takeKeys(); !slices.Equal(got, c.want) {
				t.Fatalf("keys %v want %v", got, c.want)
			}
			e.text("a")
			e.key("KeyX", true)
			e.key("KeyX", false)
			if len(e.s.clip) != 0 {
				t.Fatal("the clipboard was used in a password field")
			}
			if e.l.counts != (ipc.InputCounts{SecureInputSends: 1}) {
				t.Fatalf("counts %+v", e.l.counts)
			}
			// A new secure period counts again
			e.lock.signal(scene.Locked)
			e.text("b")
			if e.l.counts.SecureInputSends != 2 {
				t.Fatalf("counts %+v", e.l.counts)
			}
			if e.logs.Len() != 0 {
				t.Fatalf("logged in a secure scene:\n%s", e.logs)
			}
		})
	}
}

// fakeFieldReg is an IBus connection that sees a password field, as long as y2-remote-commit is selected.
type fakeFieldReg struct {
	*fakeReg
	password bool
	looks    int
	awaited  int // waits because the focus may have moved just before the text
}

func (r *fakeFieldReg) AwaitPassword(time.Duration) bool {
	if r.global == ibus.EngineName {
		r.awaited++
	}
	return r.Password()
}

func (r *fakeFieldReg) Password() bool           { return r.password && r.global == ibus.EngineName }
func (r *fakeFieldReg) SettlePassword()          {}
func (r *fakeFieldReg) WatchPassword(func(bool)) {}
func (r *fakeFieldReg) BeginLook()               { r.looks++ }
func (r *fakeFieldReg) EndLook()                 {}

// watchedReg is an IBus connection that reports the focus of text fields.
type watchedReg struct {
	*fakeReg
	fn func(bool)
}

func (r *watchedReg) WatchField(fn func(bool)) { r.fn = fn }

// The gateway is told about the focus of text fields only between watch_field true and false, during screen sharing with
// IBus, and nothing about it is logged
func TestWatchField(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	reg := &watchedReg{fakeReg: &fakeReg{}}
	e.h.keeper = newTestHelper(t, "ibus", reg.fakeReg, nil).keeper
	e.h.keeper.Connect = func(func(string)) (ibus.Registered, error) { return reg, nil }
	if err := e.h.keeper.Open(); err != nil {
		t.Fatal(err)
	}
	watch := func(cp *capture, on bool) bool {
		return e.h.handleLink(e.l, cp, &ipc.Control{Kind: ipc.CtrlWatchField, Active: &on})
	}
	if !watch(e.cp, true) || reg.fn != nil {
		t.Error("watched without IBus")
	}
	e.cp.ibusOn = true
	if watch(nil, true); reg.fn != nil {
		t.Error("watched without screen sharing")
	}
	e.sent.controls()
	if watch(e.cp, true); reg.fn == nil {
		t.Fatal("not watched")
	}
	reg.fn(true)
	reg.fn(false)
	if got := e.sent.controls(); !slices.Equal(got, []string{ipc.CtrlTextField, ipc.CtrlTextField}) {
		t.Errorf("sent %v", got)
	}
	if watch(e.cp, false); reg.fn != nil {
		t.Error("not stopped")
	}
	if e.logs.Len() != 0 {
		t.Errorf("logged:\n%s", e.logs)
	}
	watch(e.cp, true)
	e.cp.cancel, e.cp.encDone, e.cp.ibusOn = func() {}, make(chan struct{}), false
	close(e.cp.encDone)
	if e.h.stopCapture(e.cp, endedByHelper, "test", false); reg.fn != nil {
		t.Error("still watched after screen sharing")
	}
}

// Text for a password field for which GNOME Shell selected a keyboard layout is typed as keys, with both methods, and
// leaves nothing but one secure input send
func TestTextForPasswordFieldInGnomeShell(t *testing.T) {
	for _, method := range []string{ipc.TextMethodIBus, ipc.TextMethodClipboard} {
		t.Run(method, func(t *testing.T) {
			e := newSecureEnv(t, ipc.LayoutJP)
			r := &fakeFieldReg{fakeReg: &fakeReg{global: "xkb:us::eng"}, password: true}
			h := newTestHelper(t, "auto", nil, nil)
			h.log = e.h.log
			h.keeper.Log = e.h.log
			h.keeper.Connect = func(func(string)) (ibus.Registered, error) { return r, nil }
			e.h = h
			h.setupText(e.cp)
			h.setTextMethod(e.cp, method)
			e.logs.Reset()
			e.sent.controls()
			for _, s := range []string{"a", "あ", "b"} {
				r.global = "xkb:us::eng"
				e.text(s)
			}
			if got := e.s.takeKeys(); !slices.Equal(got, []string{"30 true", "30 false", "48 true", "48 false"}) {
				t.Errorf("keys %v", got)
			}
			if len(r.commits) != 0 || len(e.s.clip) != 0 || r.global != "xkb:us::eng" {
				t.Errorf("committed %v, clipboard %v, engine %s", r.commits, e.s.clip, r.global)
			}
			if got := e.sent.controls(); !slices.Equal(got, []string{"secure_input_refused"}) {
				t.Errorf("sent %v", got)
			}
			if e.l.counts != (ipc.InputCounts{SecureInputSends: 1}) || e.logs.Len() != 0 {
				t.Errorf("counts %+v, log:\n%s", e.l.counts, e.logs)
			}
			// An ordinary field in between: the next password field counts again
			r.password = false
			e.text("c")
			r.password = true
			e.text("d")
			if e.l.counts.SecureInputSends != 2 {
				t.Errorf("counts %+v", e.l.counts)
			}
			// On the lock screen the engine is left alone
			looks := r.looks
			e.lock.signal(scene.Locked)
			e.text("e")
			if r.looks != looks {
				t.Error("looked for a field while locked")
			}
		})
	}
}

// Right after a click, Tab or Enter the application may not have said yet that the field is for passwords
func TestTextRightAfterFocusMoved(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	r := &fakeFieldReg{fakeReg: &fakeReg{global: ibus.EngineName}}
	h := newTestHelper(t, "auto", nil, nil)
	h.log, h.keeper.Log = e.h.log, e.h.log
	h.keeper.Connect = func(func(string)) (ibus.Registered, error) { return r, nil }
	e.h = h
	h.setupText(e.cp)
	for name, c := range map[string]struct {
		input ipc.Message
		waits int
	}{
		"click":  {&ipc.Button{X: 0.5, Y: 0.5, Buttons: 1}, 1},
		"Tab":    {&ipc.Key{Code: "Tab", Down: true}, 1},
		"Enter":  {&ipc.Key{Code: "Enter", Down: true}, 1},
		"keypad": {&ipc.Key{Code: "NumpadEnter", Down: true}, 1},
		"letter": {&ipc.Key{Code: "KeyA", Down: true}, 0},
		"motion": {&ipc.Motion{X: 0.5, Y: 0.5}, 0},
	} {
		e.cp.focusMoved, r.awaited = time.Time{}, 0
		h.handle(e.l, e.cp, c.input)
		e.text("a")
		if r.awaited != c.waits {
			t.Errorf("%s: %d waits", name, r.awaited)
		}
	}
}

// While the gateway wants to know the focus, the helper looks for it again a moment after a click, Tab or Enter; not
// otherwise, and not while locked
func TestLookFieldAfterFocusMoved(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	r := &fakeFieldReg{fakeReg: &fakeReg{global: ibus.EngineName}}
	h := newTestHelper(t, "auto", nil, nil)
	h.log, h.keeper.Log = e.h.log, e.h.log
	h.keeper.Connect = func(func(string)) (ibus.Registered, error) { return r, nil }
	h.setupText(e.cp)
	click, on, off := &ipc.Button{X: 0.5, Y: 0.5, Buttons: 1}, true, false
	h.handle(e.l, e.cp, click)
	if e.cp.fieldLook != nil {
		t.Error("the gateway did not ask for the focus")
	}
	h.watchField(e.l, e.cp, on)
	h.handle(e.l, e.cp, &ipc.Key{Code: "KeyA", Down: true})
	if e.cp.fieldLook != nil {
		t.Error("a letter does not move the focus")
	}
	for _, m := range []ipc.Message{click, &ipc.Key{Code: "Tab", Down: true}, &ipc.Key{Code: "Enter", Down: true}} {
		h.handle(e.l, e.cp, m)
		if e.cp.fieldLook == nil {
			t.Fatalf("%T: not to be looked for", m)
		}
		looks := r.looks
		if h.lookField(e.cp); r.looks != looks+1 || e.cp.fieldLook != nil {
			t.Errorf("%T: %d looks", m, r.looks-looks)
		}
	}
	h.handle(e.l, e.cp, click)
	looks := r.looks
	e.lock.signal(scene.Locked)
	if h.lookField(e.cp); r.looks != looks {
		t.Error("looked for a field while locked")
	}
	e.lock.signal(scene.Unlocked)
	h.handle(e.l, e.cp, click)
	h.watchField(e.l, e.cp, off)
	if h.lookField(e.cp); r.looks != looks || e.cp.fieldLook != nil {
		t.Error("looked after the gateway stopped asking")
	}
}

// lateFieldReg is a password field that gets the focus after the helper looked
type lateFieldReg struct {
	*fakeFieldReg
	after int // looks before that
}

func (r *lateFieldReg) EndLook() { r.password = r.looks >= r.after }

// A password field that gets the focus between the look and the text: it is typed as keys, or refused
func TestPasswordFieldJustBeforeText(t *testing.T) {
	for _, method := range []string{ipc.TextMethodIBus, ipc.TextMethodClipboard} {
		t.Run(method, func(t *testing.T) { passwordFieldJustBeforeText(t, method) })
	}
}

func passwordFieldJustBeforeText(t *testing.T, method string) {
	e := newSecureEnv(t, ipc.LayoutJP)
	r := &lateFieldReg{fakeFieldReg: &fakeFieldReg{fakeReg: &fakeReg{global: ibus.EngineName}}, after: 1}
	h := newTestHelper(t, "auto", nil, nil)
	h.log, h.keeper.Log = e.h.log, e.h.log
	h.keeper.Connect = func(func(string)) (ibus.Registered, error) { return r, nil }
	e.h = h
	h.setupText(e.cp)
	h.setTextMethod(e.cp, method)
	e.logs.Reset()
	e.sent.controls()
	e.text("a")
	r.password, r.looks = false, 0
	e.text("あ")
	if got := e.s.takeKeys(); !slices.Equal(got, []string{"30 true", "30 false"}) || len(r.commits) != 0 || len(e.s.clip) != 0 {
		t.Errorf("keys %v, committed %v, on the clipboard %v", got, r.commits, e.s.clip)
	}
	if got := e.sent.controls(); !slices.Equal(got, []string{"secure_input_refused"}) {
		t.Errorf("sent %v", got)
	}
	if e.l.counts != (ipc.InputCounts{SecureInputSends: 1}) || e.logs.Len() != 0 {
		t.Errorf("counts %+v, log:\n%s", e.l.counts, e.logs)
	}
}

// Text that cannot be typed on the host layout (kana, kanji) is refused as a whole
func TestSecureRefusesUntypeable(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.lock.signal(scene.Locked)
	e.sent.controls()
	for _, s := range []string{"あ", "pass漢字", "ｐａｓｓ"} {
		e.text(s)
	}
	if k := e.s.takeKeys(); len(k) != 0 {
		t.Fatalf("typed %v", k)
	}
	if got := e.sent.controls(); !slices.Equal(got, []string{"secure_input_refused", "secure_input_refused", "secure_input_refused"}) {
		t.Fatalf("sent %v", got)
	}
	if e.l.counts != (ipc.InputCounts{}) || e.logs.Len() != 0 {
		t.Fatalf("counts %+v logs %s", e.l.counts, e.logs)
	}
}

// Committed text dropped because IBus has no focused input target: the client is told with text_undelivered (at most
// once per second; nothing about the text), other failures do not tell it
func TestTextUndelivered(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.sent.controls()
	e.cp.method = ipc.TextMethodIBus
	e.cp.in.SetTextCommitter(failCommitter{ibus.ErrNoFocus})
	e.text("あ")
	e.text("い") // within a second: not sent again
	if got := e.sent.controls(); !slices.Equal(got, []string{ipc.CtrlTextUndelivered}) {
		t.Fatalf("sent %v", got)
	}
	e.l.undeliveredAt = time.Now().Add(-2 * time.Second)
	e.text("う")
	if got := e.sent.controls(); !slices.Equal(got, []string{ipc.CtrlTextUndelivered}) {
		t.Fatalf("sent %v after a second", got)
	}
	e.l.undeliveredAt = time.Time{}
	e.cp.in.SetTextCommitter(failCommitter{errors.New("other")})
	e.text("え")
	if got := e.sent.controls(); len(got) != 0 {
		t.Fatalf("sent %v for another error", got)
	}
	for _, s := range []string{"あ", "い", "う", "え"} {
		if strings.Contains(e.logs.String(), s) {
			t.Fatalf("the text was logged:\n%s", e.logs)
		}
	}
}

// A lock that happened just before the text (no signal yet) is honoured: the state is read again for text
func TestSceneChangeJustBeforeText(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.lock.set(scene.Locked)
	e.text("pw")
	if k := e.s.takeKeys(); len(k) != 4 {
		t.Fatalf("keys %v", k)
	}
	if len(e.s.clip) != 0 || e.l.counts.TextClipboard != 0 || e.l.counts.SecureInputSends != 1 {
		t.Fatalf("clip %v counts %+v", e.s.clip, e.l.counts)
	}
	// Unlocking returns to the normal path at once
	e.lock.signal(scene.Unlocked)
	e.text("日本語")
	if !slices.Equal(e.s.clip, []string{"日本語"}) || e.l.counts.TextClipboard != 1 || e.l.counts.TextClipboardChars != 3 {
		t.Fatalf("clip %v counts %+v", e.s.clip, e.l.counts)
	}
	e.s.takeKeys() // the paste keys
	// A password field focused just before the text
	e.cp.scene.SetPassword(true)
	e.text("x")
	if len(e.s.clip) != 1 || len(e.s.takeKeys()) != 2 {
		t.Fatal("password field ignored")
	}
}

// With the lock state unknown the clipboard text method is not used (keystrokes instead); keys are injected but not
// counted
func TestUnknownLockAvoidsClipboard(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.lock.signal(scene.LockUnknown)
	e.text("ab")
	if len(e.s.clip) != 0 || len(e.s.takeKeys()) != 4 {
		t.Fatalf("clip %v", e.s.clip)
	}
	e.key("KeyA", true)
	if len(e.s.takeKeys()) != 1 || e.l.counts.Keys != 0 {
		t.Fatalf("counts %+v", e.l.counts)
	}
}

// key_source: keys from the key-input field are never counted as keys; direct keys only in the normal scene. The
// source applies exactly from the message that follows it
func TestKeySourceCounting(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	src := func(s string) { e.h.handleLink(e.l, e.cp, &ipc.Control{Kind: ipc.CtrlKeySource, Source: s}) }
	press := func() { e.key("KeyA", true); e.key("KeyA", false) }
	press() // direct, normal: counted
	src(ipc.KeySourceKeyField)
	e.logs.Reset()
	press()
	press()
	if e.logs.Len() != 0 {
		t.Fatalf("keys of the key-input field logged:\n%s", e.logs)
	}
	e.key("KeyB", true)
	e.h.handle(e.l, e.cp, &ipc.Control{Kind: ipc.CtrlReleaseAll})
	if strings.Contains(e.logs.String(), "char-key") {
		t.Fatalf("release after the key-input field logged:\n%s", e.logs)
	}
	src(ipc.KeySourceDirect)
	press() // counted
	if e.l.counts.Keys != 2 {
		t.Fatalf("normal scene: %+v", e.l.counts)
	}
	// Secure scenes: never keys; one secure_input_sends per scene, from either source
	e.logs.Reset()
	e.cp.scene.SetPassword(true)
	press()
	src(ipc.KeySourceKeyField)
	press()
	e.lock.signal(scene.Locked)
	press()
	src(ipc.KeySourceDirect)
	press()
	if e.l.counts.Keys != 2 || e.l.counts.SecureInputSends != 2 {
		t.Fatalf("secure scenes: %+v", e.l.counts)
	}
	if e.logs.Len() != 0 {
		t.Fatalf("secure keys logged:\n%s", e.logs)
	}
}

// Normal scene: keys and text are counted per path; input_counts_request returns and resets them
func TestInputCounts(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.key("KeyA", true)
	e.key("KeyA", false)
	e.text("日本語")
	e.sent.controls()
	if !e.h.handleLink(e.l, e.cp, &ipc.Control{Kind: ipc.CtrlInputCountsRequest}) {
		t.Fatal("not handled")
	}
	e.sent.mu.Lock()
	c := e.sent.msgs[0].(*ipc.Control).Counts
	e.sent.msgs = nil
	e.sent.mu.Unlock()
	if *c != (ipc.InputCounts{Keys: 1, TextClipboard: 1, TextClipboardChars: 3}) {
		t.Fatalf("counts %+v", *c)
	}
	if e.l.counts != (ipc.InputCounts{}) {
		t.Fatal("not reset")
	}
	// Debug lines in the normal scene: masked key names, the text length but never the text
	if !strings.Contains(e.logs.String(), "msg=KEY") || strings.Contains(e.logs.String(), "日本語") ||
		strings.Contains(e.logs.String(), "KeyA") {
		t.Fatalf("logs:\n%s", e.logs)
	}
}

// host_layout from the gateway overrides the detected layout
func TestHostLayoutControl(t *testing.T) {
	e := newSecureEnv(t, "")
	e.h.handleLink(e.l, e.cp, &ipc.Control{Kind: ipc.CtrlHostLayout, Layout: ipc.LayoutUS})
	e.cp.scene.SetPassword(true)
	e.text("@")
	if got := e.s.takeKeys(); !slices.Equal(got, []string{"42 true", "3 true", "3 false", "42 false"}) {
		t.Fatalf("keys %v", got)
	}
}

// Clipboard offers are refused while the screen is not shared, and handled by the manager while it is
func TestClipMessagesRouting(t *testing.T) {
	e := newSecureEnv(t, ipc.LayoutJP)
	e.h.handleLink(e.l, nil, &ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "text", Items: []ipc.ClipItem{{Size: 1}}})
	p := &ipc.ClipPolicy{ToHost: []string{"text"}, ToClient: []string{}, MaxText: 1024, MaxImage: 1 << 20,
		MaxFile: 1 << 20, MaxFiles: 1, MaxTotal: 1 << 20, Rate: 1 << 20}
	e.h.handleLink(e.l, e.cp, &ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: p})
	e.h.handleLink(e.l, e.cp, &ipc.ClipControl{Kind: ipc.ClipOffer, ID: 2, ClipKind: "text", Items: []ipc.ClipItem{{Size: 1}}})
	// A secure scene pauses clipboard sharing
	e.cp.scene.SetPassword(true)
	e.h.handleLink(e.l, e.cp, &ipc.ClipControl{Kind: ipc.ClipOffer, ID: 3, ClipKind: "text", Items: []ipc.ClipItem{{Size: 1}}})
	var got []string
	e.sent.mu.Lock()
	for _, m := range e.sent.msgs {
		if c, ok := m.(*ipc.ClipControl); ok {
			got = append(got, c.Kind+" "+c.Reason)
		}
	}
	e.sent.mu.Unlock()
	// (a password field pauses new transfers; only the lock screen aborts running ones)
	want := []string{"clip_reject disabled", "clip_accept ", "clip_reject locked"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}
