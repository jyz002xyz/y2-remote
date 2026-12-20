// Package clipboard is the Win32 clipboard access layer of the Windows helper (docs/CLIPBOARD.md section 5): text
// (CF_UNICODETEXT), images (the registered "PNG" format; D15: PNG passed through) and files (CF_HDROP), change
// notifications (AddClipboardFormatListener), the markers y2-remote puts on its own writes, and detection of content
// that other programs marked as secret.
//
// The transfer state machine (offers, chunks, limits, saving files) is shared with the other helpers (ipc/clipshare);
// Share (share.go) connects it to this layer. Text and PNG images are shared; files are not shared on Windows yet.
// Clipboard contents, sizes, lengths and file names are never logged by this package.
//
// The encoders and decoders of the clipboard formats are pure functions, tested and fuzzed on every operating system;
// clipboard_windows.go does the system calls.
package clipboard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"

	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

// Registered format names.
const (
	// FormatPNG is the de-facto standard name used by browsers and image editors for PNG data
	FormatPNG = "PNG"
	// FormatOwn marks content written by y2-remote (the same name as the MIME type on Linux)
	FormatOwn = "application/x-y2-remote"
	// The formats Windows and clipboard managers honour (see "Clipboard Formats" in the Win32 documentation):
	// content with FormatExclude is ignored by clipboard monitors; FormatHistory and FormatCloud with a DWORD 0 keep it
	// out of the clipboard history and the cloud clipboard. Password managers set them, so they also mark secrets
	FormatExclude = "ExcludeClipboardContentFromMonitorProcessing"
	FormatHistory = "CanIncludeInClipboardHistory"
	FormatCloud   = "CanUploadToCloudClipboard"
)

// Kinds of content (the same names as ipc.ClipKinds).
const (
	KindText  = "text"
	KindImage = "image"
	KindFile  = "file"
)

// Info describes the current clipboard content without reading it.
type Info struct {
	Kinds  []string // kinds present, in the order text, image, file
	Own    bool     // written by y2-remote (FormatOwn present)
	Secret bool     // marked as secret by its writer (not announced or sent)
}

// Classify decides Own and Secret from the formats present. history is the DWORD of FormatHistory if present.
func Classify(hasOwn, hasExclude bool, history *uint32) (own, secret bool) {
	if hasOwn {
		return true, false
	}
	return false, hasExclude || (history != nil && *history == 0)
}

// ErrFormat means clipboard data is malformed or exceeds a limit.
var ErrFormat = errors.New("invalid clipboard data")

// ErrNone means the clipboard has no content of the requested kind.
var ErrNone = errors.New("no content of this kind on the clipboard")

// ErrTooLarge means clipboard data exceeds a size limit. It is also ErrFormat, and clipshare.ErrTooLarge so that
// clipboard sharing reports "too large" instead of nothing.
var ErrTooLarge = fmt.Errorf("%w: %w", ErrFormat, clipshare.ErrTooLarge)

// EncodeText encodes text as CF_UNICODETEXT (UTF-16LE with a terminating NUL).
func EncodeText(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 0, 2*len(u)+2)
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return append(b, 0, 0)
}

// DecodeText decodes CF_UNICODETEXT data: UTF-16LE up to the first NUL (GlobalSize may be larger than the text).
// maxBytes bounds the UTF-8 result; longer text returns ErrFormat. Unpaired surrogates become U+FFFD.
func DecodeText(b []byte, maxBytes int) (string, error) {
	n := len(b) / 2
	u := make([]uint16, 0, min(n, maxBytes+1))
	for i := 0; i < n; i++ {
		c := binary.LittleEndian.Uint16(b[2*i:])
		if c == 0 {
			break
		}
		u = append(u, c)
		if len(u) > 2*maxBytes+2 {
			return "", ErrTooLarge
		}
	}
	s := string(utf16.Decode(u))
	if len(s) > maxBytes {
		return "", ErrTooLarge
	}
	return s, nil
}

// dropFilesHeader is sizeof(DROPFILES): pFiles, pt.x, pt.y, fNC, fWide.
const dropFilesHeader = 20

// MaxPath is the longest path accepted in CF_HDROP (UTF-16 code units, the extended-length limit).
const MaxPath = 32767

// EncodeHDROP builds CF_HDROP data (a DROPFILES header followed by NUL-separated UTF-16 paths and a final NUL).
func EncodeHDROP(paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("%w: no files", ErrFormat)
	}
	b := make([]byte, dropFilesHeader)
	binary.LittleEndian.PutUint32(b[0:], dropFilesHeader)
	binary.LittleEndian.PutUint32(b[16:], 1) // fWide
	for _, p := range paths {
		u := utf16.Encode([]rune(p))
		if len(u) == 0 || len(u) > MaxPath {
			return nil, fmt.Errorf("%w: invalid path length", ErrFormat)
		}
		for _, c := range u {
			if c == 0 {
				return nil, fmt.Errorf("%w: NUL in a path", ErrFormat)
			}
			b = binary.LittleEndian.AppendUint16(b, c)
		}
		b = append(b, 0, 0)
	}
	return append(b, 0, 0), nil
}

// DecodeHDROP parses CF_HDROP data. Only the wide (UTF-16) form is accepted. maxFiles bounds the number of paths.
// Every path must be non-empty and at most MaxPath code units, and the list must be terminated.
func DecodeHDROP(b []byte, maxFiles int) ([]string, error) {
	if len(b) < dropFilesHeader {
		return nil, fmt.Errorf("%w: DROPFILES too short", ErrFormat)
	}
	off := binary.LittleEndian.Uint32(b[0:])
	wide := binary.LittleEndian.Uint32(b[16:])
	if wide != 1 {
		return nil, fmt.Errorf("%w: not a wide file list", ErrFormat)
	}
	if off < dropFilesHeader || uint64(off) > uint64(len(b)) || off%2 != 0 {
		return nil, fmt.Errorf("%w: bad file list offset", ErrFormat)
	}
	data := b[off:]
	var out []string
	var cur []uint16
	for i := 0; i+1 < len(data); i += 2 {
		c := binary.LittleEndian.Uint16(data[i:])
		if c != 0 {
			if len(cur) >= MaxPath {
				return nil, fmt.Errorf("%w: path too long", ErrFormat)
			}
			cur = append(cur, c)
			continue
		}
		if len(cur) == 0 {
			if len(out) == 0 {
				return nil, fmt.Errorf("%w: empty file list", ErrFormat)
			}
			return out, nil
		}
		if len(out) >= maxFiles {
			return nil, fmt.Errorf("%w: too many files", ErrFormat)
		}
		out = append(out, string(utf16.Decode(cur)))
		cur = cur[:0]
	}
	return nil, fmt.Errorf("%w: file list not terminated", ErrFormat)
}
