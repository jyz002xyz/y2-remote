package server

import (
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// Per-capture state the gateway gives the helper (clipboard policy, host keyboard layout), clipboard messages from
// the helper, secure input scenes and the helper's input counts (docs/CLIPBOARD.md, docs/SECURE-INPUT.md).

// inputCountsWait is how long a disconnect waits for the helper's input_counts before writing the audit record.
const inputCountsWait = 500 * time.Millisecond

// countsQueue matches input_counts replies to input_counts_request requests. The helper answers in order, so each
// reply goes to the oldest open request; a request whose reply is not wanted (a reset) or no longer awaited still
// takes its reply.
type countsQueue struct {
	mu sync.Mutex
	q  []chan ipc.InputCounts // nil: the reply is discarded
}

// request sends input_counts_request and queues a receiver for its reply (want: a channel to wait on; otherwise the
// reply is discarded). Sending and queueing happen under the lock so that the order matches.
func (q *countsQueue) request(send func(ipc.Message) error, want bool) (chan ipc.InputCounts, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ch chan ipc.InputCounts
	if want {
		ch = make(chan ipc.InputCounts, 1)
	}
	if err := send(&ipc.Control{Kind: ipc.CtrlInputCountsRequest}); err != nil {
		return nil, err
	}
	q.q = append(q.q, ch)
	return ch, nil
}

// deliver hands a reply to the oldest request (dropped if there is none).
func (q *countsQueue) deliver(c ipc.InputCounts) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.q) == 0 {
		return
	}
	ch := q.q[0]
	q.q = q.q[1:]
	if ch != nil {
		ch <- c // buffered; never blocks
	}
}

// reset forgets all open requests (the helper disconnected; their replies will not come).
func (q *countsQueue) reset() {
	q.mu.Lock()
	q.q = nil
	q.mu.Unlock()
}

// waitCounts waits up to d for a reply (nil if none came).
func waitCounts(ch chan ipc.InputCounts, d time.Duration) *ipc.InputCounts {
	if ch == nil {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case c := <-ch:
		return &c
	case <-t.C:
		return nil
	}
}

// inputRecord builds the "input" object of the client_disconnected audit record. Without helper counting it is the
// peer's own counts as before. With it, keys and committed text come from the helper (h; nil when it did not answer in
// time: then they are left out and "helper_counts": "missing" is added). Only numbers, never content.
func inputRecord(c rtc.InputCounts, helperCounts bool, h *ipc.InputCounts) any {
	if !helperCounts {
		return c
	}
	m := map[string]any{"keyfield_sends": c.KeyFieldSends, "buttons": c.Buttons, "wheels": c.Wheels}
	if h == nil {
		m["helper_counts"] = "missing"
		return m
	}
	m["keys"] = h.Keys
	m["text_ibus"] = h.TextIBus
	m["text_ibus_chars"] = h.TextIBusChars
	m["text_clipboard"] = h.TextClipboard
	m["text_clipboard_chars"] = h.TextClipboardChars
	m["secure_input_sends"] = h.SecureInputSends
	if h.TextKeyEvent != 0 || h.TextKeyEventChars != 0 {
		m["text_keyevent"] = h.TextKeyEvent
		m["text_keyevent_chars"] = h.TextKeyEventChars
	}
	return m
}

// addSessionCounts adds the counts of a connection to its client_disconnected record: "input" (inputRecord) and
// "clipboard" (completed transfers per direction and kind; no contents, sizes or names).
func addSessionCounts(rec map[string]any, in rtc.InputCounts, helperCounts bool, h *ipc.InputCounts, clip rtc.ClipCounts) {
	rec["input"] = inputRecord(in, helperCounts, h)
	rec["clipboard"] = clip
}

// helperHas reports whether the connected helper declared the capability.
func (s *Server) helperHas(capability string) bool {
	if s.link == nil {
		return false
	}
	st := s.link.Status()
	return st.Connected && st.Hello.Has(capability)
}

// clipServerPolicy is the server's clipboard policy as the client gets it: both lists empty when the helper cannot
// share the clipboard (not connected, or no clipboard capability), and without files when the helper does not
// exchange files (no clipboard_files).
func (s *Server) clipServerPolicy() ipc.ClipPolicy {
	p := copyClipPolicy(s.liveNow().Clip)
	switch {
	case !s.helperHas(ipc.CapClipboard):
		p.ToHost, p.ToClient = []string{}, []string{}
	case !s.helperHas(ipc.CapClipboardFiles):
		p.ToHost, p.ToClient = withoutKind(p.ToHost, ipc.ClipFile), withoutKind(p.ToClient, ipc.ClipFile)
	}
	return p
}

// withoutKind returns kinds without k (a new slice, never nil).
func withoutKind(kinds []string, k string) []string {
	out := []string{}
	for _, v := range kinds {
		if v != k {
			out = append(out, v)
		}
	}
	return out
}

// curPeer returns the current client's peer (nil if none).
func (s *Server) curPeer() *rtc.Peer {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur == nil {
		return nil
	}
	return cur.peer()
}

// pushClipPolicy gives a changed server policy to the current client and the effective policy to the helper.
func (s *Server) pushClipPolicy() {
	if p := s.curPeer(); p != nil {
		p.SetClipPolicy(s.clipServerPolicy())
		return
	}
	s.sendHelperClipPolicy()
}

// sendHelperClipPolicy sends the effective clipboard policy to the helper (server ∩ the current device's restriction).
func (s *Server) sendHelperClipPolicy() {
	if !s.helperHas(ipc.CapClipboard) {
		return
	}
	pol := s.clipServerPolicy()
	if p := s.curPeer(); p != nil {
		pol = p.ClipHelperPolicy()
	}
	_ = s.link.Send(&ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: &pol})
}

// pushHelperState sends the helper its per-capture settings: the clipboard policy (clipboard) and the host keyboard
// layout (secure_input). Called when the helper connects, after capture_start and when settings change.
func (s *Server) pushHelperState() {
	s.sendHelperClipPolicy()
	s.sendHostLayout()
	s.askSound(true)
	s.askField(true)
}

// sendHostLayout sends the host keyboard layout in use to a helper with secure_input.
func (s *Server) sendHostLayout() {
	if s.helperHas(ipc.CapSecureInput) {
		_ = s.link.Send(&ipc.Control{Kind: ipc.CtrlHostLayout, Layout: s.hostLayout().Layout})
	}
}

// onHelperClip passes clipboard messages from the helper to the current client (dropped if there is none).
func (s *Server) onHelperClip(m ipc.Message) {
	send := func(m ipc.Message) {
		if p := s.curPeer(); p != nil {
			p.HandleHelperClip(m)
		}
	}
	if c, ok := m.(*ipc.ClipControl); ok && c.Kind == ipc.ClipAvailable {
		s.clipAnnounce.pass(m, send)
		return
	}
	send(m)
}

// inputBlockedMsg is the control message for the client (input_blocked; carries no window or program name).
func inputBlockedMsg(active bool) map[string]any {
	return map[string]any{"type": "input_blocked", "active": active}
}

// noPictureMsg is the control message for the client: why there is no picture ("": there is one again).
func noPictureMsg(reason string) map[string]any {
	return map[string]any{"type": "no_picture", "reason": reason}
}

// noLockMsg is the control message for the client: why the desktop will not be locked after use.
func noLockMsg(reason string) map[string]any {
	return map[string]any{"type": "no_lock", "reason": reason}
}

// inputSceneMsg is the control message for the client. Scene changes are never logged.
func inputSceneMsg(scene string) map[string]any {
	return map[string]any{"type": "input_scene", "scene": scene}
}
