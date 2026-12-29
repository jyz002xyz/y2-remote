package main

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// A pretended host-side move comes one interval after input: not before, and without waiting for another interval.
func TestHostMoveWaitsAfterInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const every = 3 * time.Second
		moved := make(chan time.Time, 9)
		m := newMockCursor(func(msg ipc.Message) error {
			if s, ok := msg.(*ipc.CursorState); ok && s.HostMoved {
				moved <- time.Now()
			}
			return nil
		}, []string{ipc.CursorModeClient}, 1280, 720)
		stop := make(chan struct{})
		defer close(stop)
		start := time.Now()
		go m.runHostMoves(stop, every)
		time.Sleep(2900 * time.Millisecond) // just before the first move
		m.injected(0.1, 0.1)
		for i, want := range []time.Duration{2900*time.Millisecond + every, 2900*time.Millisecond + 2*every} {
			if got := (<-moved).Sub(start); got != want {
				t.Fatalf("host-side move %d after %v, want %v", i+1, got, want)
			}
		}
	})
}

func TestMockCursor(t *testing.T) {
	var got []ipc.Message
	send := func(m ipc.Message) error {
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: %v", m.Type(), err)
		}
		got = append(got, m)
		return nil
	}
	m := newMockCursor(send, []string{ipc.CursorModeClient, ipc.CursorModeEmbedded}, 1280, 720)
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	// mode -> shape (arrow) -> state
	if len(got) != 3 || got[0].(*ipc.Control).Mode != ipc.CursorModeClient {
		t.Fatalf("%v", got)
	}
	arrow := got[1].(*ipc.CursorShape)
	if arrow.DispW != 24.0/1280 {
		t.Fatalf("display size %v", arrow.DispW)
	}
	got = nil
	m.injected(0.1, 0.1) // same shape: the shape is not sent
	m.injected(0.8, 0.1) // right half: I-beam
	m.injected(0.2, 0.1) // back to the arrow: already sent
	var shapes, states int
	for _, v := range got {
		switch s := v.(type) {
		case *ipc.CursorShape:
			shapes++
		case *ipc.CursorState:
			states++
			if s.HostMoved {
				t.Fatal("injected move marked as host")
			}
		}
	}
	if shapes != 1 || states != 3 {
		t.Fatalf("shapes %d, states %d", shapes, states)
	}
	got = nil
	m.hostMove(time.Second)
	if s := got[len(got)-1].(*ipc.CursorState); !s.HostMoved {
		t.Fatal("host-side move not marked as host")
	}
	got = nil
	if m.setMode(ipc.CursorModeEmbedded) != ipc.CursorModeEmbedded {
		t.Fatal("mode did not switch")
	}
	if s := got[len(got)-1].(*ipc.CursorState); s.Visible {
		t.Fatal("embedded mode should send a not-drawn state")
	}
	got = nil
	m.injected(0.3, 0.3)
	if len(got) != 0 {
		t.Fatal("embedded mode should not send state")
	}
	if m.setMode("software") != ipc.CursorModeEmbedded {
		t.Fatal("mode changed on an unknown mode")
	}
	m.setMode(ipc.CursorModeClient)
	m.setSize(1920, 1080)
	got = nil
	m.injected(0.3, 0.3)
	if s, ok := got[0].(*ipc.CursorShape); !ok || s.ID == arrow.ID || s.DispW != 24.0/1920 {
		t.Fatalf("a size change should send a shape with a different ID: %v", got)
	}
}
