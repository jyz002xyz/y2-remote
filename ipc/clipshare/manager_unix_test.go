//go:build unix

package clipshare

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// testTextTypes are the types text is offered under in the tests (like the Linux helper's list).
var testTextTypes = []string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING"}

// fakeHost is a host clipboard in memory.
type fakeHost struct {
	mu       sync.Mutex
	disabled bool
	set      []Content
	foreign  map[string][]byte // content offered by another owner
	reads    []string
}

func (h *fakeHost) ClipboardEnabled() bool { return !h.disabled }
func (h *fakeHost) SetClipboard(c Content) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.set = append(h.set, c)
	return nil
}
func (h *fakeHost) ReadClipboard(_ context.Context, mime string, limit int64) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads = append(h.reads, mime)
	b, ok := h.foreign[mime]
	if !ok {
		return nil, os.ErrNotExist
	}
	if int64(len(b)) > limit {
		return nil, ErrTooLarge
	}
	return slices.Clone(b), nil
}
func (h *fakeHost) last() Content {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.set) == 0 {
		return Content{}
	}
	return h.set[len(h.set)-1]
}

// fakeGateway records what the manager sends.
type fakeGateway struct {
	mu   sync.Mutex
	msgs []ipc.Message
}

func (g *fakeGateway) send(m ipc.Message) error {
	if err := m.Validate(); err != nil {
		panic("manager sent an invalid message: " + err.Error())
	}
	if d, ok := m.(*ipc.ClipData); ok { // like ipc.Conn.Send, the data may be reused after the call
		c := *d
		c.Data = slices.Clone(d.Data)
		m = &c
	}
	g.mu.Lock()
	g.msgs = append(g.msgs, m)
	g.mu.Unlock()
	return nil
}

// take returns and forgets the control messages sent so far (chunks are returned separately).
func (g *fakeGateway) take() ([]*ipc.ClipControl, []*ipc.ClipData) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var cs []*ipc.ClipControl
	var ds []*ipc.ClipData
	for _, m := range g.msgs {
		switch v := m.(type) {
		case *ipc.ClipControl:
			cs = append(cs, v)
		case *ipc.ClipData:
			ds = append(ds, v)
		}
	}
	g.msgs = nil
	return cs, ds
}

// fakeClock is a clock that only moves on Sleep and advance.
type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	slept   time.Duration
	onSleep func()
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) sleep(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.slept += d
	f := c.onSleep
	c.mu.Unlock()
	if f != nil {
		f()
	}
}
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	m    *Manager
	host *fakeHost
	gw   *fakeGateway
	clk  *fakeClock
	dir  string
	logs *bytes.Buffer
}

