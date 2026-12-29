// Package mutter is a backend that uses GNOME Mutter's API (org.gnome.Mutter.RemoteDesktop / ScreenCast) directly.
//
// Processes of the same user can use it without approval (docs/ARCHITECTURE.md). While the screen is shared, GNOME
// shows an indicator in the top bar. The session is bound to our own D-Bus connection; when the connection drops
// (including an abnormal exit of the helper), Mutter closes the session.
package mutter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/dbusutil"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

const (
	rdBus     = "org.gnome.Mutter.RemoteDesktop"
	rdPath    = "/org/gnome/Mutter/RemoteDesktop"
	rdIface   = "org.gnome.Mutter.RemoteDesktop"
	rdSession = "org.gnome.Mutter.RemoteDesktop.Session"
	scBus     = "org.gnome.Mutter.ScreenCast"
	scPath    = "/org/gnome/Mutter/ScreenCast"
	scIface   = "org.gnome.Mutter.ScreenCast"
	scSession = "org.gnome.Mutter.ScreenCast.Session"
	scStream  = "org.gnome.Mutter.ScreenCast.Stream"
	dcBus     = "org.gnome.Mutter.DisplayConfig"
	dcPath    = "/org/gnome/Mutter/DisplayConfig"

	cursorEmbedded = 1 // draw the cursor into the video (the client does not draw a cursor)

	axisSourceContinuous = 1 << 3 // NotifyPointerAxis flags: continuous amount without kinetic scrolling
)

// Cursor handling (Opener.CursorMode; cursor-mode of Mutter's ScreenCast).
const (
	CursorEmbedded = "embedded" // draw into the video (default)
	CursorHidden   = "hidden"   // do not draw
	CursorMetadata = "metadata" // do not draw; deliver position and shape as PipeWire buffer metadata (SPA_META_Cursor)
)

// cursorModeValue converts Opener.CursorMode to Mutter's value (empty means embedded).
func cursorModeValue(mode string) (uint32, error) {
	switch mode {
	case "", CursorEmbedded:
		return cursorEmbedded, nil
	case CursorHidden:
		return 0, nil
	case CursorMetadata:
		return 2, nil
	}
	return 0, fmt.Errorf("unknown cursor mode: %q", mode)
}

// ClipboardMimeTypes are the MIME types offered when delivering committed text. X11 types are included for Xwayland
// applications.
var ClipboardMimeTypes = backend.TextMIMEs

// ReadTimeout bounds reading clipboard content from another owner (SelectionRead) when the caller's context has no
// earlier deadline.
var ReadTimeout = 10 * time.Second

// Screen capture methods (Opener.Capture).
const (
	CaptureAuto    = "auto"    // virtual monitor if there is no physical monitor (headless session), otherwise the physical monitor
	CaptureMonitor = "monitor" // physical monitor (RecordMonitor)
	CaptureVirtual = "virtual" // virtual monitor (RecordVirtual): a monitor of the given size is added only while the screen is shared
)

// Opener creates Mutter sessions.
type Opener struct {
	Capture string // CaptureAuto / CaptureMonitor / CaptureVirtual (empty means auto)
	Monitor string // connector name of the physical monitor; empty means the primary monitor
	// VirtualWidth, VirtualHeight and VirtualRefresh are the mode of the virtual monitor (scale 1).
	VirtualWidth, VirtualHeight int
	VirtualRefresh              float64
	// fit is the size set with Fit (zero: none)
	fit [2]int
	// CursorMode is the cursor handling (CursorEmbedded / CursorHidden / CursorMetadata; empty means embedded)
	CursorMode string
	Log        *slog.Logger
}

func (o *Opener) Name() string { return "mutter" }

// CanFit reports whether a session opened now would share a virtual monitor, whose size can be chosen (Fit).
func (o *Opener) CanFit(ctx context.Context) bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	cs := conn.Object(dcBus, dcPath).CallWithContext(ctx, dcBus+".GetCurrentState", dbus.FlagNoAutoStart)
	if cs.Err != nil {
		return false
	}
	capture, err := ChooseCapture(o.Capture, cs.Body)
	return err == nil && capture == CaptureVirtual
}

