package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// lockedBuffer は複数のゴルーチンから書かれるログを集める。
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func dialWS(t *testing.T, url string, c *http.Cookie) *websocket.Conn {
	t.Helper()
	h := http.Header{}
	h.Set("Origin", "http://localhost:8443")
	h.Set("Cookie", c.String())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, strings.Replace(url, "http://", "ws://", 1)+"/ws", &websocket.DialOptions{HTTPHeader: h, Host: "localhost:8443"})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

// 終了処理（TERM）は、接続中のセッションを閉じ終える（統計・ピアの終了・切断の記録）まで待ってから戻り、
// 以後の新しい接続は受け付けない
func TestShutdownClosesSessionsFirst(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, nil))
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	ws := dialWS(t, srv.URL, c)
	defer ws.CloseNow()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		cur := s.cur
		s.mu.Unlock()
		if cur != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("セッションが登録されません")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// クライアントには停止の通知が届く
	got := make(chan signalMsg, 1)
	go func() {
		var m signalMsg
		if err := wsjson.Read(context.Background(), ws, &m); err == nil {
			got <- m
		}
	}()

	s.shutdown(srv.Config)

	out := logs.String()
	if !strings.Contains(out, "クライアント切断") {
		t.Fatalf("shutdown が戻った時点でセッションが閉じていません:\n%s", out)
	}
	if strings.Index(out, "クライアント切断") > strings.Index(out, "セッションを閉じました") {
		t.Fatalf("セッションを閉じ終える前に終了処理が進みました:\n%s", out)
	}
	select {
	case m := <-got:
		if m.Code != "shutdown" {
			t.Fatalf("停止の通知ではありません: %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("停止の通知が届きません")
	}
	s.mu.Lock()
	cur, closing := s.cur, s.closing
	s.mu.Unlock()
	if cur != nil || !closing {
		t.Fatalf("cur=%v closing=%v", cur, closing)
	}

	// 終了処理中に届いた接続は、セッションとして登録せずに閉じる
	srv2 := httptest.NewServer(s.Handler())
	defer srv2.Close()
	ws2 := dialWS(t, srv2.URL, c)
	defer ws2.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := ws2.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("終了処理中の接続が閉じられません: %v", err)
	}
	s.mu.Lock()
	cur = s.cur
	s.mu.Unlock()
	if cur != nil {
		t.Fatal("終了処理中の接続がセッションとして登録されました")
	}
}