func defaultPolicy() *ipc.ClipPolicy {
	return &ipc.ClipPolicy{ToHost: []string{"text", "image", "file"}, ToClient: []string{"text", "image", "file"},
		MaxText: 1 << 20, MaxImage: 32 << 20, MaxFile: 256 << 20, MaxFiles: 20, MaxTotal: 1 << 30, Rate: 8 << 20}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{host: &fakeHost{}, gw: &fakeGateway{}, clk: &fakeClock{t: time.Unix(1_000_000, 0)},
		dir: filepath.Join(t.TempDir(), "Downloads", "y2-remote"), logs: &bytes.Buffer{}}
	var lmu sync.Mutex
	h := slog.NewTextHandler(lockedWriter{&lmu, e.logs}, &slog.HandlerOptions{Level: slog.LevelDebug})
	e.m = &Manager{Host: e.host, Send: e.gw.send, Dir: e.dir, Log: slog.New(h), TextTypes: testTextTypes,
		Now: e.clk.now, Sleep: e.clk.sleep, MinFree: 1, Free: func(ReceiveDir) (uint64, error) { return 1 << 40, nil }}
	e.m.SetPolicy(defaultPolicy())
	t.Cleanup(func() {
		e.m.Close()
		lmu.Lock()
		defer lmu.Unlock()
		for _, s := range secrets {
			if strings.Contains(e.logs.String(), s) {
				t.Errorf("log contains %q:\n%s", s, e.logs.String())
			}
		}
	})
	return e
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// secrets are strings that appear only in contents, names and sizes used by the tests; none may reach the log.
var secrets = []string{"hunter2", "secret-name", "report", "12345", "kind=", "size=", "name=", "names=", "text", "image"}

func (e *env) ctl(c *ipc.ClipControl) {
	if err := c.Validate(); err != nil {
		panic(err)
	}
	e.m.HandleControl(c)
}

// sendItems sends the items as chunks of at most chunk bytes.
func (e *env) sendItems(id uint32, items [][]byte, chunk int) {
	for i, b := range items {
		for off := 0; off < len(b); off += chunk {
			end := min(off+chunk, len(b))
			e.m.HandleData(&ipc.ClipData{ID: id, Item: uint16(i), Offset: uint64(off), Data: b[off:end]})
		}
	}
}

func expect(t *testing.T, got []*ipc.ClipControl, want ...ipc.ClipControl) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d messages %+v, want %+v", len(got), deref(got), want)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.Kind || g.ID != w.ID || g.Reason != w.Reason || g.ClipKind != w.ClipKind ||
			g.Secret != w.Secret || (w.Names != nil && !slices.Equal(g.Names, w.Names)) ||
			(w.Items != nil && !slices.Equal(g.Items, w.Items)) {
			t.Fatalf("message %d: got %+v, want %+v", i, *g, w)
		}
	}
}

func deref(cs []*ipc.ClipControl) []ipc.ClipControl {
	var out []ipc.ClipControl
	for _, c := range cs {
		out = append(out, *c)
	}
	return out
}

func items(sizes ...int) []ipc.ClipItem {
	var out []ipc.ClipItem
	for _, s := range sizes {
		out = append(out, ipc.ClipItem{Size: int64(s)})
	}
	return out
}

// testPNG returns a minimal valid PNG (1x1, RGBA).
func testPNG() []byte {
	b := append([]byte(nil), pngSignature...)
	ihdr := []byte("IHDR")
	ihdr = binary.BigEndian.AppendUint32(ihdr, 1)
	ihdr = binary.BigEndian.AppendUint32(ihdr, 1)
	ihdr = append(ihdr, 8, 6, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 13)
	b = append(b, ihdr...)
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(ihdr))
	idat := []byte("IDATxx")
	b = binary.BigEndian.AppendUint32(b, 2)
	b = append(b, idat...)
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(idat))
	return append(b, pngEnd...)
}

// setPNGSize changes the size in the header of a PNG made by testPNG.
func setPNGSize(b []byte, w, h uint32) {
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
}

func TestTextToHost(t *testing.T) {
	e := newEnv(t)
	text := []byte("hunter2 日本語")
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 7, ClipKind: "text", Items: items(len(text))})
	e.sendItems(7, [][]byte{text}, 4)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 7})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: 7}, ipc.ClipControl{Kind: ipc.ClipDone, ID: 7})
	c := e.host.last()
	if len(c.Types) != len(testTextTypes) {
		t.Fatalf("types %v", c.Types)
	}
	for _, mt := range testTextTypes {
		if !bytes.Equal(c.Types[mt], text) {
			t.Fatalf("%s: %q", mt, c.Types[mt])
		}
	}
	// Invalid UTF-8 is not put on the clipboard
	bad := []byte{0xff, 0xfe}
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 8, ClipKind: "text", Items: items(2)})
	e.sendItems(8, [][]byte{bad}, 16)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 8})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: 8}, ipc.ClipControl{Kind: ipc.ClipAbort, ID: 8, Reason: "error"})
	if len(e.host.set) != 1 {
		t.Fatal("invalid text reached the clipboard")
	}
}