// Fit sets the size of the virtual monitor of the sessions opened from now on (0 x 0: VirtualWidth x VirtualHeight).
// With a size, the monitor has no fixed modes: its size and refresh rate are what the reader of the PipeWire stream asks
// for, then and later (Stream.Resizable).
func (o *Opener) Fit(w, h int) { o.fit = [2]int{w, h} }

// Open creates a RemoteDesktop session and a ScreenCast session bound to it, and starts capturing the monitor.
// It returns backend.ErrClosedOutside if the session was closed (the stop button) before it was ready.
func (o *Opener) Open(ctx context.Context) (_ backend.Session, err error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("cannot connect to the session bus (check DBUS_SESSION_BUS_ADDRESS): %w", err)
	}
	s := &session{conn: conn, log: o.Log, done: make(chan struct{}), changeCh: make(chan struct{}, 1)}
	ok := false
	sig := make(chan *dbus.Signal, 64)
	defer func() {
		if !ok {
			// Any step after Start fails when the session is closed meanwhile
			if s.started && !errors.Is(err, backend.ErrClosedOutside) && s.closedSoon(sig, 200*time.Millisecond) {
				err = backend.ErrClosedOutside
			}
			_ = s.Close()
		}
	}()

	cursorMode, err := cursorModeValue(o.CursorMode)
	if err != nil {
		return nil, err
	}
	cs := conn.Object(dcBus, dcPath).Call(dcBus+".GetCurrentState", 0)
	if cs.Err != nil {
		return nil, fmt.Errorf("cannot get the monitor configuration (the GNOME session may not be running): %w", cs.Err)
	}
	capture, err := ChooseCapture(o.Capture, cs.Body)
	if err != nil {
		return nil, err
	}
	vw, vh, resizable := o.VirtualWidth, o.VirtualHeight, false
	if o.fit != ([2]int{}) && capture == CaptureVirtual {
		vw, vh, resizable = o.fit[0], o.fit[1], true
	}
	var connector string
	var pw, ph float64
	if capture == CaptureMonitor {
		connector = o.Monitor
		if connector == "" {
			connector, err = PrimaryConnector(cs.Body)
			if err != nil {
				return nil, err
			}
		}
		if pw, ph, err = PointerExtent(cs.Body, connector); err != nil {
			return nil, err
		}
	} else {
		if vw <= 0 || vh <= 0 {
			return nil, errors.New("virtual monitor size not specified")
		}
		// Absolute coordinates on a virtual monitor are used by just adding the logical monitor's position to the stream
		// coordinates (mutter's meta_screen_cast_virtual_stream_transform_position). The scale is 1, so the range is the
		// mode size
		pw, ph = float64(vw), float64(vh)
	}

	if err := conn.Object(rdBus, rdPath).Call(rdIface+".CreateSession", 0).Store(&s.rdPath); err != nil {
		return nil, fmt.Errorf("RemoteDesktop.CreateSession: %w", err)
	}
	s.rd = conn.Object(rdBus, s.rdPath)
	idv, err := s.rd.GetProperty(rdSession + ".SessionId")
	if err != nil {
		return nil, fmt.Errorf("cannot get SessionId: %w", err)
	}
	sid, _ := idv.Value().(string)

	var scp dbus.ObjectPath
	if err := conn.Object(scBus, scPath).Call(scIface+".CreateSession", 0, map[string]dbus.Variant{
		"remote-desktop-session-id": dbus.MakeVariant(sid),
	}).Store(&scp); err != nil {
		return nil, fmt.Errorf("ScreenCast.CreateSession: %w", err)
	}
	if capture == CaptureMonitor {
		if err := conn.Object(scBus, scp).Call(scSession+".RecordMonitor", 0, connector, map[string]dbus.Variant{
			"cursor-mode": dbus.MakeVariant(cursorMode),
		}).Store(&s.stPath); err != nil {
			return nil, fmt.Errorf("RecordMonitor(%q): %w", connector, err)
		}
	} else {
		props := virtualProperties(vw, vh, o.VirtualRefresh, cursorMode)
		if resizable {
			delete(props, "modes")
		}
		if err := conn.Object(scBus, scp).Call(scSession+".RecordVirtual", 0, props).Store(&s.stPath); err != nil {
			return nil, fmt.Errorf("RecordVirtual(%dx%d): %w", vw, vh, err)
		}
	}

	s.rdOwner, s.scOwner = dbusutil.NewOwner(conn, rdBus), dbusutil.NewOwner(conn, scBus)
	conn.Signal(sig)
	for _, m := range [][]dbus.MatchOption{
		{dbus.WithMatchSender(scBus), dbus.WithMatchObjectPath(s.stPath), dbus.WithMatchInterface(scStream)},
		{dbus.WithMatchSender(rdBus), dbus.WithMatchObjectPath(s.rdPath), dbus.WithMatchInterface(rdSession)},
	} {
		if err := conn.AddMatchSignal(m...); err != nil {
			return nil, err
		}
	}

	if err := s.rd.Call(rdSession+".Start", 0).Err; err != nil {
		return nil, fmt.Errorf("RemoteDesktop.Session.Start: %w", err)
	}
	s.started = true

	// Wait until the PipeWire node is announced
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	var node uint32
wait:
	for {
		select {
		case v := <-sig:
			if !s.fromMutter(v) {
				continue
			}
			if v.Path == s.stPath && v.Name == scStream+".PipeWireStreamAdded" && len(v.Body) == 1 {
				node, _ = v.Body[0].(uint32)
				break wait
			}
			if s.isClosed(v) {
				return nil, backend.ErrClosedOutside
			}
		case <-timeout.C:
			return nil, errors.New("PipeWire stream was not announced within 10 seconds")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	w, h := 0, 0
	name := connector
	if capture == CaptureMonitor {
		if v, err := conn.Object(scBus, s.stPath).GetProperty(scStream + ".Parameters"); err == nil {
			if m, ok := v.Value().(map[string]dbus.Variant); ok {
				w, h = sizeOf(m["size"])
			}
		}
	} else {
		// Virtual monitor streams have no Parameters. The mode is fixed, so the size is the mode size
		w, h = vw, vh
		name = fmt.Sprintf("virtual monitor %dx%d", w, h)
	}
	if w <= 0 || h <= 0 {
		return nil, errors.New("cannot get the stream size")
	}
	s.stream = backend.Stream{Node: node, Width: w, Height: h, Name: name, Virtual: capture == CaptureVirtual,
		PointerWidth: pw, PointerHeight: ph, CursorMetadata: cursorMode == 2,
		Resizable: resizable}

	// Used for committed text (clipboard method) and clipboard sharing. Video and input still work if this fails, so it
	// is only a warning
	if err := s.rd.Call(rdSession+".EnableClipboard", 0, map[string]dbus.Variant{}).Err; err != nil {
		o.Log.Warn("cannot enable the clipboard (the clipboard text method and clipboard sharing are not available)", "err", err)
	} else {
		s.clipboard = true
	}

	go s.deliverOwner()
	go s.dispatch(sig)
	ok = true
	return s, nil
}

// ChooseCapture decides the capture method. With auto, it is the virtual monitor if there is no physical monitor (one
// whose connector does not start with Meta-), otherwise the physical monitor (decided 2026-12-15: virtual monitor in
// headless sessions, physical monitor on seat0).
func ChooseCapture(capture string, body []any) (string, error) {
	switch capture {
	case CaptureMonitor, CaptureVirtual:
		return capture, nil
	case "", CaptureAuto:
		if len(PhysicalMonitors(body)) == 0 {
			return CaptureVirtual, nil
		}
		return CaptureMonitor, nil
	}
	return "", fmt.Errorf("capture method %q must be auto, monitor or virtual", capture)
}

// PhysicalMonitors returns the connector names of physical monitors from a GetCurrentState reply.
// Mutter's virtual monitors (created with RecordVirtual) have connector names Meta-<number> (mutter's
// meta-output-virtual.c).
func PhysicalMonitors(body []any) []string {
	if len(body) < 2 {
		return nil
	}
	mons, _ := body[1].([][]any)
	var out []string
	for _, m := range mons {
		if len(m) == 0 {
			continue
		}
		spec, _ := m[0].([]any)
		if len(spec) == 0 {
			continue
		}
		if c, _ := spec[0].(string); c != "" && !strings.HasPrefix(c, "Meta-") {
			out = append(out, c)
		}
	}
	return out
}

// VirtualMonitors returns the connector names of virtual monitors (Meta-<number>) from a GetCurrentState reply (for
// checks in tests).
func VirtualMonitors(body []any) []string {
	if len(body) < 2 {
		return nil
	}
	mons, _ := body[1].([][]any)
	var out []string
	for _, m := range mons {
		if len(m) == 0 {
			continue
		}
		spec, _ := m[0].([]any)
		if len(spec) > 0 {
			if c, _ := spec[0].(string); strings.HasPrefix(c, "Meta-") {
				out = append(out, c)
			}
		}
	}
	return out
}

// modeSize is the size of a RecordVirtual mode (D-Bus (uu)).
type modeSize struct{ W, H uint32 }

// VirtualProperties are the RecordVirtual arguments. The mode is fixed to a single one (so the size does not change
// in the PipeWire negotiation). The cursor is drawn into the video. is-platform is not set (default false; in Mutter
// 50.1 it is only used to distinguish how screen sharing is treated).
func VirtualProperties(w, h int, refresh float64) map[string]dbus.Variant {
	return virtualProperties(w, h, refresh, cursorEmbedded)
}

// VirtualPropertiesCursor is VirtualProperties with the cursor handling (CursorEmbedded / CursorHidden /
// CursorMetadata) specified.
func VirtualPropertiesCursor(w, h int, refresh float64, mode string) (map[string]dbus.Variant, error) {
	v, err := cursorModeValue(mode)
	if err != nil {
		return nil, err
	}
	return virtualProperties(w, h, refresh, v), nil
}

// virtualProperties is VirtualProperties with the cursor handling (Mutter's cursor-mode value) specified.
func virtualProperties(w, h int, refresh float64, cursorMode uint32) map[string]dbus.Variant {
	mode := map[string]dbus.Variant{
		"size":         dbus.MakeVariant(modeSize{uint32(w), uint32(h)}), // (uu)
		"is-preferred": dbus.MakeVariant(true),
	}
	if refresh > 0 {
		mode["refresh-rate"] = dbus.MakeVariant(refresh)
	}
	return map[string]dbus.Variant{
		"cursor-mode": dbus.MakeVariant(cursorMode),
		"modes":       dbus.MakeVariant([]map[string]dbus.Variant{mode}),
	}
}

// DisplayOff reports whether the displays are switched off (DisplayConfig's PowerSaveMode: 0 on, 1 to 3 standby, suspend
// and off, -1 not supported). It only reads.
func DisplayOff(ctx context.Context) (bool, error) {
	c, err := dbus.ConnectSessionBus()
	if err != nil {
		return false, err
	}
	defer c.Close()
	var v dbus.Variant
	if err := c.Object(dcBus, dcPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, dcBus, "PowerSaveMode").Store(&v); err != nil {
		return false, err
	}
	return powerSaveOff(v.Value()), nil
}

func powerSaveOff(v any) bool {
	n, ok := v.(int32)
	return ok && n > 0
}

// PrimaryConnector returns, from a DisplayConfig.GetCurrentState reply, the connector name of the first monitor of the
// primary logical monitor. If there is no primary, the first logical monitor is used.
func PrimaryConnector(body []any) (string, error) {
	if len(body) < 3 {
		return "", errors.New("GetCurrentState reply is too short")
	}
	lms, ok := body[2].([][]any)
	if !ok || len(lms) == 0 {
		return "", fmt.Errorf("no logical monitors (%T)", body[2])
	}
	pick := lms[0]
	for _, lm := range lms {
		if len(lm) > 4 {
			if p, _ := lm[4].(bool); p {
				pick = lm
				break
			}
		}
	}
	if len(pick) < 6 {
		return "", errors.New("unexpected logical monitor format")
	}
	mons, ok := pick[5].([][]any)
	if !ok || len(mons) == 0 || len(mons[0]) == 0 {
		return "", errors.New("logical monitor has no monitors")
	}
	c, _ := mons[0][0].(string)
	if c == "" {
		return "", errors.New("connector name is empty")
	}
	return c, nil
}

// PointerExtent returns the coordinate range (width, height) of NotifyPointerMotionAbsolute for the connector's
// monitor: the size of the monitor's current mode (physical pixels), with width and height swapped if the logical
// monitor is rotated by 90 or 270 degrees.
//
// Mutter divides absolute stream coordinates by the monitor scale to get logical coordinates with the logical layout
// (GNOME's default) and uses them as they are with the physical layout (mutter's
// meta_screen_cast_monitor_stream_transform_position). Either way the range is "logical monitor size x scale" = "mode
// size", so it depends neither on the layout mode nor on whether the stream (video) size is in logical or physical
// pixels (decided 2026-12-14).
func PointerExtent(body []any, connector string) (w, h float64, err error) {
	if len(body) < 3 {
		return 0, 0, errors.New("GetCurrentState reply is too short")
	}
	mons, _ := body[1].([][]any)
	found := false
	for _, m := range mons {
		if len(m) < 2 {
			continue
		}
		spec, _ := m[0].([]any)
		if len(spec) == 0 || spec[0] != connector {
			continue
		}
		found = true
		modes, _ := m[1].([][]any)
		for _, md := range modes {
			if len(md) < 7 {
				continue
			}
			props, _ := md[6].(map[string]dbus.Variant)
			cur, _ := props["is-current"].Value().(bool)
			if !cur {
				continue
			}
			mw, ok1 := md[1].(int32)
			mh, ok2 := md[2].(int32)
			if !ok1 || !ok2 || mw <= 0 || mh <= 0 {
				return 0, 0, fmt.Errorf("invalid size of the current mode of %s", connector)
			}
			w, h = float64(mw), float64(mh)
			if t := transformOf(body, connector); t%2 == 1 { // 1, 3 (90, 270 degrees) and 5, 7 (flipped)
				w, h = h, w
			}
			return w, h, nil
		}
	}
	if !found {
		return 0, 0, fmt.Errorf("monitor %q not found", connector)
	}
	return 0, 0, fmt.Errorf("current mode of monitor %q not found", connector)
}

// transformOf returns the transform (0-7) of the logical monitor containing connector, or 0 if not found.
func transformOf(body []any, connector string) uint32 {
	lms, _ := body[2].([][]any)
	for _, lm := range lms {
		if len(lm) < 6 {
			continue
		}
		mons, _ := lm[5].([][]any)
		for _, m := range mons {
			if len(m) > 0 && m[0] == connector {
				t, _ := lm[3].(uint32)
				return t
			}
		}
	}
	return 0
}

func sizeOf(v dbus.Variant) (int, int) {
	s, ok := v.Value().([]any)
	if !ok || len(s) != 2 {
		return 0, 0
	}
	w, _ := s[0].(int32)
	h, _ := s[1].(int32)
	return int(w), int(h)
}

type session struct {
	conn   *dbus.Conn
	log    *slog.Logger
	rd     dbus.BusObject
	rdPath dbus.ObjectPath
	stPath dbus.ObjectPath
	stream backend.Stream

	rdOwner, scOwner interface{ Sent(sender string) bool } // Mutter's connection, whose signals count

	started   bool
	clipboard bool

	mu       sync.Mutex
	content  backend.ClipContent // content handed out while we own the clipboard (with the marker type)
	owner    bool                // whether we own the clipboard
	served   chan struct{}       // closed when content has been handed out
	servedOK bool
	watch    func(own bool, mimes []string)
	change   *ownerChange  // the latest owner change, not delivered to watch yet
	changes  uint64        // counts the owner changes (readCurrent)
	changeCh chan struct{} // tells deliverOwner about change

	stopping  atomic.Bool // we are stopping it ourselves (a Closed arriving after this is not an external stop)
	closeOnce sync.Once
	done      chan struct{}
}

func (s *session) Stream() backend.Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stream
}
func (s *session) Done() <-chan struct{} { return s.done }

