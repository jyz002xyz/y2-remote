package rtc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Clipboard sharing on the DataChannel `clipboard` (docs/CLIPBOARD.md section 2).
//
// The ClipTracker follows the transfers of one peer (one per direction) and checks every message from the client
// and from the helper against the effective policy (the server settings intersected with the device's own
// restriction) before passing it on. It answers by itself (clip_reject / clip_abort) whenever the gateway can decide.
// It never logs and never keeps contents, sizes, names or kinds beyond the running transfer; the only thing that
// outlives a transfer is the count of completed transfers per direction and kind (ClipCounts, for the audit log).

// LabelClipboard is the clipboard DataChannel (reliable, ordered; created by the client).
const LabelClipboard = "clipboard"

// Clipboard transfer limits of the gateway
const (
	// ClipStallTimeout aborts a transfer that made no progress for this long (both sides get clip_abort timeout).
	ClipStallTimeout = 30 * time.Second
	// With CopyByTapOnly, text and images have to arrive soon after the tap (clip_fetch): within clipTapTime plus the
	// time their size takes at clipTapRate, or at the server's rate if that is lower (the helper sends no faster). They
	// are what was tapped for, not something that comes much later.
	clipTapTime = 10 * time.Second
	clipTapRate = 2 << 20 // bytes/second
	// ClipMaxClientBuffered is the most the gateway buffers on the clipboard channel towards the client. A transfer
	// from the host that would exceed it is aborted (error) instead of buffering without bound.
	ClipMaxClientBuffered = 4 << 20
	// clipPaceBurst is the burst of the pacing of client -> host chunks (the client keeps at most this much in flight).
	clipPaceBurst = 256 << 10
	// maxClipBinary is the largest binary message: one chunk (14 bytes of header and up to 16 KiB of data).
	maxClipBinary = 14 + ipc.MaxClipChunk
)

// Errors of the clipboard channel. Their texts are fixed and contain nothing from the message, so they can be logged
// (never with kinds, sizes, names or contents).
var (
	ErrClipMalformed  = errors.New("malformed clipboard message")
	ErrClipUnexpected = errors.New("clipboard message not expected in the current state")
	errClipRate       = errors.New("too many clipboard messages")
	ErrClipViolation  = errors.New("clipboard transfer violated its offer; aborted")
)

// ClipKindCounts are counts of completed transfers per kind.
type ClipKindCounts struct {
	Text  uint64 `json:"text"`
	Image uint64 `json:"image"`
	File  uint64 `json:"file"`
}

func (k *ClipKindCounts) add(kind string) {
	switch kind {
	case ipc.ClipText:
		k.Text++
	case ipc.ClipImage:
		k.Image++
	case ipc.ClipFile:
		k.File++
	}
}

// ClipCounts are the counts of completed transfers (clip_done) of one connection, per direction and kind. They are
// the only record of clipboard sharing (the audit log's client_disconnected "clipboard").
type ClipCounts struct {
	ToHost   ClipKindCounts `json:"to_host"`
	ToClient ClipKindCounts `json:"to_client"`
}

// ClipRestrict is the device's own restriction (clip_restrict): the kinds it allows per direction.
type ClipRestrict struct {
	ToHost, ToClient []string
}

// ClipClientMsg is a parsed message from the clipboard channel: exactly one of the fields is set.
type ClipClientMsg struct {
	Ctrl     *ipc.ClipControl
	Restrict *ClipRestrict
	Chunk    *ipc.ClipData
}

// clipJSON is the union of the JSON fields of the clipboard channel (the field names of ipc.ClipControl, plus
// to_host / to_client of clip_restrict).
type clipJSON struct {
	Type     string          `json:"type"`
	ID       uint32          `json:"id"`
	Kind     string          `json:"kind"`
	Items    []ipc.ClipItem  `json:"items"`
	Reason   string          `json:"reason"`
	Names    []string        `json:"names"`
	Secret   bool            `json:"secret"`
	Policy   *ipc.ClipPolicy `json:"policy"`
	ToHost   *[]string       `json:"to_host"`
	ToClient *[]string       `json:"to_client"`
}