func TestImageToHost(t *testing.T) {
	e := newEnv(t)
	png := testPNG()
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "image", Items: items(len(png))})
	e.sendItems(1, [][]byte{png}, 10)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 1})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: 1}, ipc.ClipControl{Kind: ipc.ClipDone, ID: 1})
	if c := e.host.last(); !bytes.Equal(c.Types[MIMEPNG], png) || len(c.Types) != 1 {
		t.Fatalf("clipboard %v", c.Types)
	}
	// Not a PNG (a JPEG header), or a truncated PNG
	for i, b := range [][]byte{[]byte("\xff\xd8\xff\xe0hunter2"), png[:len(png)-3]} {
		id := uint32(2 + i)
		e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: id, ClipKind: "image", Items: items(len(b))})
		e.sendItems(id, [][]byte{b}, 100)
		e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: id})
		cs, _ = e.gw.take()
		expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: id}, ipc.ClipControl{Kind: ipc.ClipAbort, ID: id, Reason: "error"})
	}
}

func TestValidPNG(t *testing.T) {
	p := testPNG()
	if !ValidPNG(p) {
		t.Fatal("valid PNG refused")
	}
	bad := slices.Clone(p)
	bad[16+3] = 0 // width 0 (and the CRC no longer matches)
	if ValidPNG(bad) {
		t.Fatal("bad IHDR accepted")
	}
	bad = slices.Clone(p)
	bad[25] = 7 // unknown colour type
	if ValidPNG(bad) {
		t.Fatal("bad colour type accepted")
	}
	for _, c := range []struct {
		w, h uint32
		want bool
	}{{7680, 4320, true}, {10000, 10000, true}, {10001, 10000, false}, {1<<31 - 1, 1<<31 - 1, false}} {
		b := slices.Clone(p)
		setPNGSize(b, c.w, c.h)
		if ValidPNG(b) != c.want {
			t.Errorf("%dx%d: accepted %v", c.w, c.h, !c.want)
		}
	}
	const idat = 33 // offset of the IDAT chunk
	if ValidPNG(append(slices.Clone(p[:idat]), pngEnd...)) {
		t.Error("a PNG without image data accepted")
	}
	bad = slices.Clone(p)
	binary.BigEndian.PutUint32(bad[idat:], 1<<31)
	if ValidPNG(bad) {
		t.Error("a chunk longer than the file accepted")
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestFilesToHost(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "report.pdf"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := [][]byte{[]byte("hunter2 file one"), {}, bytes.Repeat([]byte("x"), 40000)}
	offer := []ipc.ClipItem{{Size: 16, Name: "report.pdf"}, {Size: 0, Name: "../../.secret-name"},
		{Size: 40000, Name: "CON.txt"}}
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 3, ClipKind: "file", Items: offer})
	e.sendItems(3, files, ipc.MaxClipChunk)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 3})
	cs, _ := e.gw.take()
	names := []string{"report (2).pdf", "_._.._.secret-name", "_CON.txt"}
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: 3}, ipc.ClipControl{Kind: ipc.ClipDone, ID: 3, Names: names})
	if fi, _ := os.Stat(e.dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode().Perm())
	}
	for i, n := range names {
		p := filepath.Join(e.dir, n)
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
			t.Fatalf("%d: %v %v", i, fi, err)
		}
		if b, _ := os.ReadFile(p); !bytes.Equal(b, files[i]) {
			t.Fatalf("%d: content differs", i)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "report.pdf")); string(b) != "old" {
		t.Fatal("existing file was overwritten")
	}
	c := e.host.last()
	gnome := string(c.Types[MIMEGnomeCopied])
	if !strings.HasPrefix(gnome, "copy\nfile://") || !strings.Contains(gnome, "report%20%282%29.pdf") {
		t.Fatalf("gnome-copied-files %q", gnome)
	}
	got := ParseFileList(c.Types[MIMEURIList], false)
	if len(got) != 3 || got[0] != filepath.Join(e.dir, names[0]) {
		t.Fatalf("uri-list %q", got)
	}
	if len(listDir(t, e.dir)) != 4 {
		t.Fatalf("files %v", listDir(t, e.dir))
	}
}

