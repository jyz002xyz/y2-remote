package foreground

import "testing"

func TestTarget(t *testing.T) {
	type seen struct{ front, frontKnown, under, underKnown, button bool }
	steps := []struct {
		name string
		seen seen
		want bool
	}{
		{"ordinary window in front, pointer over it", seen{false, true, false, true, false}, false},
		{"pointer moves over an elevated window behind", seen{false, true, true, true, false}, true},
		{"the click on it is held", seen{false, true, true, true, true}, true},
		{"the elevated window comes to the front", seen{true, true, true, true, false}, true},
		{"elevated window in front, pointer elsewhere", seen{true, true, false, true, false}, true},
		{"an ordinary window comes to the front", seen{false, true, false, true, false}, false},
		{"a drag starts on the ordinary window", seen{false, true, false, true, true}, false},
		{"the drag crosses an elevated window", seen{false, true, true, true, true}, false},
		{"the drag ends over it", seen{false, true, true, true, false}, true},
		{"nothing can be told", seen{false, false, false, false, false}, false},
		{"front unknown, under elevated", seen{true, false, true, true, false}, true},
		{"under unknown", seen{false, true, true, false, false}, false},
	}
	var tg Target
	for _, s := range steps {
		if got := tg.Update(s.seen.front, s.seen.frontKnown, s.seen.under, s.seen.underKnown, s.seen.button); got != s.want {
			t.Fatalf("%s: got %v, want %v", s.name, got, s.want)
		}
	}
}

// Alt+Tab from an elevated window: Alt goes down through the secure helper, the first Tab brings up the task switcher
// (an ordinary window) in front; the second Tab and Alt's release must go the same way (found by the end-to-end check:
// the switch to the ordinary side released Alt, the switch ended at the first Tab and the second Tab went to the
// window switched to).
func TestTargetKeepsElevatedWhileModifierHeld(t *testing.T) {
	var tg Target
	tg.Update(true, true, false, true, false) // an elevated window in front
	if !tg.Update(false, true, false, true, true) {
		t.Fatal("the task switcher in front with Alt held moved the input away")
	}
	if tg.Update(false, true, false, true, false) {
		t.Fatal("the decision did not follow the front after Alt was released")
	}
}

func TestTargetKeepsElevatedDuringPress(t *testing.T) {
	var tg Target
	tg.Update(false, true, true, true, false) // hovering an elevated window
	// pressed there and dragged out over an ordinary window: the release still goes through the same helper
	if !tg.Update(false, true, false, true, true) {
		t.Fatal("the decision changed while the button was held")
	}
	if tg.Update(false, true, false, true, false) {
		t.Fatal("the decision did not follow the pointer after the release")
	}
}
