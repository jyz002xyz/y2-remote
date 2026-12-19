package ipc

import (
	"encoding/binary"
	"slices"
	"unicode/utf8"
)

// Clipboard sharing (docs/CLIPBOARD.md, docs/IPC.md section 9). Used only with helpers that declare CapClipboard.

// CLIP_CONTROL kinds
const (
	ClipPolicyKind = "clip_policy"    // gateway -> helper: the effective policy
	ClipOffer      = "clip_offer"     // sender -> receiver
	ClipAccept     = "clip_accept"    // receiver -> sender
	ClipReject     = "clip_reject"    // receiver -> sender
	ClipEnd        = "clip_end"       // sender -> receiver: all chunks were sent
	ClipDone       = "clip_done"      // receiver -> sender: checked and committed
	ClipAbort      = "clip_abort"     // either
	ClipAvailable  = "clip_available" // helper -> gateway: the host clipboard changed (no content)
	ClipFetch      = "clip_fetch"     // gateway -> helper: send the current host content of a kind
)

// Kinds of clipboard content
const (
	ClipText  = "text"
	ClipImage = "image"
	ClipFile  = "file"
)

// ClipKinds are the kinds in their canonical order.
var ClipKinds = []string{ClipText, ClipImage, ClipFile}

// IsClipKind reports whether k is a known kind of clipboard content.
func IsClipKind(k string) bool { return slices.Contains(ClipKinds, k) }

// Reasons for clip_reject
var ClipRejectReasons = []string{"disabled", "too_large", "busy", "locked", "no_space", "invalid", "empty", "secret"}

// Reasons for clip_abort
var ClipAbortReasons = []string{"canceled", "timeout", "too_large", "locked", "disconnected", "error"}

// Limits of clipboard messages. The configurable limits (ClipPolicy) must stay within the Max* values.
const (
	MaxClipID          = 1<<31 - 1
	MaxClipItems       = 100       // files per transfer
	MaxClipNameBytes   = 255       // UTF-8 bytes of a file name
	MaxClipChunk       = 16 << 10  // data bytes per chunk
	MaxClipControl     = 60 << 10  // CLIP_CONTROL JSON (also below the DataChannel message size of 64 KiB)
	MaxClipText        = 16 << 20  // per policy max_text
	MaxClipImage       = 256 << 20 // per policy max_image
	MaxClipFile        = 4 << 30   // per policy max_file
	MaxClipTotal       = 16 << 30  // per policy max_total
	MinClipRate        = 256 << 10 // bytes/second
	MaxClipRate        = 100 << 20 // bytes/second
	clipDataHeaderSize = 4 + 2 + 8
)

// ClipItem is one item of an offer or announcement: its size and, for files, its name.
type ClipItem struct {
	Size int64  `json:"size"`
	Name string `json:"name,omitempty"`
}

// ClipPolicy is what is allowed and the limits (bytes; Rate in bytes/second).
type ClipPolicy struct {
	ToHost   []string `json:"to_host"`
	ToClient []string `json:"to_client"`
	MaxText  int64    `json:"max_text"`
	MaxImage int64    `json:"max_image"`
	MaxFile  int64    `json:"max_file"`
	MaxFiles int      `json:"max_files"`
	MaxTotal int64    `json:"max_total"`
	Rate     int64    `json:"rate"`
}

// Allows reports whether kind is allowed in the direction (toHost: client to host).
func (p *ClipPolicy) Allows(toHost bool, kind string) bool {
	if toHost {
		return slices.Contains(p.ToHost, kind)
	}
	return slices.Contains(p.ToClient, kind)
}

// MaxSize returns the size limit of one item of kind.
func (p *ClipPolicy) MaxSize(kind string) int64 {
	switch kind {
	case ClipText:
		return p.MaxText
	case ClipImage:
		return p.MaxImage
	}
	return p.MaxFile
}

// CheckItems checks an offer's items against the policy (sizes, number of files, total). It returns a clip_reject
// reason, or "" if they are within the limits.
func (p *ClipPolicy) CheckItems(kind string, items []ClipItem) string {
	if kind == ClipFile && len(items) > p.MaxFiles {
		return "too_large"
	}
	var total int64
	for _, it := range items {
		if it.Size > p.MaxSize(kind) {
			return "too_large"
		}
		total += it.Size
	}
	if total > p.MaxTotal {
		return "too_large"
	}
	return ""
}