func TestOfferRejections(t *testing.T) {
	e := newEnv(t)
	small := items(10)
	// No policy yet: disabled
	m2 := &Manager{Host: e.host, Send: e.gw.send, Dir: e.dir, Log: e.m.Log}
	m2.HandleControl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "text", Items: small})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 1, Reason: "disabled"})

	// Kind disabled by the effective policy (even if the gateway passed it on)
	p := defaultPolicy()
	p.ToHost = []string{"text"}
	p.MaxText = 1024
	e.m.SetPolicy(p)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 2, ClipKind: "file", Items: []ipc.ClipItem{{Size: 1, Name: "a"}}})
	// Over the limit
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 3, ClipKind: "text", Items: items(2048)})
	// Busy
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 4, ClipKind: "text", Items: small})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 5, ClipKind: "text", Items: small})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 2, Reason: "disabled"},
		ipc.ClipControl{Kind: ipc.ClipReject, ID: 3, Reason: "too_large"},
		ipc.ClipControl{Kind: ipc.ClipAccept, ID: 4}, ipc.ClipControl{Kind: ipc.ClipReject, ID: 5, Reason: "busy"})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipAbort, ID: 4, Reason: "canceled"})

	// Too many files, total too large, no space
	e.m.SetPolicy(defaultPolicy())
	var many []ipc.ClipItem
	for i := range 21 {
		many = append(many, ipc.ClipItem{Size: 1, Name: "f" + string(rune('a'+i))})
	}
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 6, ClipKind: "file", Items: many})
	e.m.Free = func(ReceiveDir) (uint64, error) { return 100 << 20, nil }
	e.m.MinFree = 64 << 20
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 7, ClipKind: "file", Items: []ipc.ClipItem{{Size: 40 << 20, Name: "a"}}})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 6, Reason: "too_large"},
		ipc.ClipControl{Kind: ipc.ClipReject, ID: 7, Reason: "no_space"})

	// Clipboard not enabled in Mutter
	e.host.disabled = true
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 8, ClipKind: "text", Items: small})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 8, Reason: "disabled"})
}

// The receive directory may not be a symbolic link (files are then not received)
func TestSymlinkedDirectoryRefused(t *testing.T) {
	e := newEnv(t)
	real := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, e.dir); err != nil {
		t.Fatal(err)
	}
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "file", Items: []ipc.ClipItem{{Size: 1, Name: "a"}}})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 1, Reason: "disabled"})
	if len(listDir(t, real)) != 0 {
		t.Fatal("wrote through the symbolic link")
	}
}

func startFileTransfer(t *testing.T, e *env, id uint32) {
	t.Helper()
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: id, ClipKind: "file",
		Items: []ipc.ClipItem{{Size: 10, Name: "a"}, {Size: 20, Name: "b"}}})
	e.m.HandleData(&ipc.ClipData{ID: id, Item: 0, Offset: 0, Data: []byte("0123456789")})
	e.m.HandleData(&ipc.ClipData{ID: id, Item: 1, Offset: 0, Data: []byte("01234")})
	if n := len(listDir(t, e.dir)); n != 2 {
		t.Fatalf("expected 2 partial files, got %d", n)
	}
}