// SetSize notes the size that the virtual monitor has from now on (backend.Resizer). The scale stays 1.
func (s *session) SetSize(w, h int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stream.Resizable {
		s.stream.Width, s.stream.Height = w, h
		s.stream.PointerWidth, s.stream.PointerHeight = float64(w), float64(h)
	}
}

func (s *session) call(method string, args ...any) error {
	return s.rd.Call(rdSession+"."+method, 0, args...).Err
}

func (s *session) MotionAbs(x, y float64) error {
	// Motion is frequent, so do not wait for the reply (order on the same connection is preserved)
	return s.rd.Call(rdSession+".NotifyPointerMotionAbsolute", dbus.FlagNoReplyExpected, string(s.stPath), x, y).Err
}

func (s *session) Button(button int32, down bool) error {
	return s.call("NotifyPointerButton", button, down)
}

func (s *session) AxisDiscrete(axis backend.Axis, steps int32) error {
	return s.call("NotifyPointerAxisDiscrete", uint32(axis), steps)
}

func (s *session) AxisSmooth(dx, dy float64) error {
	return s.call("NotifyPointerAxis", dx, dy, uint32(axisSourceContinuous))
}

func (s *session) Key(keycode uint32, down bool) error {
	return s.call("NotifyKeyboardKeycode", keycode, down)
}