// clipFromClient are the CLIP_CONTROL kinds a client may send.
var clipFromClient = map[string]bool{ipc.ClipOffer: true, ipc.ClipAccept: true, ipc.ClipReject: true, ipc.ClipEnd: true,
	ipc.ClipDone: true, ipc.ClipAbort: true, ipc.ClipFetch: true}

const clipRestrictKind = "clip_restrict"

// ParseClipboardMessage validates a message from the clipboard channel: JSON text messages (at most
// ipc.MaxClipControl bytes, strict, unknown fields rejected) or one binary chunk. Errors are ErrClipMalformed.
func ParseClipboardMessage(data []byte, isString bool) (ClipClientMsg, error) {
	if !isString {
		if len(data) > maxClipBinary {
			return ClipClientMsg{}, ErrClipMalformed
		}
		d, err := ipc.ParseClipChunk(data)
		if err != nil {
			return ClipClientMsg{}, ErrClipMalformed
		}
		return ClipClientMsg{Chunk: d}, nil
	}
	if len(data) > ipc.MaxClipControl || !utf8.Valid(data) {
		return ClipClientMsg{}, ErrClipMalformed
	}
	var v clipJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return ClipClientMsg{}, ErrClipMalformed
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return ClipClientMsg{}, ErrClipMalformed
	}
	if v.Type == clipRestrictKind {
		if v.ID != 0 || v.Kind != "" || v.Items != nil || v.Reason != "" || v.Names != nil || v.Secret || v.Policy != nil ||
			v.ToHost == nil || v.ToClient == nil {
			return ClipClientMsg{}, ErrClipMalformed
		}
		r := &ClipRestrict{}
		var ok bool
		if r.ToHost, ok = canonicalKinds(*v.ToHost); !ok {
			return ClipClientMsg{}, ErrClipMalformed
		}
		if r.ToClient, ok = canonicalKinds(*v.ToClient); !ok {
			return ClipClientMsg{}, ErrClipMalformed
		}
		return ClipClientMsg{Restrict: r}, nil
	}
	if v.ToHost != nil || v.ToClient != nil || !clipFromClient[v.Type] {
		return ClipClientMsg{}, ErrClipMalformed
	}
	c := &ipc.ClipControl{Kind: v.Type, ID: v.ID, ClipKind: v.Kind, Items: v.Items, Reason: v.Reason, Names: v.Names,
		Secret: v.Secret, Policy: v.Policy}
	if err := c.Validate(); err != nil {
		return ClipClientMsg{}, ErrClipMalformed
	}
	return ClipClientMsg{Ctrl: c}, nil
}

