package main

import (
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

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
	// 描き方 → 形（矢印）→ 状態
	if len(got) != 3 || got[0].(*ipc.Control).Mode != ipc.CursorModeClient {
		t.Fatalf("%v", got)
	}
	arrow := got[1].(*ipc.CursorShape)
	if arrow.DispW != 24.0/1280 {
		t.Fatalf("表示の大きさ %v", arrow.DispW)
	}
	got = nil
	m.injected(0.1, 0.1) // 同じ形：形は送らない
	m.injected(0.8, 0.1) // 右半分：I ビーム
	m.injected(0.2, 0.1) // 矢印に戻る：送った形
	var shapes, states int
	for _, v := range got {
		switch s := v.(type) {
		case *ipc.CursorShape:
			shapes++
		case *ipc.CursorState:
			states++
			if s.HostMoved {
				t.Fatal("注入による動きなのに host")
			}
		}
	}
	if shapes != 1 || states != 3 {
		t.Fatalf("形 %d、状態 %d", shapes, states)
	}
	got = nil
	m.hostMove(time.Second)
	if s := got[len(got)-1].(*ipc.CursorState); !s.HostMoved {
		t.Fatal("ホスト側の動きなのに host でない")
	}
	got = nil
	if m.setMode(ipc.CursorModeEmbedded) != ipc.CursorModeEmbedded {
		t.Fatal("切り替わりません")
	}
	if s := got[len(got)-1].(*ipc.CursorState); s.Visible {
		t.Fatal("embedded では描かない状態を送るはず")
	}
	got = nil
	m.injected(0.3, 0.3)
	if len(got) != 0 {
		t.Fatal("embedded では状態を送らないはず")
	}
	if m.setMode("software") != ipc.CursorModeEmbedded {
		t.Fatal("知らない描き方で変わった")
	}
	m.setMode(ipc.CursorModeClient)
	m.setSize(1920, 1080)
	got = nil
	m.injected(0.3, 0.3)
	if s, ok := got[0].(*ipc.CursorShape); !ok || s.ID == arrow.ID || s.DispW != 24.0/1920 {
		t.Fatalf("大きさが変わったら別の ID の形を送るはず: %v", got)
	}
}