// Aborts and violations delete partial files and commit nothing
func TestAbortCleansUp(t *testing.T) {
	cases := []struct {
		name   string
		act    func(e *env)
		reason string // clip_abort sent by the helper ("" for none)
	}{
		{"client abort", func(e *env) { e.ctl(&ipc.ClipControl{Kind: ipc.ClipAbort, ID: 9, Reason: "canceled"}) }, ""},
		{"gap", func(e *env) {
			e.m.HandleData(&ipc.ClipData{ID: 9, Item: 1, Offset: 7, Data: []byte("x")})
		}, "error"},
		{"skipped item rest", func(e *env) {
			e.m.HandleData(&ipc.ClipData{ID: 9, Item: 2, Offset: 0, Data: []byte("x")})
		}, "error"},
		{"past the size", func(e *env) {
			e.m.HandleData(&ipc.ClipData{ID: 9, Item: 1, Offset: 5, Data: bytes.Repeat([]byte("x"), 16)})
		}, "too_large"},
		{"end too early", func(e *env) { e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 9}) }, "error"},
		{"stall", func(e *env) { e.clk.advance(StallTimeout + time.Second); e.m.Tick() }, "timeout"},
		{"lock", func(e *env) { e.m.SetScene(true, true) }, "locked"},
		{"policy", func(e *env) {
			p := defaultPolicy()
			p.ToHost = []string{"text"}
			e.m.SetPolicy(p)
		}, "canceled"},
		{"close", func(e *env) { e.m.Close() }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			startFileTransfer(t, e, 9)
			e.gw.take()
			c.act(e)
			cs, _ := e.gw.take()
			if c.reason == "" {
				expect(t, cs)
			} else {
				expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAbort, ID: 9, Reason: c.reason})
			}
			if left := listDir(t, e.dir); len(left) != 0 {
				t.Fatalf("files left: %v", left)
			}
			if len(e.host.set) != 0 {
				t.Fatal("something reached the clipboard")
			}
			// A new transfer can start (not busy), unless closed
			if c.name != "close" && c.name != "lock" && c.name != "policy" {
				e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 10, ClipKind: "text", Items: items(1)})
				cs, _ = e.gw.take()
				expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: 10})
			}
		})
	}
}

// Progress keeps a transfer alive; only a stall aborts it
func TestStallTimeoutCountsFromProgress(t *testing.T) {
	e := newEnv(t)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "text", Items: items(3)})
	for i := range 3 {
		e.clk.advance(20 * time.Second)
		e.m.Tick()
		e.m.HandleData(&ipc.ClipData{ID: 1, Offset: uint64(i), Data: []byte("a")})
	}
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 1})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAccept, ID: 1}, ipc.ClipControl{Kind: ipc.ClipDone, ID: 1})
}

func TestLockedAndPaused(t *testing.T) {
	e := newEnv(t)
	e.host.foreign = map[string][]byte{"text/plain;charset=utf-8": []byte("hunter2")}
	e.m.SetScene(false, true)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "text", Items: items(1)})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: "text"})
	e.m.OwnerChanged(false, []string{"text/plain;charset=utf-8"})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 1, Reason: "locked"},
		ipc.ClipControl{Kind: ipc.ClipReject, ID: 2, Reason: "locked"})
	if len(e.host.reads) != 0 {
		t.Fatal("the clipboard was read while locked")
	}
	// Password field: paused the same way
	e.m.SetScene(true, false)
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 3, ClipKind: "text", Items: items(1)})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 3, Reason: "locked"})
	// Back to normal: the current host content is announced
	e.m.SetScene(false, false)
	e.m.Wait()
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: "text", Items: items(7)})
}