// canonicalKinds checks a list of kinds (known, no duplicates) and returns it in the canonical order (never nil).
func canonicalKinds(l []string) ([]string, bool) {
	if len(l) > len(ipc.ClipKinds) {
		return nil, false
	}
	seen := map[string]bool{}
	for _, k := range l {
		if !ipc.IsClipKind(k) || seen[k] {
			return nil, false
		}
		seen[k] = true
	}
	out := []string{}
	for _, k := range ipc.ClipKinds {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, true
}

// intersectKinds returns the kinds of a that are also in b, in a's order (never nil).
func intersectKinds(a, b []string) []string {
	out := []string{}
	for _, k := range a {
		if slices.Contains(b, k) {
			out = append(out, k)
		}
	}
	return out
}

// ---- Tracker ----

type clipDir int

const (
	dirToHost   clipDir = iota // the client sends, the helper receives
	dirToClient                // the helper sends, the client receives
)

type clipState int

const (
	stFetching clipState = iota // to client: clip_fetch passed to the helper, waiting for its offer
	stOffered                   // the offer was passed to the receiver, waiting for clip_accept
	stSending                   // accepted: chunks flow
	stEnded                     // clip_end passed on, waiting for clip_done
)

// clipXfer is one running transfer. Its items are kept only while it runs.
type clipXfer struct {
	id    uint32
	kind  string
	items []ipc.ClipItem
	state clipState
	item  int   // index of the item the next chunk belongs to
	off   int64 // offset of the next chunk within that item
	last  time.Time
	until time.Time // with tapOnly: when it has to be complete (zero: no limit)
}

func (x *clipXfer) overdue(now time.Time) bool { return !x.until.IsZero() && !now.Before(x.until) }

// skipEmpty moves to the next item that still expects data (empty files have no chunks).
func (x *clipXfer) skipEmpty() {
	for x.item < len(x.items) && x.off == x.items[x.item].Size {
		x.item++
		x.off = 0
	}
}

func (x *clipXfer) complete() bool { return x.item >= len(x.items) }

// chunk checks that d is exactly the next expected chunk and advances. It returns an abort reason on a violation.
func (x *clipXfer) chunk(d *ipc.ClipData) string {
	if x.complete() || int(d.Item) != x.item || d.Offset != uint64(x.off) {
		return "error"
	}
	if int64(len(d.Data)) > x.items[x.item].Size-x.off {
		return "too_large"
	}
	x.off += int64(len(d.Data))
	x.skipEmpty()
	return ""
}

// clipOut is one message the tracker wants sent: to the helper (IPC), or to the client (JSON or a binary chunk).
type clipOut struct {
	helper ipc.Message
	client *ipc.ClipControl
	chunk  []byte
}

// ClipTracker follows the clipboard transfers of one peer. It is safe for concurrent use; it never calls out while
// holding its lock (the caller sends the returned messages).
type ClipTracker struct {
	mu       sync.Mutex
	now      func() time.Time
	server   ipc.ClipPolicy
	restrict *ClipRestrict
	x        [2]*clipXfer
	gone     [2]uint32 // the last finished or aborted id per direction (late messages for it are dropped quietly)
	counts   ClipCounts
	closed   bool
	tapOnly  bool // see Peer.CopyByTapOnly
	// buffered returns the amount buffered on the clipboard channel towards the client (nil: 0)
	buffered func() uint64
	// pacing of client -> host chunks (token bucket in bytes)
	tokens float64
	paceAt time.Time
}

// NewClipTracker creates a tracker with the server's policy. now is the clock (nil: time.Now).
func NewClipTracker(server ipc.ClipPolicy, now func() time.Time) *ClipTracker {
	if now == nil {
		now = time.Now
	}
	return &ClipTracker{server: server, now: now}
}

func (t *ClipTracker) effectiveLocked() ipc.ClipPolicy {
	p := t.server
	p.ToHost = append([]string{}, p.ToHost...)
	p.ToClient = append([]string{}, p.ToClient...)
	if t.restrict != nil {
		p.ToHost = intersectKinds(p.ToHost, t.restrict.ToHost)
		p.ToClient = intersectKinds(p.ToClient, t.restrict.ToClient)
	}
	return p
}

// Effective returns the effective policy (server settings ∩ device restriction), as sent to the helper.
func (t *ClipTracker) Effective() ipc.ClipPolicy {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.effectiveLocked()
}

// Counts returns the counts of completed transfers.
func (t *ClipTracker) Counts() ClipCounts {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.counts
}

func (t *ClipTracker) serverPolicyMsg() *ipc.ClipControl {
	p := t.server
	p.ToHost = append([]string{}, p.ToHost...)
	p.ToClient = append([]string{}, p.ToClient...)
	return &ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: &p}
}

func (t *ClipTracker) helperPolicyMsg() ipc.Message {
	p := t.effectiveLocked()
	return &ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: &p}
}

// Open is called when the clipboard channel opens: the client gets the server's policy.
func (t *ClipTracker) Open() []clipOut {
	t.mu.Lock()
	defer t.mu.Unlock()
	return []clipOut{{client: t.serverPolicyMsg()}}
}

// SetServerPolicy changes the server's policy (settings changed, or the helper's clipboard capability changed). The
// client gets the new server policy and the helper the new effective one; running transfers of kinds that are no
// longer allowed are aborted (canceled).
func (t *ClipTracker) SetServerPolicy(p ipc.ClipPolicy) []clipOut {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.server = p
	outs := []clipOut{{client: t.serverPolicyMsg()}, {helper: t.helperPolicyMsg()}}
	return append(outs, t.dropDisallowedLocked()...)
}

// dropDisallowedLocked aborts running transfers whose kind the effective policy no longer allows, or that exceed it.
func (t *ClipTracker) dropDisallowedLocked() []clipOut {
	eff := t.effectiveLocked()
	var outs []clipOut
	for d, x := range t.x {
		if x == nil {
			continue
		}
		toHost := clipDir(d) == dirToHost
		if !eff.Allows(toHost, x.kind) || (x.items != nil && eff.CheckItems(x.kind, x.items) != "") {
			outs = append(outs, t.abortLocked(clipDir(d), "canceled", true, true)...)
		}
	}
	return outs
}

