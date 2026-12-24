package clipshare

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"net/url"
	"path/filepath"
	"strings"
)

// MIME types used for clipboard sharing (docs/CLIPBOARD.md section 5).
const (
	MIMEPNG         = "image/png"
	MIMEURIList     = "text/uri-list"
	MIMEGnomeCopied = "x-special/gnome-copied-files"
	// MIMESecret is offered by password managers (KDE's convention, also used by KeePassXC); its presence marks the
	// content secret: it is never sent to the client.
	MIMESecret = "x-kde-passwordManagerHint"
)

// textReadOrder are the types text is read from, in order of preference. Plain text/plain and STRING are not used:
// their encoding is not defined as UTF-8 (the content is still checked to be valid UTF-8).
var textReadOrder = []string{"text/plain;charset=utf-8", "text/plain;charset=UTF-8", "UTF8_STRING"}

// maxURIList limits the size of a file list read from the clipboard.
const maxURIList = 1 << 20

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// pngEnd is the IEND chunk every complete PNG ends with.
var pngEnd = []byte("\x00\x00\x00\x00IEND\xae\x42\x60\x82")

// maxPixels limits the picture an image may hold: the program it is pasted into decodes it, and a small file can
// describe a huge picture (an 8K screen is 33 million pixels; the same limit as web/clipboard.js).
const maxPixels = 100_000_000

// ValidPNG checks that b looks like a complete PNG: the signature, a valid IHDR chunk (with its CRC) as the first chunk,
// chunks that follow each other up to IEND at the end, at least one of them image data, and at most maxPixels. It does
// not decode the image data.
func ValidPNG(b []byte) bool {
	const ihdrEnd = 8 + 8 + 13 + 4
	if len(b) < ihdrEnd+len(pngEnd) || !bytes.HasPrefix(b, pngSignature) || !bytes.HasSuffix(b, pngEnd) {
		return false
	}
	if binary.BigEndian.Uint32(b[8:12]) != 13 || string(b[12:16]) != "IHDR" {
		return false
	}
	w, h := binary.BigEndian.Uint32(b[16:20]), binary.BigEndian.Uint32(b[20:24])
	if w == 0 || h == 0 || uint64(w)*uint64(h) > maxPixels {
		return false
	}
	depth, color := b[24], b[25]
	ok := false
	switch color {
	case 0: // grayscale
		ok = depth == 1 || depth == 2 || depth == 4 || depth == 8 || depth == 16
	case 3: // palette
		ok = depth == 1 || depth == 2 || depth == 4 || depth == 8
	case 2, 4, 6: // RGB, gray+alpha, RGBA
		ok = depth == 8 || depth == 16
	}
	if !ok || b[26] != 0 || b[27] != 0 || b[28] > 1 {
		return false
	}
	if crc32.ChecksumIEEE(b[12:29]) != binary.BigEndian.Uint32(b[29:33]) {
		return false
	}
	data := false
	for rest := b[ihdrEnd:]; len(rest) >= 12; {
		n := uint64(binary.BigEndian.Uint32(rest[:4]))
		if n > uint64(len(rest)-12) {
			return false
		}
		switch string(rest[4:8]) {
		case "IDAT":
			data = true
		case "IEND":
			return data && len(rest) == len(pngEnd)
		}
		rest = rest[12+n:]
	}
	return false
}

// ParseFileList reads a file list from the clipboard: text/uri-list (one URI per line, "#" comments) or
// x-special/gnome-copied-files (a first line "copy" or "cut", then URIs). Only local file URIs (no host, or
// localhost) with clean absolute paths are returned.
func ParseFileList(b []byte, gnome bool) []string {
	lines := strings.Split(string(b), "\n")
	if gnome {
		if len(lines) == 0 || (strings.TrimSpace(lines[0]) != "copy" && strings.TrimSpace(lines[0]) != "cut") {
			return nil
		}
		lines = lines[1:]
	}
	var out []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		u, err := url.Parse(l)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || u.User != nil ||
			u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		p := u.Path
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
			continue
		}
		out = append(out, p)
		if len(out) >= 1000 {
			break
		}
	}
	return out
}

// FileURI returns the file:// URI of an absolute path, percent-encoded.
func FileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// FileListContent returns the clipboard types offering the files: x-special/gnome-copied-files (so that paste in Files
// copies them) and text/uri-list.
func FileListContent(paths []string) map[string][]byte {
	uris := make([]string, len(paths))
	for i, p := range paths {
		uris[i] = FileURI(p)
	}
	return map[string][]byte{
		MIMEGnomeCopied: []byte("copy\n" + strings.Join(uris, "\n")),
		MIMEURIList:     []byte(strings.Join(uris, "\r\n") + "\r\n"),
	}
}
