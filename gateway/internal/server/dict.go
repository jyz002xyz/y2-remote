package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Dictionaries of the own keyboard's suggestions (web/suggest.js; E1, 2026-12-22). They are served from web/dict/
// by the shape of their names, not from the fixed file list, so that a new dictionary does not need a new gateway:
// "<lang>.<16 hex digits>.txt", where the digits are the start of the file's SHA-256. A file whose content does not
// match its name is not served (nor offered), so the name can be cached for long: the same name is always the same
// content. Only for a session, like the other files of the app.
const dictDir = "dict"

var dictName = regexp.MustCompile(`^([a-z]{2})\.([0-9a-f]{16})\.txt$`)

// dictMaxBytes: a dictionary larger than this is not served (the page reads it whole)
const dictMaxBytes = 8 << 20

type dictCache struct {
	mu sync.Mutex
	ok map[string]string // file name -> "size/mtime" for which its content was checked against its name
}

// dictChecked reports whether name in web/dict is a dictionary whose content matches its name (checked once per size
// and modification time)
func (s *Server) dictChecked(name string) (os.FileInfo, bool) {
	m := dictName.FindStringSubmatch(name)
	if m == nil {
		return nil, false
	}
	p := filepath.Join(s.cfg.WebDir, dictDir, name)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > dictMaxBytes {
		return nil, false
	}
	stamp := strconv.FormatInt(fi.Size(), 10) + "/" + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
	s.dicts.mu.Lock()
	done := s.dicts.ok[name] == stamp
	s.dicts.mu.Unlock()
	if done {
		return fi, true
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:8]) != m[2] {
		s.log.Warn("dictionary content does not match its name; not served", "file", name)
		return nil, false
	}
	s.dicts.mu.Lock()
	if s.dicts.ok == nil {
		s.dicts.ok = map[string]string{}
	}
	s.dicts.ok[name] = stamp
	s.dicts.mu.Unlock()
	return fi, true
}

// dictionaries returns the dictionary to use for each language: { "en": "/dict/en.<digits>.txt" }. With more than one
// file for a language, the newest one
func (s *Server) dictionaries() map[string]string {
	ents, err := os.ReadDir(filepath.Join(s.cfg.WebDir, dictDir))
	if err != nil {
		return map[string]string{}
	}
	type cand struct {
		name string
		mod  time.Time
	}
	best := map[string]cand{}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names {
		m := dictName.FindStringSubmatch(n)
		if m == nil {
			continue
		}
		fi, ok := s.dictChecked(n)
		if !ok {
			continue
		}
		if c, seen := best[m[1]]; !seen || fi.ModTime().After(c.mod) {
			best[m[1]] = cand{n, fi.ModTime()}
		}
	}
	out := make(map[string]string, len(best))
	for lang, c := range best {
		out[lang] = "/" + dictDir + "/" + c.name
	}
	return out
}

// handleDict serves GET /dict/{name}: a session is needed; the content must match the name; cached for a year
func (s *Server) handleDict(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.SessionFromCookie(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// The content is read and checked here again, so that what is sent is what was checked (the file may be replaced
	// at any time)
	name := r.PathValue("name")
	m := dictName.FindStringSubmatch(name)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(s.cfg.WebDir, dictDir, name)
	if li, err := os.Lstat(p); err != nil || !li.Mode().IsRegular() { // no links
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > dictMaxBytes {
		http.NotFound(w, r)
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, dictMaxBytes+1))
	if err != nil || len(b) > dictMaxBytes {
		http.NotFound(w, r)
		return
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:8]) != m[2] {
		s.log.Warn("dictionary content does not match its name; not served", "file", name)
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	http.ServeContent(w, r, name, fi.ModTime(), bytes.NewReader(b))
}
