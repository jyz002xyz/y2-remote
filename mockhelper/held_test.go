package main

import "testing"

func TestHeldStateReleaseAll(t *testing.T) {
	h := newHeldState()
	h.key("ShiftLeft", true)
	h.key("KeyA", true)
	h.key("KeyA", false)
	h.key("KeyB", true)
	h.button(1 | 4)
	if got := h.releaseAll(); got != "keys=[KeyB,ShiftLeft] buttons=[left,middle]" {
		t.Fatalf("released: %s", got)
	}
	if got := h.releaseAll(); got != "keys=[] buttons=[]" {
		t.Fatalf("second call should be empty: %s", got)
	}
}