// Leaving a password field announces only what was not announced before: a device that copies by itself would overwrite
// its own clipboard with old content
func TestPasswordFieldAnnouncesNothingAgain(t *testing.T) {
	text := []string{"text/plain;charset=utf-8"}
	available := ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: "text", Items: items(7)}
	for _, c := range []struct {
		name  string
		while func(e *env) // in the password field
		want  bool
	}{
		{"nothing changed", func(*env) {}, false},
		{"copied", func(e *env) { e.m.OwnerChanged(false, text) }, true},
		{"written by y2-remote", func(e *env) { e.m.OwnerChanged(true, nil) }, false},
		{"another policy", func(e *env) { e.m.SetPolicy(e.m.policy) }, true},
		{"locked too", func(e *env) { e.m.SetScene(true, true); e.m.SetScene(true, false) }, true},
	} {
		e := newEnv(t)
		e.host.foreign = map[string][]byte{text[0]: []byte("hunter2")}
		e.m.OwnerChanged(false, text)
		cs, _ := e.gw.take()
		expect(t, cs, available)
		for range 2 {
			e.m.SetScene(true, false)
			e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: "text"})
			c.while(e)
			e.m.SetScene(false, false)
			e.m.Wait()
			want := []ipc.ClipControl{{Kind: ipc.ClipReject, ID: 2, Reason: "locked"}}
			if c.want {
				want = append(want, available)
			}
			cs, _ = e.gw.take()
			t.Log(c.name)
			expect(t, cs, want...)
		}
		if c.name == "nothing changed" { // what was announced before can still be fetched
			if e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 3, ClipKind: "text"}); e.m.out == nil {
				t.Error("not sent after the password field")
			}
		}
	}
}

// Every copy on the host is announced, also of the same content again: before, in and after a password field
func TestEveryCopyIsAnnounced(t *testing.T) {
	text := []string{"text/plain;charset=utf-8"}
	e := newEnv(t)
	for _, c := range []string{"hunter2", "hunter2", "other", "other", "hunter2"} {
		for _, inField := range []bool{false, true, false} {
			e.host.foreign = map[string][]byte{text[0]: []byte(c)}
			e.m.SetScene(inField, false)
			e.m.OwnerChanged(false, text)
			e.m.SetScene(false, false)
			e.m.Wait()
			cs, _ := e.gw.take()
			expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: "text", Items: items(len(c))})
		}
	}
}

// A read that ends in the password field is announced afterwards
func TestReadEndsInPasswordField(t *testing.T) {
	e := newEnv(t)
	e.host.foreign = map[string][]byte{"text/plain;charset=utf-8": []byte("hunter2")}
	e.m.Host = &slowHost{e.host, func(context.Context) { e.m.SetScene(true, false) }}
	e.m.OwnerChanged(false, []string{"text/plain;charset=utf-8"})
	cs, _ := e.gw.take()
	expect(t, cs)
	e.m.Host = e.host
	e.m.SetScene(false, false)
	e.m.Wait()
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: "text", Items: items(7)})
}

// slowHost calls onRead while the clipboard is being read.
type slowHost struct {
	*fakeHost
	onRead func(ctx context.Context)
}

func (h *slowHost) ReadClipboard(ctx context.Context, mime string, limit int64) ([]byte, error) {
	h.onRead(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.fakeHost.ReadClipboard(ctx, mime, limit)
}

// Close does not wait for an application that does not hand over its content: the helper clears the clipboard after it
func TestCloseEndsRead(t *testing.T) {
	e := newEnv(t)
	reading := make(chan struct{})
	e.m.Host = &slowHost{e.host, func(ctx context.Context) {
		close(reading)
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("the read was not given up")
		}
	}}
	e.host.foreign = map[string][]byte{"text/plain;charset=utf-8": []byte("hunter2")}
	e.m.SetScene(true, false)
	e.m.OwnerChanged(false, []string{"text/plain;charset=utf-8"})
	e.m.SetScene(false, false) // reads in the background
	<-reading
	e.m.Close()
	cs, _ := e.gw.take()
	expect(t, cs)
}

// An owner change that waits for the lock counts already: what was read may be the new owner's content, whose mark of
// secret content is not known yet
func TestOwnerChangeWhileAnnouncing(t *testing.T) {
	e := newEnv(t)
	e.host.foreign = map[string][]byte{"text/plain;charset=utf-8": []byte("hunter2")}
	e.m.Host = &slowHost{e.host, func(context.Context) { e.m.owners.Add(1) }}
	e.m.OwnerChanged(false, []string{"text/plain;charset=utf-8"})
	e.m.owners.Add(-1)
	cs, _ := e.gw.take()
	expect(t, cs)
}