// abortLocked ends the transfer of a direction and tells the sides chosen.
func (t *ClipTracker) abortLocked(d clipDir, reason string, client, helper bool) []clipOut {
	x := t.x[d]
	if x == nil {
		return nil
	}
	t.finishLocked(d)
	var outs []clipOut
	if client {
		outs = append(outs, clipOut{client: &ipc.ClipControl{Kind: ipc.ClipAbort, ID: x.id, Reason: reason}})
	}
	if helper {
		outs = append(outs, clipOut{helper: &ipc.ClipControl{Kind: ipc.ClipAbort, ID: x.id, Reason: reason}})
	}
	return outs
}

func (t *ClipTracker) finishLocked(d clipDir) {
	if x := t.x[d]; x != nil {
		t.gone[d] = x.id
		t.x[d] = nil
	}
}

// current returns the running transfer of a direction if it has the id.
func (t *ClipTracker) current(d clipDir, id uint32) *clipXfer {
	if x := t.x[d]; x != nil && x.id == id {
		return x
	}
	return nil
}

// late reports whether id belongs to a transfer that just ended (its in-flight messages are dropped quietly).
func (t *ClipTracker) late(id uint32) bool {
	return id != 0 && (t.gone[dirToHost] == id || t.gone[dirToClient] == id)
}

func (t *ClipTracker) unexpected(id uint32) error {
	if t.late(id) {
		return nil
	}
	return ErrClipUnexpected
}

// idInUse reports whether id is the id of a running transfer (ids must differ across directions).
func (t *ClipTracker) idInUse(id uint32) bool {
	return t.x[dirToHost] != nil && t.x[dirToHost].id == id || t.x[dirToClient] != nil && t.x[dirToClient].id == id
}

func rejectTo(id uint32, reason string) *ipc.ClipControl {
	return &ipc.ClipControl{Kind: ipc.ClipReject, ID: id, Reason: reason}
}

