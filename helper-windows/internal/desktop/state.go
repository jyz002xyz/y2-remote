// Package desktop follows which desktop receives input (docs/HELPER-WINDOWS.md section 1, "Switching between the
// desktops"). The secure helper polls the input desktop and reports with CONTROL desktop whether the secure desktop
// (Winlogon: lock screen, sign-in screen, UAC prompt, Ctrl+Alt+Del screen) is the input desktop.
//
// State and the name classification are portable and tested on every operating system; polling and thread switching
// are in desktop_windows.go.
package desktop

import (
	"strings"
	"sync"
)

// SecureName is the name of the secure desktop in winsta0.
const SecureName = "Winlogon"

// IsSecure reports whether a desktop name (GetUserObjectInformation UOI_NAME) is the secure desktop. Names are
// compared case-insensitively, as the object manager does.
func IsSecure(name string) bool { return strings.EqualFold(name, SecureName) }

// Classify turns one poll result into "the secure desktop is the input desktop". For the secure helper (SYSTEM),
// OpenInputDesktop always succeeds; an error means the input desktop could not be read (for example during a switch),
// and the previous value is kept (ok false).
func Classify(name string, err error) (secure, ok bool) {
	if err != nil || name == "" {
		return false, false
	}
	return IsSecure(name), true
}

// State is the latest known value, with subscribers that are told about changes.
type State struct {
	mu     sync.Mutex
	known  bool
	secure bool
	subs   map[chan bool]struct{}
}

// Set records a new value and tells the subscribers if it changed. It returns whether it changed.
func (s *State) Set(secure bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known && s.secure == secure {
		return false
	}
	s.known, s.secure = true, secure
	for ch := range s.subs {
		// keep only the newest value in the one-slot channel
		select {
		case <-ch:
		default:
		}
		ch <- secure
	}
	return true
}

// Get returns the current value and whether it is known.
func (s *State) Get() (secure, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secure, s.known
}

// Subscribe returns a channel that receives the value after every change (only the newest one is kept), and a
// function that ends the subscription.
func (s *State) Subscribe() (<-chan bool, func()) {
	ch := make(chan bool, 1)
	s.mu.Lock()
	if s.subs == nil {
		s.subs = map[chan bool]struct{}{}
	}
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}