func TestOwnWritesNotAnnounced(t *testing.T) {
	e := newEnv(t)
	e.m.OwnerChanged(true, nil)
	cs, _ := e.gw.take()
	expect(t, cs)
	// After our own write, a fetch finds nothing
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: "text"})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 1, Reason: "empty"})
}

func TestSecretContent(t *testing.T) {
	e := newEnv(t)
	e.host.foreign = map[string][]byte{"text/plain;charset=utf-8": []byte("hunter2"), MIMESecret: []byte("secret")}
	e.m.OwnerChanged(false, []string{"text/plain;charset=utf-8", MIMESecret})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: "text"})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable, Secret: true},
		ipc.ClipControl{Kind: ipc.ClipReject, ID: 1, Reason: "secret"})
	if len(e.host.reads) != 0 {
		t.Fatal("secret content was read")
	}
}

// fetchAll runs a host -> client transfer and returns the reassembled items.
func fetchAll(t *testing.T, e *env, id uint32, kind string) ([]*ipc.ClipControl, [][]byte) {
	t.Helper()
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: id, ClipKind: kind})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipAccept, ID: id})
	e.m.Wait()
	cs, ds := e.gw.take()
	var out [][]byte
	for _, d := range ds {
		for int(d.Item) >= len(out) {
			out = append(out, nil)
		}
		if uint64(len(out[d.Item])) != d.Offset {
			t.Fatalf("chunk out of order")
		}
		out[d.Item] = append(out[d.Item], d.Data...)
	}
	return cs, out
}

func TestTextToClient(t *testing.T) {
	e := newEnv(t)
	text := bytes.Repeat([]byte("hunter2 "), 10000) // 80000 bytes
	e.host.foreign = map[string][]byte{"UTF8_STRING": text, "text/html": []byte("<b>x</b>")}
	e.m.OwnerChanged(false, []string{"text/html", "UTF8_STRING"})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: "text", Items: items(len(text))})
	if slices.Contains(e.host.reads, "text/html") {
		t.Fatal("HTML was read")
	}
	e.clk.mu.Lock()
	e.clk.slept = 0
	e.clk.mu.Unlock()
	cs, got := fetchAll(t, e, 5, "text")
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipOffer, ID: 5, ClipKind: "text", Items: items(len(text))},
		ipc.ClipControl{Kind: ipc.ClipEnd, ID: 5})
	if len(got) != 1 || !bytes.Equal(got[0], text) {
		t.Fatal("content differs")
	}
	// Paced at the rate (8 MiB/s): about 80000/8 MiB seconds
	want := time.Duration(float64(len(text)) / float64(8<<20) * float64(time.Second))
	if d := e.clk.slept; d < want*9/10 || d > want*11/10 {
		t.Fatalf("slept %v, want about %v", d, want)
	}
	// Busy while the transfer waits for clip_done; done ends it
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 6, ClipKind: "text"})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipDone, ID: 5})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 7, ClipKind: "image"})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipReject, ID: 6, Reason: "busy"},
		ipc.ClipControl{Kind: ipc.ClipReject, ID: 7, Reason: "empty"})
	// Waiting for clip_accept or clip_done stalls out after 30 s
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 8, ClipKind: "text"})
	e.clk.advance(StallTimeout + time.Second)
	e.m.Tick()
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipOffer, ID: 8, ClipKind: "text"},
		ipc.ClipControl{Kind: ipc.ClipAbort, ID: 8, Reason: "timeout"})
}

