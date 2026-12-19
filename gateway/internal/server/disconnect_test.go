package server

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func newTestSession() *session {
	ctx, cancel := context.WithCancel(context.Background())
	return &session{sid: "secret-session-id", ctx: ctx, cancel: cancel, conn: "0a1b2c3d", remote: "100.64.0.2:1234",
		started: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), wsClose: -1}
}

// クライアントが知らせた理由は、ゲートウェイが検出した理由より優先する。どちらも記録に残る
func TestDisconnectRecordClientReasonWins(t *testing.T) {
	ss := newTestSession()
	ss.end("webrtc_closed")
	ss.end("replaced") // 最初の理由を残す
	ss.clientEvent("connect_retry")
	ss.clientEvent("page_hidden")
	ss.clientEvent("close_reconnect")
	ss.clientEvent("close_pagehide") // 最初の切断の理由を残す
	rec := ss.disconnectRecord(ss.started.Add(95*time.Second + 250*time.Millisecond))
	want := map[string]any{"reason": "client:reconnect", "gateway_reason": "webrtc_closed", "connect_reason": "connect_retry",
		"last_client_event": "close_pagehide", "duration_s": 95.3, "conn": "0a1b2c3d", "started": "2026-12-15T12:00:00Z",
		"ended": "2026-12-15T12:01:35.25Z"}
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("%s = %v（期待 %v）", k, rec[k], v)
		}
	}
	if rec["session"] == "secret-session-id" || rec["session"] == "" {
		t.Errorf("セッション ID がそのまま、または空です: %v", rec["session"])
	}
	if _, ok := rec["ws_close_code"]; ok {
		t.Error("close フレームがないのに ws_close_code があります")
	}
}

// クライアントの理由がなければ、ゲートウェイが検出した理由。どちらもなければ unknown
func TestDisconnectRecordGatewayReason(t *testing.T) {
	ss := newTestSession()
	ss.clientEvent("page_hidden")
	ss.end("webrtc_failed")
	rec := ss.disconnectRecord(ss.started.Add(40 * time.Second))
	if rec["reason"] != "webrtc_failed" || rec["last_client_event"] != "page_hidden" || rec["last_client_event_ago_s"] == nil {
		t.Errorf("%v", rec)
	}
	if rec := newTestSession().disconnectRecord(time.Now()); rec["reason"] != "unknown" {
		t.Errorf("%v", rec)
	}
}

// WebSocket の終わり方の分類。close フレームの理由は、決まった close_* だけをクライアントの理由として扱う
func TestWSEndReason(t *testing.T) {
	ss := newTestSession()
	ss.wsEndReason(websocket.CloseError{Code: 4000, Reason: "close_reconnect"})
	rec := ss.disconnectRecord(time.Now())
	if rec["reason"] != "client:reconnect" || rec["gateway_reason"] != "ws_closed" || rec["ws_close_code"] != 4000 {
		t.Errorf("%v", rec)
	}

	ss = newTestSession()
	ss.wsEndReason(websocket.CloseError{Code: websocket.StatusGoingAway, Reason: "close_<script>"})
	rec = ss.disconnectRecord(time.Now())
	if rec["reason"] != "ws_closed" || rec["ws_close_code"] != 1001 {
		t.Errorf("%v", rec)
	}

	ss = newTestSession()
	ss.wsEndReason(io.EOF)
	if r := ss.disconnectRecord(time.Now())["reason"]; r != "ws_eof" {
		t.Errorf("%v", r)
	}

	// 先に理由を記録してから止めた場合は、その理由が残る
	ss = newTestSession()
	ss.end("replaced")
	ss.cancel()
	ss.wsEndReason(context.Canceled)
	if r := ss.disconnectRecord(time.Now())["reason"]; r != "replaced" {
		t.Errorf("%v", r)
	}
}
