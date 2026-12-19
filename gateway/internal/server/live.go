package server

import (
	"encoding/json"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"net/http"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// 設定の変更（docs/SETTINGS.md）のうち、server の側の部品。
// 即時に反映する設定（Live）と、確定待ちの間にクライアントが確定・取り消しをする API（/api/settings/*）。

// ClientDefaults は端末ごとの設定の既定値。端末で変えていない項目に使う（/api/session の client_defaults）。
type ClientDefaults struct {
	LowLatency  bool   `json:"low_latency"`
	CursorLocal bool   `json:"cursor_local"`
	HUDDetails  bool   `json:"hud_details"`
	TextMethod  string `json:"text_method"`
}

// DefaultClientDefaults は、端末ごとの設定のもともとの既定値。
var DefaultClientDefaults = ClientDefaults{LowLatency: true, CursorLocal: true, HUDDetails: false, TextMethod: ipc.TextMethodIBus}

// Live は、再起動せずに反映する設定。新しい接続から効く。
type Live struct {
	IdleTimeout, IdleWarn time.Duration
	HostLayout            string
	Client                ClientDefaults
}

// Info は status に使う今の状態。
type Info struct {
	URLs    []string // 開ける URL（許可 Origin）
	Listen  string   // 実際に待ち受けているアドレス
	ICE     string   // ICE のアドレス
	Clients int      // 接続中の画面共有のクライアント
	Helper  bool     // ヘルパーと接続しているか
}

// SettingsHooks は、確定待ちの状態とクライアントからの確定・取り消し（gateway/internal/settings の Manager をつなぐ）。
type SettingsHooks interface {
	TrialDeadline() (time.Time, bool)
	Confirm(by string) error
	// RevertAndRestart は取り消して元の設定に戻し、少し後に再起動する（HTTP の応答を返せるように）
	RevertAndRestart(by string) error
}

// ApplyLive は即時の設定を反映する（新しい接続から）。
func (s *Server) ApplyLive(l Live) {
	if l.HostLayout == "" || !validHostLayouts[l.HostLayout] {
		l.HostLayout = DefaultHostLayout
	}
	if l.Client.TextMethod == "" {
		l.Client.TextMethod = ipc.TextMethodIBus
	}
	s.live.Store(&l)
}

func (s *Server) liveNow() Live {
	if l := s.live.Load(); l != nil {
		return *l
	}
	// New を通らずに作った Server（試験）は、Config の値を使う
	l := Live{IdleTimeout: s.cfg.IdleTimeout, IdleWarn: s.cfg.IdleWarn, HostLayout: s.cfg.HostLayout, Client: DefaultClientDefaults}
	if l.HostLayout == "" {
		l.HostLayout = DefaultHostLayout
	}
	return l
}

// Info は今の状態を返す。
func (s *Server) Info() Info {
	s.mu.Lock()
	clients := s.clients
	s.mu.Unlock()
	i := Info{URLs: s.plan.Origins, Listen: s.cfg.Listen, Clients: clients}
	if s.engine != nil {
		i.ICE = s.engine.Addr()
	}
	if s.link != nil {
		i.Helper = s.link.Status().Connected
	}
	return i
}

// sessionExtra は、ログインしたクライアントへの /api/session に足すもの。確定待ちは管理者にだけ知らせる。
func (s *Server) sessionExtra(admin bool) map[string]any {
	l := s.liveNow()
	res := map[string]any{"host_layout": l.HostLayout, "client_defaults": l.Client}
	if admin && s.cfg.Settings != nil {
		if d, ok := s.cfg.Settings.TrialDeadline(); ok {
			res["settings_trial"] = map[string]any{
				"deadline":     d.UTC().Format(time.RFC3339),
				"remaining_ms": max(time.Until(d).Milliseconds(), 0),
			}
		}
	}
	return res
}

// handleSettings は確定待ちの確定・取り消し（POST /api/settings/confirm・revert）。管理者のパスキーでのログインと、
// Origin の完全一致と JSON が要る。
func (s *Server) handleSettings(revert bool) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, r *http.Request, _ []byte) {
		ss, ok := s.auth.SessionFromRequest(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "ログインしてください")
			return
		}
		if !ss.Admin {
			writeJSONError(w, http.StatusForbidden, "admin_required", "管理者のパスキーでログインした端末だけが、設定の変更を確定・取り消しできます")
			return
		}
		if s.cfg.Settings == nil {
			writeJSONError(w, http.StatusConflict, "no_trial", "確定待ちの変更はありません")
			return
		}
		var err error
		if revert {
			err = s.cfg.Settings.RevertAndRestart("client")
		} else {
			err = s.cfg.Settings.Confirm("client")
		}
		if err != nil {
			writeJSONError(w, http.StatusConflict, "no_trial", err.Error())
			return
		}
		s.log.Info("クライアントが設定の変更を"+map[bool]string{false: "確定", true: "取り消"}[revert]+"しました", "session", audit.Ref(ss.ID))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}
}

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}