// Validate checks the policy's kinds and limits.
func (p *ClipPolicy) Validate() error {
	for _, l := range [][]string{p.ToHost, p.ToClient} {
		if l == nil {
			return invalid("clip_policy lists must be present (empty means off)")
		}
		seen := map[string]bool{}
		for _, k := range l {
			if !IsClipKind(k) || seen[k] {
				return invalid("invalid clip_policy kind (%q)", k)
			}
			seen[k] = true
		}
	}
	if p.MaxText < 1 || p.MaxText > MaxClipText || p.MaxImage < 1 || p.MaxImage > MaxClipImage ||
		p.MaxFile < 1 || p.MaxFile > MaxClipFile || p.MaxFiles < 1 || p.MaxFiles > MaxClipItems ||
		p.MaxTotal < 1 || p.MaxTotal > MaxClipTotal || p.Rate < MinClipRate || p.Rate > MaxClipRate {
		return invalid("clip_policy limit out of range")
	}
	return nil
}

// ClipControl is a clipboard control message (CLIP_CONTROL, JSON). The fields used depend on Kind.
type ClipControl struct {
	Kind     string      `json:"type"`
	ID       uint32      `json:"id,omitempty"`
	ClipKind string      `json:"kind,omitempty"`
	Items    []ClipItem  `json:"items,omitempty"`
	Reason   string      `json:"reason,omitempty"`
	Names    []string    `json:"names,omitempty"`
	Secret   bool        `json:"secret,omitempty"`
	Policy   *ClipPolicy `json:"policy,omitempty"`
}

func (*ClipControl) Type() MsgType { return TypeClipControl }

// ValidClipName reports whether a file name may be carried in a message: valid UTF-8, 1 to MaxClipNameBytes bytes,
// no control characters. It says nothing about whether the name is safe on a file system (the receiving helper
// sanitizes it).
func ValidClipName(s string) bool {
	if s == "" || len(s) > MaxClipNameBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}

// Field rules of ClipControl kinds
const (
	fNo  = iota // must be absent
	fReq        // must be present
	fOpt        // may be present
)

type clipFields struct{ id, kind, items, reason, names, secret, policy int }

var clipRules = map[string]clipFields{
	ClipPolicyKind: {policy: fReq},
	ClipOffer:      {id: fReq, kind: fReq, items: fReq},
	ClipAvailable:  {kind: fOpt, items: fOpt, secret: fOpt},
	ClipAccept:     {id: fReq},
	ClipEnd:        {id: fReq},
	ClipDone:       {id: fReq, names: fOpt},
	ClipReject:     {id: fReq, reason: fReq},
	ClipAbort:      {id: fReq, reason: fReq},
	ClipFetch:      {id: fReq, kind: fReq},
}

func fieldOK(rule int, present bool) bool {
	return rule == fOpt || (rule == fReq) == present
}

func (c *ClipControl) Validate() error {
	r, known := clipRules[c.Kind]
	if !known {
		return invalid("unknown CLIP_CONTROL type %q", c.Kind)
	}
	if !fieldOK(r.id, c.ID != 0) || !fieldOK(r.kind, c.ClipKind != "") || !fieldOK(r.items, c.Items != nil) ||
		!fieldOK(r.reason, c.Reason != "") || !fieldOK(r.names, c.Names != nil) || !fieldOK(r.secret, c.Secret) ||
		!fieldOK(r.policy, c.Policy != nil) {
		return invalid("%s has missing or unrelated fields", c.Kind)
	}
	if c.ID > MaxClipID {
		return invalid("clip id out of range")
	}
	switch c.Kind {
	case ClipPolicyKind:
		return c.Policy.Validate()
	case ClipOffer:
		return c.validateItems()
	case ClipAvailable:
		if c.ClipKind == "" {
			if c.Items != nil {
				return invalid("clip_available without a kind has no items")
			}
			return nil
		}
		return c.validateItems()
	case ClipDone:
		if len(c.Names) > MaxClipItems {
			return invalid("too many clip_done names")
		}
		for _, n := range c.Names {
			if !ValidClipName(n) {
				return invalid("invalid clip_done name")
			}
		}
	case ClipReject:
		if !slices.Contains(ClipRejectReasons, c.Reason) {
			return invalid("invalid clip_reject reason (%q)", c.Reason)
		}
	case ClipAbort:
		if !slices.Contains(ClipAbortReasons, c.Reason) {
			return invalid("invalid clip_abort reason (%q)", c.Reason)
		}
	case ClipFetch:
		if !IsClipKind(c.ClipKind) {
			return invalid("invalid clip_fetch kind (%q)", c.ClipKind)
		}
	}
	return nil
}