// FromClient handles a parsed message from the client. It returns the messages to send and an error (one of the
// ErrClip* values) for a message that was dropped or ended a transfer.
func (t *ClipTracker) FromClient(m ClipClientMsg) ([]clipOut, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, nil
	}
	now := t.now()
	if m.Restrict != nil {
		t.restrict = m.Restrict
		return append([]clipOut{{helper: t.helperPolicyMsg()}}, t.dropDisallowedLocked()...), nil
	}
	if d := m.Chunk; d != nil {
		x := t.current(dirToHost, d.ID)
		if x == nil || x.state != stSending {
			return nil, t.unexpected(d.ID)
		}
		if reason := x.chunk(d); reason != "" {
			return t.abortLocked(dirToHost, reason, true, true), ErrClipViolation
		}
		x.last = now
		return []clipOut{{helper: d}}, nil
	}
	c := m.Ctrl
	if c == nil {
		return nil, ErrClipMalformed
	}
	eff := t.effectiveLocked()
	switch c.Kind {
	case ipc.ClipOffer:
		switch {
		case t.idInUse(c.ID):
			return []clipOut{{client: rejectTo(c.ID, "invalid")}}, ErrClipUnexpected
		case t.x[dirToHost] != nil:
			return []clipOut{{client: rejectTo(c.ID, "busy")}}, nil
		case !eff.Allows(true, c.ClipKind):
			return []clipOut{{client: rejectTo(c.ID, "disabled")}}, nil
		}
		if r := eff.CheckItems(c.ClipKind, c.Items); r != "" {
			return []clipOut{{client: rejectTo(c.ID, r)}}, nil
		}
		t.x[dirToHost] = &clipXfer{id: c.ID, kind: c.ClipKind, items: c.Items, state: stOffered, last: now}
		return []clipOut{{helper: c}}, nil
	case ipc.ClipFetch:
		switch {
		case t.idInUse(c.ID):
			return []clipOut{{client: rejectTo(c.ID, "invalid")}}, ErrClipUnexpected
		case t.x[dirToClient] != nil:
			return []clipOut{{client: rejectTo(c.ID, "busy")}}, nil
		case !eff.Allows(false, c.ClipKind):
			return []clipOut{{client: rejectTo(c.ID, "disabled")}}, nil
		}
		x := &clipXfer{id: c.ID, kind: c.ClipKind, state: stFetching, last: now}
		if t.tapOnly && x.kind != ipc.ClipFile { // files are downloads: they do not replace the clipboard
			x.until = now.Add(clipTapTime)
		}
		t.x[dirToClient] = x
		return []clipOut{{helper: c}}, nil
	case ipc.ClipEnd:
		x := t.current(dirToHost, c.ID)
		if x == nil || x.state != stSending {
			return nil, t.unexpected(c.ID)
		}
		if !x.complete() {
			return t.abortLocked(dirToHost, "error", true, true), ErrClipViolation
		}
		x.state, x.last = stEnded, now
		return []clipOut{{helper: c}}, nil
	case ipc.ClipAccept, ipc.ClipReject:
		x := t.current(dirToClient, c.ID)
		if x == nil || x.state != stOffered {
			return nil, t.unexpected(c.ID)
		}
		if c.Kind == ipc.ClipReject {
			t.finishLocked(dirToClient)
		} else {
			x.state, x.last = stSending, now
			x.skipEmpty()
		}
		return []clipOut{{helper: c}}, nil
	case ipc.ClipDone:
		x := t.current(dirToClient, c.ID)
		if x == nil || x.state != stEnded || c.Names != nil {
			return nil, t.unexpected(c.ID)
		}
		t.counts.ToClient.add(x.kind)
		t.finishLocked(dirToClient)
		return []clipOut{{helper: c}}, nil
	case ipc.ClipAbort:
		for _, d := range []clipDir{dirToHost, dirToClient} {
			if t.current(d, c.ID) != nil {
				t.finishLocked(d)
				return []clipOut{{helper: c}}, nil
			}
		}
		return nil, t.unexpected(c.ID)
	}
	return nil, ErrClipMalformed
}

