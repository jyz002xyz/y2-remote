package foreground

import "sync"

// Target decides whether input belongs to an elevated program's window (decision D25): the secure helper injects
// into the normal desktop only then, and the gateway sends input to it meanwhile. A window counts when it is in front
// (keys go there) or under the mouse cursor (a click goes there, and the click is what brings it to the front). While a
// mouse button or a modifier key is held the decision does not change, so that a press and its release go through the
// same helper: a drag across windows is not cut, and Alt held for Alt+Tab is not released when the task switcher (an
// ordinary window) comes to the front.
type Target struct {
	mu   sync.Mutex
	last bool
}

// Update takes what was seen (each with whether it could be told) and returns the decision.
func (t *Target) Update(front, frontKnown, under, underKnown, held bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case front && frontKnown:
		t.last = true
	case held:
		// keep the last decision
	default:
		t.last = under && underKnown
	}
	return t.last
}