func (s *session) ClipboardEnabled() bool { return s.clipboard }

// SetClipboard offers c (plus the marker type) with SetSelection. The content is handed out from SelectionTransfer.
func (s *session) SetClipboard(c backend.ClipContent) (<-chan struct{}, error) {
	if !s.clipboard {
		return nil, errors.New("clipboard is not enabled")
	}
	c = WithMarker(c)
	served := make(chan struct{})
	s.mu.Lock()
	s.content = c
	s.served, s.servedOK = served, false
	s.mu.Unlock()
	if err := s.call("SetSelection", map[string]dbus.Variant{
		"mime-types": dbus.MakeVariant(MimeList(c)),
	}); err != nil {
		return nil, fmt.Errorf("SetSelection: %w", err)
	}
	s.mu.Lock()
	s.owner = true
	s.mu.Unlock()
	return served, nil
}

// WithMarker returns a copy of c whose types include backend.MarkerMIME (content "1") and the mark that keeps it out of
// clipboard histories (they would keep it after the client has disconnected).
func WithMarker(c backend.ClipContent) backend.ClipContent {
	m := make(map[string][]byte, len(c.Types)+2)
	for k, v := range c.Types {
		m[k] = v
	}
	m[backend.MarkerMIME] = []byte("1")
	m[clipshare.MIMESecret] = []byte("secret")
	return backend.ClipContent{Types: m, Shared: c.Shared}
}

