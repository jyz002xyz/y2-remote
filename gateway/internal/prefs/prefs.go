// Package prefs keeps how a person wants touch gestures to work ("Gestures" in the HUD's Settings tab, added
// 2026-12-26): per passkey, and per operating system of the host, so that every browser that logs in with the same
// passkey works the same way.
//
// Everything kept is chosen from fixed lists (Choices): a page cannot store free text here, and what a gesture does is
// always one of the actions the page has anyway. A choice equal to the default is not kept, so that a later default
// reaches everyone who did not choose something else.
package prefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
)

const (
	version  = 1
	maxBytes = 1 << 20 // a file larger than this was not written here

	// Saves of one passkey: the page saves a moment after each change
	saveRate  = 0.5 // a second
	saveBurst = 20
)

// ErrBusy is returned by Save when one passkey saves too often.
var ErrBusy = errors.New("too many saves")

// ErrPlatform is returned by Save for an unknown operating system.
var ErrPlatform = errors.New("unknown platform")

// Platforms are the operating systems of a host.
var Platforms = []string{"linux", "macos", "windows"}

var (
	actions = []string{"right", "middle", "prev_desktop", "next_desktop", "overview", "keyboard", "hud", "zoom_reset", "none"}
	speeds  = []string{"0.5", "0.75", "1", "1.5", "2", "3"}
)

// Choice is one setting: its default and the values it may have.
type Choice struct {
	Default string
	Values  []string
}

// Choices are the settings. web/touch.js has the same table (GESTURE_CHOICES; TestChoicesMatchTheClient compares them).
var Choices = map[string]Choice{
	"long_press":       {"right", []string{"right", "middle", "none"}},
	"tap3":             {"middle", actions},
	"swipe_left":       {"prev_desktop", actions},
	"swipe_right":      {"next_desktop", actions},
	"swipe_up":         {"overview", actions},
	"swipe_down":       {"none", actions},
	"scroll_direction": {"host", []string{"host", "reversed"}},
	// The speeds depend on the size of the device: one for windows narrower than 600 px, one for wider ones
	"pointer_narrow": {"1", speeds},
	"pointer_wide":   {"1", speeds},
	"scroll_narrow":  {"1", speeds},
	"scroll_wide":    {"1", speeds},
}

// Prefs are the settings that differ from the defaults.
type Prefs map[string]string

// Clean returns p without unknown settings, values that are not in the lists, and defaults.
func Clean(p Prefs) Prefs {
	out := Prefs{}
	for k, v := range p {
		if c, ok := Choices[k]; ok && v != c.Default && slices.Contains(c.Values, v) {
			out[k] = v
		}
	}
	return out
}

type file struct {
	Version  int                         `json:"version"`
	Passkeys map[string]map[string]Prefs `json:"passkeys"` // credential ID (base64url) -> platform -> settings
}

// Store is the file <dir>/<RP ID>.json (0600, in a 0700 directory).
type Store struct {
	dir, path string

	mu      sync.Mutex
	data    map[string]map[string]Prefs
	buckets map[string]*ratelimit.Bucket
}

// Open reads the settings of the passkeys in known and forgets those of any other passkey. A file that cannot be
// understood counts as empty (the defaults); one that is not safe to use (a link, another owner) is an error.
// rpID is a valid RP ID (auth.OpenStore has checked it).
func Open(dir, rpID string, known []string, log *slog.Logger) (*Store, error) {
	s := &Store{dir: dir, path: filepath.Join(dir, rpID+".json"), data: map[string]map[string]Prefs{}, buckets: map[string]*ratelimit.Bucket{}}
	if err := fsutil.EnsurePrivateDir(dir); err != nil {
		return nil, fmt.Errorf("gesture settings: %w", err)
	}
	err := fsutil.CheckPrivateFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gesture settings: %w", err)
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, fmt.Errorf("gesture settings: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("gesture settings: %w", err)
	}
	var d file
	if len(b) > maxBytes || json.Unmarshal(b, &d) != nil || d.Version != version {
		log.Warn("the gesture settings cannot be read; using the defaults", "path", s.path)
		return s, nil
	}
	for id, byOS := range d.Passkeys {
		if !slices.Contains(known, id) {
			continue
		}
		for _, p := range Platforms {
			s.setLocked(id, p, Clean(byOS[p]))
		}
	}
	return s, nil
}

// setLocked replaces the settings of one passkey and platform; empty ones are left out.
func (s *Store) setLocked(id, platform string, p Prefs) {
	if len(p) > 0 {
		if s.data[id] == nil {
			s.data[id] = map[string]Prefs{}
		}
		s.data[id][platform] = p
		return
	}
	delete(s.data[id], platform)
	if len(s.data[id]) == 0 {
		delete(s.data, id)
	}
}

func (s *Store) writeLocked() error {
	b, err := json.MarshalIndent(file{Version: version, Passkeys: s.data}, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.EnsurePrivateDir(s.dir); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(s.path, append(bytes.TrimSpace(b), '\n'))
}

// Get returns the settings of a passkey by platform (a copy; never nil).
func (s *Store) Get(id string) map[string]Prefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Prefs{}
	for platform, p := range s.data[id] {
		out[platform] = maps.Clone(p)
	}
	return out
}

// Save replaces the settings of a passkey for one platform. It returns what was kept (Clean) and the names of the
// settings that changed, sorted; without a change nothing is written.
func (s *Store) Save(id, platform string, p Prefs) (kept Prefs, changed []string, err error) {
	if !slices.Contains(Platforms, platform) {
		return nil, nil, ErrPlatform
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.buckets[id]
	if b == nil {
		b = ratelimit.New(saveRate, saveBurst)
		s.buckets[id] = b
	}
	if !b.Allow() {
		return nil, nil, ErrBusy
	}
	old := s.data[id][platform]
	kept = Clean(p)
	for k := range Choices {
		if old[k] != kept[k] {
			changed = append(changed, k)
		}
	}
	if len(changed) == 0 {
		return kept, nil, nil
	}
	slices.Sort(changed)
	s.setLocked(id, platform, maps.Clone(kept))
	if err := s.writeLocked(); err != nil {
		s.setLocked(id, platform, old)
		return nil, nil, fmt.Errorf("gesture settings: %w", err)
	}
	return kept, changed, nil
}

// Forget removes everything of a passkey (it was deleted).
func (s *Store) Forget(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.buckets, id)
	if _, ok := s.data[id]; !ok {
		return nil
	}
	delete(s.data, id) // if writing fails, Open forgets it at the next start
	if err := s.writeLocked(); err != nil {
		return fmt.Errorf("gesture settings: %w", err)
	}
	return nil
}