// FromHelper handles a CLIP_CONTROL or CLIP_DATA from the helper (trusted, but checked like the client's messages:
// offers only answer the client's pending clip_fetch, chunks follow the offer, sizes stay within the client's limits).
func (t *ClipTracker) FromHelper(m ipc.Message) ([]clipOut, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, nil
	}
	now := t.now()
	if d, ok := m.(*ipc.ClipData); ok {
		x := t.current(dirToClient, d.ID)
		if x == nil || x.state != stSending {
			return nil, t.unexpected(d.ID)
		}
		if x.overdue(now) {
			return t.abortLocked(dirToClient, "timeout", true, true), nil
		}
		if reason := x.chunk(d); reason != "" {
			return t.abortLocked(dirToClient, reason, true, true), ErrClipViolation
		}
		if t.buffered != nil && t.buffered()+uint64(len(d.Data)) > ClipMaxClientBuffered {
			return t.abortLocked(dirToClient, "error", true, true), ErrClipViolation
		}
		x.last = now
		return []clipOut{{chunk: ipc.AppendClipChunk(nil, d)}}, nil
	}
	c, ok := m.(*ipc.ClipControl)
	if !ok || c.Validate() != nil {
		return nil, ErrClipMalformed
	}
	eff := t.effectiveLocked()
	switch c.Kind {
	case ipc.ClipAvailable:
		if c.ClipKind != "" && !eff.Allows(false, c.ClipKind) {
			// Nothing the client may fetch: announce "nothing shareable" without details
			return []clipOut{{client: &ipc.ClipControl{Kind: ipc.ClipAvailable}}}, nil
		}
		return []clipOut{{client: c}}, nil
	case ipc.ClipOffer:
		x := t.current(dirToClient, c.ID)
		if x == nil || x.state != stFetching || c.ClipKind != x.kind {
			return nil, t.unexpected(c.ID)
		}
		if x.overdue(now) {
			return t.abortLocked(dirToClient, "timeout", true, true), nil
		}
		if r := eff.CheckItems(c.ClipKind, c.Items); r != "" || !eff.Allows(false, c.ClipKind) {
			if r == "" {
				r = "disabled"
			}
			t.finishLocked(dirToClient)
			return []clipOut{{helper: rejectTo(c.ID, r)}, {client: rejectTo(c.ID, r)}}, nil
		}
		x.items, x.state, x.last = c.Items, stOffered, now
		if !x.until.IsZero() { // text and images have one item
			rate := int64(clipTapRate)
			if t.server.Rate > 0 {
				rate = min(rate, t.server.Rate)
			}
			x.until = x.until.Add(time.Duration(c.Items[0].Size) * time.Second / time.Duration(rate))
		}
		return []clipOut{{client: c}}, nil
	case ipc.ClipReject:
		if x := t.current(dirToHost, c.ID); x != nil && x.state == stOffered {
			t.finishLocked(dirToHost)
			return []clipOut{{client: c}}, nil
		}
		if x := t.current(dirToClient, c.ID); x != nil && x.state == stFetching {
			t.finishLocked(dirToClient)
			return []clipOut{{client: c}}, nil
		}
		return nil, t.unexpected(c.ID)
	case ipc.ClipAccept:
		x := t.current(dirToHost, c.ID)
		if x == nil || x.state != stOffered {
			return nil, t.unexpected(c.ID)
		}
		x.state, x.last = stSending, now
		x.skipEmpty()
		return []clipOut{{client: c}}, nil
	case ipc.ClipEnd:
		x := t.current(dirToClient, c.ID)
		if x == nil || x.state != stSending {
			return nil, t.unexpected(c.ID)
		}
		if x.overdue(now) {
			return t.abortLocked(dirToClient, "timeout", true, true), nil
		}
		if !x.complete() {
			return t.abortLocked(dirToClient, "error", true, true), ErrClipViolation
		}
		x.until = time.Time{} // it is all there: how long the browser takes to store it is not limited by this
		x.state, x.last = stEnded, now
		return []clipOut{{client: c}}, nil
	case ipc.ClipDone:
		x := t.current(dirToHost, c.ID)
		if x == nil || x.state != stEnded {
			return nil, t.unexpected(c.ID)
		}
		t.counts.ToHost.add(x.kind)
		t.finishLocked(dirToHost)
		return []clipOut{{client: c}}, nil
	case ipc.ClipAbort:
		for _, d := range []clipDir{dirToHost, dirToClient} {
			if t.current(d, c.ID) != nil {
				t.finishLocked(d)
				return []clipOut{{client: c}}, nil
			}
		}
		return nil, t.unexpected(c.ID)
	}
	return nil, ErrClipUnexpected
}

// CheckStall aborts transfers that are overdue or without progress for ClipStallTimeout (timeout, to both sides).
func (t *ClipTracker) CheckStall() []clipOut {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	now := t.now()
	var outs []clipOut
	for d, x := range t.x {
		if x != nil && (x.overdue(now) || now.Sub(x.last) >= ClipStallTimeout) {
			outs = append(outs, t.abortLocked(clipDir(d), "timeout", true, true)...)
		}
	}
	return outs
}

// Close is called when the peer closes: running transfers are aborted towards the helper (disconnected), and
// nothing is handled afterwards.
func (t *ClipTracker) Close() []clipOut {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	var outs []clipOut
	for d := range t.x {
		outs = append(outs, t.abortLocked(clipDir(d), "disconnected", false, true)...)
	}
	t.closed = true
	return outs
}

func (t *ClipTracker) setBuffered(f func() uint64) {
	t.mu.Lock()
	t.buffered = f
	t.mu.Unlock()
}

// ---- Peer ----

// handleClip handles a message from the clipboard channel. Chunks are paced to the policy's rate here (blocking only
// this channel's message handler, as backpressure).
func (p *Peer) handleClip(data []byte, isString bool) error {
	if isString && !p.clipRL.Allow() {
		return errClipRate
	}
	if !isString && len(data) <= maxClipBinary {
		if w := p.clip.PaceWait(len(data)); w > 0 {
			sleep := p.clipSleep
			if sleep == nil {
				sleep = time.Sleep
			}
			sleep(w)
		}
	}
	m, err := ParseClipboardMessage(data, isString)
	if err != nil {
		return err
	}
	outs, err := p.clip.FromClient(m)
	p.flushClip(outs)
	return err
}