// validateItems checks kind and items of an offer or announcement. Text and images are one item without a name;
// files are 1 to MaxClipItems items with names.
func (c *ClipControl) validateItems() error {
	if !IsClipKind(c.ClipKind) {
		return invalid("invalid clip kind (%q)", c.ClipKind)
	}
	if len(c.Items) == 0 || len(c.Items) > MaxClipItems {
		return invalid("invalid number of clip items (%d)", len(c.Items))
	}
	if c.ClipKind != ClipFile && len(c.Items) != 1 {
		return invalid("%s has exactly one item", c.ClipKind)
	}
	for _, it := range c.Items {
		if it.Size < 0 || it.Size > MaxClipTotal || (it.Size == 0 && c.ClipKind != ClipFile) {
			return invalid("invalid clip item size")
		}
		if (c.ClipKind == ClipFile) != (it.Name != "") || (it.Name != "" && !ValidClipName(it.Name)) {
			return invalid("invalid clip item name")
		}
	}
	return nil
}

func (c *ClipControl) appendPayload(dst []byte) ([]byte, error) {
	return appendJSON(dst, c, MaxClipControl)
}

func decodeClipControl(b []byte) (*ClipControl, error) {
	if len(b) > MaxClipControl {
		return nil, invalid("CLIP_CONTROL is too large (%d bytes)", len(b))
	}
	c := &ClipControl{}
	if err := strictJSON(b, c); err != nil {
		return nil, err
	}
	return c, c.Validate()
}

// ClipData is one chunk of clipboard content (CLIP_DATA): the transfer id, the item index, the offset within the
// item and the data.
type ClipData struct {
	ID     uint32
	Item   uint16
	Offset uint64
	Data   []byte
}

func (*ClipData) Type() MsgType { return TypeClipData }

func (d *ClipData) Validate() error {
	if d.ID == 0 || d.ID > MaxClipID {
		return invalid("clip id out of range")
	}
	if int(d.Item) >= MaxClipItems {
		return invalid("clip item index out of range (%d)", d.Item)
	}
	if d.Offset > MaxClipTotal {
		return invalid("clip offset out of range")
	}
	if len(d.Data) == 0 || len(d.Data) > MaxClipChunk {
		return invalid("invalid clip chunk length (%d)", len(d.Data))
	}
	return nil
}

func (d *ClipData) appendPayload(dst []byte) ([]byte, error) {
	return AppendClipChunk(dst, d), nil
}

// AppendClipChunk appends the binary chunk layout (shared by CLIP_DATA and the DataChannel) to dst.
func AppendClipChunk(dst []byte, d *ClipData) []byte {
	dst = binary.BigEndian.AppendUint32(dst, d.ID)
	dst = binary.BigEndian.AppendUint16(dst, d.Item)
	dst = binary.BigEndian.AppendUint64(dst, d.Offset)
	return append(dst, d.Data...)
}

// ParseClipChunk reads the binary chunk layout (CLIP_DATA payload or a DataChannel binary message) and validates it.
// The data is copied.
func ParseClipChunk(b []byte) (*ClipData, error) {
	if len(b) <= clipDataHeaderSize {
		return nil, invalid("clip chunk too short (%d bytes)", len(b))
	}
	d := &ClipData{
		ID:     binary.BigEndian.Uint32(b[0:4]),
		Item:   binary.BigEndian.Uint16(b[4:6]),
		Offset: binary.BigEndian.Uint64(b[6:14]),
		Data:   append([]byte(nil), b[clipDataHeaderSize:]...),
	}
	return d, d.Validate()
}