func TestToClientPolicy(t *testing.T) {
	e := newEnv(t)
	e.host.foreign = map[string][]byte{MIMEPNG: testPNG(), "text/plain": []byte("x")}
	p := defaultPolicy()
	p.ToClient = []string{"text"}
	e.m.SetPolicy(p)
	// An image is not shared when images are disabled (and its text alternative is not used instead)
	e.m.OwnerChanged(false, []string{MIMEPNG, "text/plain"})
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: "image"})
	cs, _ := e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable}, ipc.ClipControl{Kind: ipc.ClipReject, ID: 1, Reason: "disabled"})
	// Too large: announced as nothing, fetch says too_large
	p = defaultPolicy()
	p.MaxImage = 10
	e.m.SetPolicy(p)
	e.m.Wait()
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: "image"})
	cs, _ = e.gw.take()
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable}, ipc.ClipControl{Kind: ipc.ClipReject, ID: 2, Reason: "too_large"})
	// Nothing at all is announced when to_client is off
	p.ToClient = []string{}
	e.m.SetPolicy(p)
	e.m.Wait()
	e.m.OwnerChanged(false, []string{"text/plain"})
	cs, _ = e.gw.take()
	expect(t, cs)
}

func TestFilesToClient(t *testing.T) {
	e := newEnv(t)
	src := t.TempDir()
	a := filepath.Join(src, "report one.txt")
	b := filepath.Join(src, "secret-name.bin")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(a, []byte("hunter2"), 0o644))
	must(os.WriteFile(b, bytes.Repeat([]byte{1}, 20000), 0o600))
	must(os.Mkdir(filepath.Join(src, "dir"), 0o700))
	must(os.Symlink(a, filepath.Join(src, "link")))
	must(syscall.Mkfifo(filepath.Join(src, "fifo"), 0o600))
	paths := []string{a, filepath.Join(src, "dir"), filepath.Join(src, "link"), filepath.Join(src, "fifo"), b,
		filepath.Join(src, "missing")}
	list := FileListContent(paths)
	e.host.foreign = list
	e.m.OwnerChanged(false, []string{"text/plain", MIMEGnomeCopied, MIMEURIList})
	want := []ipc.ClipItem{{Size: 7, Name: "report one.txt"}, {Size: 20000, Name: "secret-name.bin"}}
	cs, got := fetchAll(t, e, 4, "file")
	expect(t, cs, ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: "file", Items: want},
		ipc.ClipControl{Kind: ipc.ClipOffer, ID: 4, ClipKind: "file", Items: want}, ipc.ClipControl{Kind: ipc.ClipEnd, ID: 4})
	if len(got) != 2 || string(got[0]) != "hunter2" || len(got[1]) != 20000 {
		t.Fatalf("content differs: %d items (%d, %d bytes)", len(got), len(got[0]), len(got[len(got)-1]))
	}
	e.ctl(&ipc.ClipControl{Kind: ipc.ClipDone, ID: 4})

	// A file that grows while being read aborts the transfer
	e.clk.onSleep = func() {
		f, err := os.OpenFile(b, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			f.WriteString("more")
			f.Close()
		}
	}
	cs, _ = fetchAll(t, e, 5, "file")
	if last := cs[len(cs)-1]; last.Kind != ipc.ClipAbort || last.Reason != "error" {
		t.Fatalf("growing file: %+v", deref(cs))
	}
}

func TestParseFileList(t *testing.T) {
	got := ParseFileList([]byte("# comment\r\nfile:///home/a%20b\r\nfile://localhost/etc/x\r\nhttp://x/y\r\n"+
		"file://otherhost/z\r\nfile:///a/../b\r\nrelative\r\nfile:///ok?q=1\r\n"), false)
	if !slices.Equal(got, []string{"/home/a b", "/etc/x"}) {
		t.Fatalf("uri-list %q", got)
	}
	if got := ParseFileList([]byte("cut\nfile:///x"), true); !slices.Equal(got, []string{"/x"}) {
		t.Fatalf("gnome %q", got)
	}
	if got := ParseFileList([]byte("file:///x"), true); got != nil {
		t.Fatalf("gnome without verb %q", got)
	}
	if FileURI("/a b/#?%") != "file:///a%20b/%23%3F%25" {
		t.Fatal(FileURI("/a b/#?%"))
	}
}