// HandleHelperClip passes a CLIP_CONTROL or CLIP_DATA from the helper to the client, after checking it. Called from
// the IPC receive goroutine; it never blocks on the client.
func (p *Peer) HandleHelperClip(m ipc.Message) {
	outs, err := p.clip.FromHelper(m)
	p.flushClip(outs)
	if err != nil {
		p.warnThrottled("clipboard-helper", "clipboard message from the helper discarded", "err", err)
	}
}

// SetClipPolicy applies a new server clipboard policy (sent to the client; the effective one to the helper).
func (p *Peer) SetClipPolicy(pol ipc.ClipPolicy) { p.flushClip(p.clip.SetServerPolicy(pol)) }

// ClipHelperPolicy returns the effective clipboard policy (server ∩ device), as the helper gets it.
func (p *Peer) ClipHelperPolicy() ipc.ClipPolicy { return p.clip.Effective() }

// ClipCounts returns the counts of completed clipboard transfers of this connection.
func (p *Peer) ClipCounts() ClipCounts { return p.clip.Counts() }

// CopyByTapOnly is for a helper that is trusted less. The client is told with every clip_available not to copy by
// itself, what it then fetches has to arrive soon, and the names that the helper gave to received files are not passed
// on, because the client would show them. Call it before HandleOffer.
func (p *Peer) CopyByTapOnly() {
	p.copyByTap = true
	p.clip.mu.Lock()
	p.clip.tapOnly = true
	p.clip.mu.Unlock()
}

// tapOnly is a message with "manual". It is not part of the IPC message: the helper has no say in it. A page from an
// older version refuses the unknown field, and so copies nothing.
type tapOnly struct {
	*ipc.ClipControl
	Manual bool `json:"manual"`
}

func (p *Peer) clipClientMsg(c *ipc.ClipControl) any {
	if !p.copyByTap {
		return c
	}
	switch c.Kind {
	case ipc.ClipAvailable:
		return tapOnly{c, true}
	case ipc.ClipDone:
		return &ipc.ClipControl{Kind: c.Kind, ID: c.ID}
	}
	return c
}

// flushClip sends what the tracker returned.
func (p *Peer) flushClip(outs []clipOut) {
	if len(outs) == 0 {
		return
	}
	p.mu.Lock()
	dc := p.channels[LabelClipboard]
	p.mu.Unlock()
	open := dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen
	for _, o := range outs {
		switch {
		case o.helper != nil:
			// The policy is sent whenever it may have changed, also to helpers without clipboard sharing (which refuse it
			// on the gateway's side); only the failure of a transfer message is worth a warning
			if c, ok := o.helper.(*ipc.ClipControl); ok && c.Kind == ipc.ClipPolicyKind {
				_ = p.sink.Send(o.helper)
			} else if err := p.sink.Send(o.helper); err != nil {
				p.warnThrottled("clipboard-send", "cannot pass a clipboard message to the helper", "err", err)
			}
		case o.client != nil:
			if open {
				if b, err := json.Marshal(p.clipClientMsg(o.client)); err == nil {
					_ = dc.SendText(string(b))
				}
			}
		case o.chunk != nil:
			if open {
				_ = dc.Send(o.chunk)
			}
		}
	}
}

// watchClipStall aborts stalled transfers until the peer closes.
func (p *Peer) watchClipStall() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.clipDone:
			return
		case <-t.C:
			p.flushClip(p.clip.CheckStall())
		}
	}
}

// PaceWait reserves n bytes of the client -> host rate (the effective policy's rate) and returns how long to wait
// before passing the chunk on.
func (t *ClipTracker) PaceWait(n int) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	rate := float64(t.server.Rate)
	if rate <= 0 {
		rate = float64(ipc.MinClipRate)
	}
	now := t.now()
	if t.paceAt.IsZero() {
		t.tokens = clipPaceBurst
	} else {
		t.tokens = min(t.tokens+now.Sub(t.paceAt).Seconds()*rate, clipPaceBurst)
	}
	t.paceAt = now
	t.tokens -= float64(n)
	if t.tokens >= 0 {
		return 0
	}
	return time.Duration(-t.tokens / rate * float64(time.Second))
}