// MimeList returns the MIME types of c in a stable order (text types first, in the order of backend.TextMIMEs).
func MimeList(c backend.ClipContent) []string {
	var out []string
	for _, t := range backend.TextMIMEs {
		if _, ok := c.Types[t]; ok {
			out = append(out, t)
		}
	}
	var rest []string
	for t := range c.Types {
		if !slices.Contains(backend.TextMIMEs, t) {
			rest = append(rest, t)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

func (s *session) OwnedClipboard() (backend.ClipContent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.owner || s.content.Types == nil {
		return backend.ClipContent{}, false
	}
	return s.content, true
}

func (s *session) WatchClipboard(fn func(own bool, mimes []string)) {
	s.mu.Lock()
	s.watch = fn
	s.mu.Unlock()
}

// ReadClipboard reads mime from the current owner with SelectionRead: Mutter returns the read end of a pipe that the
// owner writes into. At most limit bytes are accepted (limit+1 is read to detect larger content).
func (s *session) ReadClipboard(ctx context.Context, mime string, limit int64) ([]byte, error) {
	if !s.clipboard {
		return nil, errors.New("clipboard is not enabled")
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	return s.readCurrent(func() ([]byte, error) {
		var fd dbus.UnixFD
		if err := s.rd.CallWithContext(ctx, rdSession+".SelectionRead", 0, mime).Store(&fd); err != nil {
			return nil, fmt.Errorf("SelectionRead: %w", err)
		}
		return ReadLimited(ctx, int(fd), limit)
	})
}

// ReadLimited reads fd (a pipe; closed afterwards) to the end, failing with backend.ErrTooLarge after limit bytes and
// with the context's error when ctx ends.
func ReadLimited(ctx context.Context, fd int, limit int64) ([]byte, error) {
	if err := syscall.SetNonblock(fd, true); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "selection")
	defer f.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = f.SetReadDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = f.SetReadDeadline(time.Now()) })
	defer stop()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if int64(len(b)) > limit {
		clear(b)
		return nil, backend.ErrTooLarge
	}
	return b, nil
}

// NeedClear is the D12 rule: clear only if y2-remote is still the owner and wrote non-empty content; with all false,
// only committed text (not content from clipboard sharing).
func NeedClear(owner bool, c backend.ClipContent, all bool) bool {
	return owner && !c.Empty() && (all || !c.Shared)
}

func (s *session) ClearClipboard(wait time.Duration, all bool) (bool, error) {
	s.mu.Lock()
	need := s.clipboard && NeedClear(s.owner, s.content, all)
	s.mu.Unlock()
	if !need {
		return false, nil
	}
	served, err := s.SetClipboard(backend.TextContent("", false))
	if err != nil {
		return false, err
	}
	// Wait until GNOME's clipboard persistence reads the new (empty) content. If it is not read, just continue
	select {
	case <-served:
	case <-time.After(wait):
	}
	return true, nil
}

// fromMutter reports whether a signal of the session's objects was sent by Mutter.
func (s *session) fromMutter(v *dbus.Signal) bool {
	switch v.Path {
	case s.stPath:
		return s.scOwner.Sent(v.Sender)
	case s.rdPath:
		return s.rdOwner.Sent(v.Sender)
	}
	return false
}

// isClosed reports whether v (from Mutter) says that the session was closed.
func (s *session) isClosed(v *dbus.Signal) bool {
	return v.Path == s.rdPath && v.Name == rdSession+".Closed"
}

// closedSoon reports whether Mutter says within wait that the session was closed (for Open, before dispatch runs).
func (s *session) closedSoon(sig <-chan *dbus.Signal, wait time.Duration) bool {
	timeout := time.After(wait)
	for {
		select {
		case v, ok := <-sig:
			if !ok {
				return false
			}
			if s.fromMutter(v) && s.isClosed(v) {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

// dispatch handles signals from Mutter.
func (s *session) dispatch(sig chan *dbus.Signal) {
	defer close(s.changeCh)
	for v := range sig {
		if !s.fromMutter(v) {
			continue
		}
		switch {
		case s.isClosed(v):
			if s.stopping.Load() {
				continue
			}
			s.log.Warn("Mutter closed the session (stop button in the top bar, monitor configuration change, etc.)")
			s.markDone()
		case v.Path == s.rdPath && v.Name == rdSession+".SelectionOwnerChanged" && len(v.Body) == 1:
			opts, _ := v.Body[0].(map[string]dbus.Variant)
			own, mimes := ParseOwnerChanged(opts)
			s.ownerChanged(own, mimes)
		case v.Path == s.rdPath && v.Name == rdSession+".SelectionTransfer" && len(v.Body) == 2:
			mime, _ := v.Body[0].(string)
			serial, _ := v.Body[1].(uint32)
			go s.transfer(mime, serial)
		}
	}
}

// ownerChange is one SelectionOwnerChanged.
type ownerChange struct {
	own   bool
	mimes []string
}

// ownerChanged records an owner change for deliverOwner. Only the latest one waits: an older one describes content that
// can no longer be read.
func (s *session) ownerChanged(own bool, mimes []string) {
	s.mu.Lock()
	s.owner = own
	s.change = &ownerChange{own, mimes}
	s.changes++
	s.mu.Unlock()
	select {
	case s.changeCh <- struct{}{}:
	default:
	}
}

// deliverOwner calls the watcher for the latest owner change (outside dispatch, so that a slow watcher does not delay
// SelectionTransfer).
func (s *session) deliverOwner() {
	for range s.changeCh {
		s.mu.Lock()
		fn, c := s.watch, s.change
		s.change = nil
		s.mu.Unlock()
		if fn != nil && c != nil {
			fn(c.own, c.mimes)
		}
	}
}

// errOwnerChanged means that the clipboard owner changed and the watcher does not know yet.
var errOwnerChanged = errors.New("the clipboard owner changed")

// readCurrent calls read unless the watcher has not been told about the present owner yet, and drops what was read if
// the owner changed meanwhile. The types the watcher knows (with the mark of secret content) belong to the owner it
// was told about, while SelectionRead reads from the owner at the time of the call. (The number of changes is compared
// too: one that came during the read may have been handed to the watcher already.)
func (s *session) readCurrent(read func() ([]byte, error)) ([]byte, error) {
	state := func() (waiting bool, changes uint64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.change != nil, s.changes
	}
	waiting, before := state()
	if waiting {
		return nil, errOwnerChanged
	}
	b, err := read()
	if _, after := state(); after != before {
		clear(b)
		return nil, errOwnerChanged
	}
	return b, err
}

// ParseOwnerChanged reads the options of SelectionOwnerChanged: "session-is-owner" (b) and "mime-types" (as).
// mime-types is returned only for another owner.
func ParseOwnerChanged(opts map[string]dbus.Variant) (own bool, mimes []string) {
	if b, ok := opts["session-is-owner"]; ok {
		own, _ = b.Value().(bool)
	}
	if own {
		return true, nil
	}
	if m, ok := opts["mime-types"]; ok {
		// Mutter 50 sends a struct holding the array ("(as)"); a bare "as" is accepted as well
		v := m.Value()
		if st, ok := v.([]any); ok && len(st) == 1 {
			v = st[0]
		}
		if l, ok := v.([]string); ok && len(l) <= 1000 {
			mimes = l
		}
	}
	return false, mimes
}

// transfer writes the clipboard content requested by the application being pasted into.
func (s *session) transfer(mime string, serial uint32) {
	s.mu.Lock()
	content, owner, served := s.content, s.owner, s.served
	s.mu.Unlock()
	data, known := content.Types[mime]
	if !owner || !known {
		_ = s.call("SelectionWriteDone", serial, false)
		return
	}
	var fd dbus.UnixFD
	if err := s.rd.Call(rdSession+".SelectionWrite", 0, serial).Store(&fd); err != nil {
		s.log.Warn("cannot open the clipboard write fd", "err", err)
		_ = s.call("SelectionWriteDone", serial, false)
		return
	}
	f := os.NewFile(uintptr(fd), "selection")
	_, werr := f.Write(data)
	cerr := f.Close()
	ok := werr == nil && cerr == nil
	if !ok {
		s.log.Warn("cannot write the clipboard content", "err", errors.Join(werr, cerr))
	}
	if err := s.call("SelectionWriteDone", serial, ok); err != nil {
		s.log.Warn("SelectionWriteDone failed", "err", err)
	}
	// A clipboard history that only looks at a marker has not taken the content
	if ok && mime != backend.MarkerMIME && mime != clipshare.MIMESecret {
		s.mu.Lock()
		if s.served == served && !s.servedOK {
			s.servedOK = true
			close(served)
		}
		s.mu.Unlock()
	}
	// Nothing about the content (type, size) is logged
}

// goneAlready reports whether err, the reply to a call on the session, says that the session does not exist.
func goneAlready(err error) bool {
	var e dbus.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Name {
	case "org.freedesktop.DBus.Error.UnknownObject", "org.freedesktop.DBus.Error.UnknownInterface",
		"org.freedesktop.DBus.Error.UnknownMethod": // Mutter answers with the last one (GDBus)
		return true
	}
	return false
}

func (s *session) markDone() {
	s.closeOnce.Do(func() { close(s.done) })
}

// Close stops the session. It does not close Done (Done is closed only when the session is closed from outside), unless
// the session was gone already: then someone on the host was first, and its Closed may have come after stopping was set.
func (s *session) Close() error {
	if !s.stopping.CompareAndSwap(false, true) {
		return nil
	}
	var err error
	if s.started {
		if err = s.call("Stop"); goneAlready(err) {
			s.markDone()
			err = nil
		}
	}
	if cerr := s.conn.Close(); err == nil {
		err = cerr
	}
	return err
}
