package server

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The web version (added 2026-12-22): a short fingerprint of the content of the web files the gateway serves. It goes
// to the client in /api/session (web_version). The page shows the one it was loaded with in the HUD, and when a later
// connection finds another one (the web directory was updated while the page stayed open; reconnecting does not load
// the JavaScript again), it asks for a reload. The web directory can change while the gateway runs (the gateway
// serves it as it is), so the fingerprint is worked out when asked, and kept while no file's size or time changed.

// webFiles are the names of every file served from the web directory, sorted (those of the terminal also when it is
// switched off: the version tells the files apart, not the settings).
func webFiles() []string {
	names := []string{"index.html", "login.html", "admin.html"}
	for _, m := range []map[string]string{publicFiles, privateFiles, terminalFiles} {
		for _, f := range m {
			names = append(names, f)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

type webVersionCache struct {
	mu    sync.Mutex
	stamp string // the names, sizes and times the fingerprint was made from
	ver   string
}

// webVersion returns the fingerprint of the served web files: the first 8 hexadecimal digits of SHA-256 over each
// file's name and content (a missing file counts as missing). It holds nothing secret: the files are the same for
// every client.
func (s *Server) webVersion() string {
	names := webFiles()
	var stamp []byte
	for _, n := range names {
		stamp = append(stamp, n...)
		if fi, err := os.Stat(filepath.Join(s.cfg.WebDir, n)); err == nil {
			stamp = binary.AppendVarint(stamp, fi.Size())
			stamp = binary.AppendVarint(stamp, fi.ModTime().UnixNano())
		} else {
			stamp = append(stamp, '-')
		}
		stamp = append(stamp, 0)
	}
	c := &s.webVer
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ver != "" && c.stamp == string(stamp) {
		return c.ver
	}
	h := sha256.New()
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(s.cfg.WebDir, n))
		h.Write([]byte(n))
		h.Write([]byte{0})
		if err != nil {
			h.Write([]byte{1})
			continue
		}
		h.Write(binary.AppendUvarint(nil, uint64(len(b))))
		h.Write(b)
	}
	c.stamp = string(stamp)
	c.ver = hex.EncodeToString(h.Sum(nil))[:8]
	return c.ver
}

// logWebVersion logs the fingerprint once at start (to compare with what a page shows).
func (s *Server) logWebVersion() {
	t := time.Now()
	v := s.webVersion()
	s.log.Info("web files", "dir", s.cfg.WebDir, "web_version", v, "files", len(webFiles()), "took_ms", time.Since(t).Milliseconds())
}
