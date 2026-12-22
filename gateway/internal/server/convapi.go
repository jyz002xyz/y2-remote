package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/gateway/internal/conv"
)

// Japanese conversion for the own keyboard (J1, added 2026-12-22; internal/conv). POST /api/conv takes the reading
// being composed ({"r": "にほんご"}) and returns candidates ({"ok": true, "c": [{"t": "日本語", "n": 4}, ...], "s": 4});
// s is where the first phrase ends. A request may give that end ("s": 1 to the reading's length, J3): the candidates
// are then for the characters before it only. "rest" has the best way to write what follows such a candidate, by the
// number of characters it covers ({"3": "語"}): sent with it when the page has to send the whole reading at once.
// The reading and the candidates are never logged, audited or kept. The dictionary is read on the first use (a few
// hundred milliseconds; about 70 MiB); meanwhile the answer is 503 "loading" and the page asks again.
const (
	convRate  = 30 // requests a second for one login session
	convBurst = 60
)

type convState struct {
	mu      sync.Mutex
	dict    *conv.Dict
	path    string // the file it was read from
	loading bool
	failed  string // the file that could not be read (not tried again until another file is there)
	buckets map[string]*convBucket
}

type convBucket struct {
	tokens float64
	last   time.Time
}

// convAvailable reports whether there is a dictionary file (for /api/session).
func (s *Server) convAvailable() bool {
	p, err := conv.Find(filepath.Join(s.cfg.WebDir, dictDir))
	return err == nil && p != ""
}

// convDict returns the loaded dictionary, starting to load it when needed. ok false: none (yet).
func (s *Server) convDict() (d *conv.Dict, loading bool) {
	c := &s.conv
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dict != nil {
		return c.dict, false
	}
	if c.loading {
		return nil, true
	}
	p, err := conv.Find(filepath.Join(s.cfg.WebDir, dictDir))
	if err != nil || p == "" || p == c.failed {
		return nil, false
	}
	c.loading = true
	go func() {
		t0 := time.Now()
		d, err := conv.Load(p)
		// reading takes about twice the memory the dictionary keeps (the file unpacked, then parsed): give the rest
		// back to the OS now rather than over the next minutes
		debug.FreeOSMemory()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.loading = false
		if err != nil {
			c.failed = p
			s.log.Warn("cannot read the Japanese conversion dictionary", "file", filepath.Base(p), "err", err)
			return
		}
		c.dict, c.path = d, p
		s.log.Info("Japanese conversion dictionary loaded", "file", filepath.Base(p), "words", d.Words(), "took_ms", time.Since(t0).Milliseconds())
	}()
	return nil, true
}

// convAllow takes one request from the session's bucket.
func (s *Server) convAllow(session string, now time.Time) bool {
	c := &s.conv
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buckets == nil {
		c.buckets = map[string]*convBucket{}
	}
	b := c.buckets[session]
	if b == nil {
		if len(c.buckets) > 1000 { // forget the old sessions
			for k, v := range c.buckets {
				if now.Sub(v.last) > time.Minute {
					delete(c.buckets, k)
				}
			}
		}
		b = &convBucket{tokens: convBurst, last: now}
		c.buckets[session] = b
	}
	b.tokens = min(convBurst, b.tokens+now.Sub(b.last).Seconds()*convRate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// convReadingOK accepts a reading of printable characters only, at most conv.MaxReading of them.
func convReadingOK(r string) bool {
	if r == "" || !utf8.ValidString(r) || utf8.RuneCountInString(r) > conv.MaxReading {
		return false
	}
	for _, c := range r {
		if !unicode.IsPrint(c) || unicode.IsSpace(c) {
			return false
		}
	}
	return true
}

func (s *Server) handleConv(w http.ResponseWriter, r *http.Request, body []byte) {
	ss, ok := s.auth.SessionFromRequest(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "please log in")
		return
	}
	var req struct {
		R string `json:"r"`
		S int    `json:"s"`
	}
	if err := json.Unmarshal(body, &req); err != nil || !convReadingOK(req.R) || req.S < 0 || req.S > utf8.RuneCountInString(req.R) {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "not a reading")
		return
	}
	if !s.convAllow(ss.ID, time.Now()) {
		writeJSONError(w, http.StatusTooManyRequests, "too_many", "too many conversions")
		return
	}
	d, loading := s.convDict()
	if d == nil {
		if loading {
			writeJSONError(w, http.StatusServiceUnavailable, "loading", "the dictionary is being read")
		} else {
			writeJSONError(w, http.StatusConflict, "no_dict", "no Japanese conversion dictionary")
		}
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	res := d.ConvertAt(req.R, req.S)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "c": res.Candidates, "s": res.End, "rest": res.Rest})
}
