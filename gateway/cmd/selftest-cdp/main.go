// selftest-cdp はヘッドレス Chrome を DevTools Protocol で操作し、
// 仮想認証器（WebAuthn.addVirtualAuthenticator）を使って
// 「登録 → ログアウト → ログイン → 映像受信 → 入力往復 → release_all」を自動確認する開発用ツール。
// scripts/selftest-chrome.sh から使う。ゲートウェイ本体には含まれない。
//
//	selftest-cdp -chrome <path> -url <url> [...]          ブラウザで確認する
//	selftest-cdp gencert -dir <dir> -name <名前> [...]      直接 TLS の確認用に自己署名証明書を作る
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "gencert" {
		os.Exit(genCert(os.Args[2:]))
	}
	chrome := flag.String("chrome", "", "Chrome/Chromium の実行ファイル")
	url := flag.String("url", "", "最初に開く URL（登録用 URL に #selftest を付けたもの）")
	touchURL := flag.String("touch-url", "", "続けて iPhone 相当のタッチ操作のエミュレーションで開く URL（#selftest-touch。空なら省略）")
	faults := flag.String("touch-faults", "", "タッチ操作を追加で試す、Safari で起こりうる挙動の注入（カンマ区切り："+faultNames()+"）")
	timeout := flag.Duration("timeout", 40*time.Second, "全体の制限時間")
	linger := flag.Duration("linger", 0, "確認の完了後、接続を保ったまま待つ時間（ゲートウェイの終了処理を確かめるため）")
	videoOnly := flag.Bool("video-only", false, "登録・ログイン・映像の受信だけを確かめる（入力は一切送らない。実際のデスクトップにつないだ helper-linux 用。URL には #selftest&video を使う）")
	wantVideo := flag.String("want-video-info", "", "-video-only のとき、画面隅の映像情報がこの正規表現に合うことも確かめる（例 '^1536×960@30 (vah264lpenc|x264enc)$'）")
	cursorToggle := flag.Bool("cursor-toggle", false, "-video-only のとき、「ホストのカーソルを手元で描く」を切って入れ直し、接続を切らずに描き方が往復することも確かめる（入力は送らない）")
	imeFlag := flag.Bool("ime", false, "日本語入力（入力欄の位置・変換中の文字・知らせ）も確かめる（モックヘルパーは -ime-reverted で起動する。-text-methods ibus,clipboard と使う）")
	flag.BoolVar(&idleNoInput, "idle-no-input", false, "-idle のとき、予告の間の操作（マウスの移動）を省き、入力を一切送らない（実際の helper-linux 用）")
	idleFlag := flag.Bool("idle", false, "無操作の切断を確かめる（-video-only と使う。ゲートウェイは -idle-timeout を短くして起動する）")
	textMethods := flag.String("text-methods", "", "確定文字列の入れ方の切り替えも確かめる。ヘルパー（モック）が知らせる一覧（ibus,clipboard か clipboard。空なら確かめない）")
	flag.StringVar(&settingsCmd, "settings-cmd", "", "設定の変更も確かめる：映像の確認の後に実行するコマンド（sh -c。y2-remotectl で待ち受けのポートを変える）")
	flag.StringVar(&settingsURL, "settings-url", "", "-settings-cmd の後に開く、新しいポートのログイン画面の URL（/enroll#selftest&video。トークンなしならログインだけをする。/ とハッシュだけ違う URL ではページが読み直されないため /enroll を使う）")
	flag.StringVar(&settingsWantDefaults, "settings-want-defaults", "lowlat=0 cursor=1 hud=1", "-settings-cmd のとき、新しいポートで使うはずの端末の既定値（SELFTEST client_defaults の行）")
	flag.Var(&chromeArgs, "chrome-arg", "Chrome に追加で渡す引数（複数指定可。直接 TLS の確認での名前解決と証明書の扱いなど）")
	flag.Parse()
	if *chrome == "" || *url == "" {
		fmt.Fprintln(os.Stderr, "使い方: selftest-cdp -chrome <path> -url <url>")
		os.Exit(2)
	}
	var fs []string
	if *faults != "" {
		fs = strings.Split(*faults, ",")
		for _, f := range fs {
			if _, ok := faultScripts[f]; !ok {
				fmt.Fprintln(os.Stderr, "未知の注入:", f)
				os.Exit(2)
			}
		}
	}
	if *videoOnly {
		if *touchURL != "" || len(fs) > 0 {
			fmt.Fprintln(os.Stderr, "-video-only では -touch-url と -touch-faults は使えません")
			os.Exit(2)
		}
		checks = videoChecks
		if *wantVideo != "" {
			re, err := regexp.Compile(*wantVideo)
			if err != nil {
				fmt.Fprintln(os.Stderr, "-want-video-info:", err)
				os.Exit(2)
			}
			checks = append(checks, check{"映像情報（解像度・fps・エンコーダ）", regexp.MustCompile(`^SELFTEST video_info ` + strings.TrimPrefix(re.String(), "^"))})
		}
		if *cursorToggle {
			checks = append(checks, check{"[カーソル] 描き方（client、切り替え可）を受け取った",
				regexp.MustCompile(`^SELFTEST cursor_mode client modes=client,embedded want=client$`)})
			afterVideo = cursorToggleChecks
		}
	}
	switch *textMethods {
	case "":
	case "ibus,clipboard":
		checks = append(checks, textMethodChecks...)
		// タッチ操作の確認は新しいページ（新しいセッション）なので、切り替えが IBus に戻っていること
		touchChannels = append(touchChannels, check{"[タッチ] 新しいセッションで確定文字列の入れ方が IBus に戻った",
			regexp.MustCompile(`^SELFTEST text_method ibus methods=ibus,clipboard button=enabled warning=hidden$`)})
	case "clipboard":
		checks = append(checks, check{"[入れ方] IBus が使えないヘルパーではボタンが無効で、クリップボード方式と警告だけを表示",
			regexp.MustCompile(`^SELFTEST text_method clipboard methods=clipboard button=disabled warning=visible$`)})
	default:
		fmt.Fprintln(os.Stderr, "-text-methods は ibus,clipboard か clipboard です")
		os.Exit(2)
	}
	if *imeFlag && (*videoOnly || *textMethods != "ibus,clipboard") {
		fmt.Fprintln(os.Stderr, "-ime は -text-methods ibus,clipboard と使い、-video-only とは使えません")
		os.Exit(2)
	}
	if *idleFlag && (!*videoOnly || *touchURL != "") {
		fmt.Fprintln(os.Stderr, "-idle は -video-only と使います")
		os.Exit(2)
	}
	if (settingsCmd == "") != (settingsURL == "") || (settingsCmd != "" && !*videoOnly) {
		fmt.Fprintln(os.Stderr, "-settings-cmd と -settings-url は組で、-video-only と使います")
		os.Exit(2)
	}
	checkIME, checkIdle = *imeFlag, *idleFlag
	if err := run(*chrome, *url, *touchURL, fs, *timeout, *linger); err != nil {
		fmt.Println("結果: 失敗:", err)
		os.Exit(1)
	}
	msg := "登録・ログイン・映像受信・入力往復・release_all"
	if *videoOnly {
		msg = "登録・ログイン・映像受信（入力は送っていない）"
		if checkIdle {
			msg = "登録・ログイン・映像受信・無操作の予告と切断（入力はポインタの移動だけ）"
			if idleNoInput {
				msg = "登録・ログイン・映像受信・無操作の予告と切断（入力は送っていない）"
			}
		}
	}
	if checkIME {
		msg += "・日本語入力（入力欄の位置・変換中の文字・知らせ）"
	}
	if settingsCmd != "" {
		msg += "・設定の変更（新しいポートで登録し直さずにログイン、端末の既定値、確定待ちの帯から確定）"
	}
	if *touchURL != "" {
		msg += "・タッチ操作（タップとドラッグ）の往復"
		if len(fs) > 0 {
			msg += "（注入: " + strings.Join(fs, ", ") + " でも）"
		}
	}
	fmt.Printf("結果: 成功（%sを確認）\n", msg)
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, " ") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

var chromeArgs multiFlag

// checkIME・checkIdle は -ime・-idle（2026-12-19 追加）
var checkIME, checkIdle, idleNoInput bool

type check struct {
	name string
	re   *regexp.Regexp
}

// forbidden は、現れたら失敗とする行（すべての段階で確かめる）
// allowShiftUp は、鍵入力の欄の確認の間だけ true にする（欄は Shift の押下を送ってから解放するため、
// ShiftLeft の解放が届くのは正しい）
var allowShiftUp bool

var forbidden = []check{
	// iOS の日本語キーボードで、変換中の押下（送らない）の解放だけが変換の終了後に届く場合（2026-12-14 の実機確認）。
	// クライアントは押下を送ったキーにだけ解放を送るので、モックに届いてはならない
	{"押下を送っていない ShiftLeft の解放がモックに届いた", regexp.MustCompile(`^SELFTEST echo KEY ShiftLeft up`)},
}

// afterVideo は、checks を確かめた後に、ページで __y2SelftestCursorToggle を呼んで確かめる項目（-cursor-toggle）
var afterVideo []check

var cursorToggleChecks = []check{
	{"[カーソル] 設定を切ると embedded を求めた", regexp.MustCompile(`^SELFTEST cursor request embedded$`)},
	{"[カーソル] ヘルパーが embedded に切り替えた", regexp.MustCompile(`^SELFTEST cursor_mode embedded modes=client,embedded want=embedded$`)},
	{"[カーソル] 入れ直すと client を求めた", regexp.MustCompile(`^SELFTEST cursor request client$`)},
	{"[カーソル] 同じ接続のまま client に戻った", regexp.MustCompile(`^SELFTEST cursor toggle ok same_connection=true$`)},
}

// videoChecks は -video-only の成功条件。入力の往復は含めない（入力を送らないため）
var videoChecks = []check{
	{"パスキー登録（管理者）", regexp.MustCompile(`^SELFTEST registered admin=true`)},
	{"ログアウト", regexp.MustCompile(`^SELFTEST logged out authenticated=false`)},
	{"パスキーでログイン", regexp.MustCompile(`^SELFTEST login ok admin=true`)},
	{"WebRTC 接続", regexp.MustCompile(`^SELFTEST state=connected`)},
	{"映像受信（H.264）", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*codec=video/H264`)},
}

// 成功条件（コンソールに出る SELFTEST 行）
var checks = []check{
	{"パスキー登録（管理者）", regexp.MustCompile(`^SELFTEST registered admin=true`)},
	{"ログアウト", regexp.MustCompile(`^SELFTEST logged out authenticated=false`)},
	{"パスキーでログイン", regexp.MustCompile(`^SELFTEST login ok admin=true`)},
	{"WebRTC 接続", regexp.MustCompile(`^SELFTEST state=connected`)},
	{"低遅延の再生（既定は入：playout-delay を合意し、jitterBufferTarget は 0）", regexp.MustCompile(`^SELFTEST play lowlat=1 playout=1 jbt=0$`)},
	{"映像受信（H.264）", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*codec=video/H264`)},
	{"入力往復（KEY）", regexp.MustCompile(`^SELFTEST echo KEY KeyA down mods=\[shift\]`)},
	{"入力往復（BUTTON）", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.250 y=0\.750 buttons=\[left\]`)},
	{"入力往復（TEXT）", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語テキスト"`)},
	{"release_all（押下中の KeyB を解放）", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL keys=\[KeyB\] buttons=\[\]`)},
	// ホストのカーソル（段階 2：ゲートウェイの中継。モックは cursor_metadata を宣言し、client で始める。2026-12-15 追加）
	{"[カーソル] cursor チャネルが開いた", regexp.MustCompile(`^SELFTEST channel open cursor$`)},
	{"[カーソル] 描き方（cursor_mode client、切り替え可）を受け取った", regexp.MustCompile(`^SELFTEST cursor_mode client modes=client,embedded want=client$`)},
	{"[カーソル] 形（24×24、ホットスポット 2,2 の矢印）を control で受け取った", regexp.MustCompile(`^SELFTEST cursor_shape id=[1-9][0-9]* size=24x24 hot=2,2 png=[1-9][0-9]*$`)},
	{"[カーソル] 状態を cursor チャネルで受け取った", regexp.MustCompile(`^SELFTEST cursor_state first id=[1-9][0-9]* known=(true|false)$`)},
	{"[カーソル] ホスト側の動き（host）の状態を受け取り、その形は届いていた", regexp.MustCompile(`^SELFTEST cursor_state host id=[1-9][0-9]* known=true$`)},
	{"[カーソル] 注入した位置の状態（host でない）を受け取った", regexp.MustCompile(`^SELFTEST cursor_state local id=[1-9][0-9]* x=0\.[0-9]{3} y=[01]\.[0-9]{3}$`)},
	// 段階 3：クライアントが描く（2026-12-15 追加）
	{"[カーソル] ホスト側の動きの位置に重ねて描いた（マウス）", regexp.MustCompile(`^SELFTEST cursor render overlay kind=mouse pos=host$`)},
	{"[カーソル] 手元のマウスの移動で、ホストの形を CSS の cursor にした", regexp.MustCompile(`^SELFTEST cursor render css kind=mouse size=[1-9][0-9]*x[1-9][0-9]*$`)},
	{"[カーソル] CSS の cursor が image-set で効いている", regexp.MustCompile(`^SELFTEST cursor css applied=true$`)},
	{"[カーソル] 重ねる要素が見えている", regexp.MustCompile(`^SELFTEST cursor overlay visible=true$`)},
	{"[カーソル] 設定を切ると embedded を求めた", regexp.MustCompile(`^SELFTEST cursor request embedded$`)},
	{"[カーソル] ヘルパーが embedded に切り替えた", regexp.MustCompile(`^SELFTEST cursor_mode embedded modes=client,embedded want=embedded$`)},
	{"[カーソル] embedded では手元で描かない", regexp.MustCompile(`^SELFTEST cursor off css=false overlay=false$`)},
	{"[カーソル] 設定を入れ直すと client を求めた", regexp.MustCompile(`^SELFTEST cursor request client$`)},
	{"[カーソル] 入れ直すと、同じ接続のまま手元で描く方式に戻った", regexp.MustCompile(`^SELFTEST cursor restored css=true same_connection=true$`)},
}

// 確定文字列の入れ方の切り替えの成功条件（-text-methods ibus,clipboard）。
// 既定は IBus 方式で警告なし → ボタンでクリップボード方式にすると警告を表示 → 確定文字列がクリップボード方式で届く
var textMethodChecks = []check{
	{"[入れ方] 既定は IBus 方式（ボタンは有効、警告なし）", regexp.MustCompile(`^SELFTEST text_method ibus methods=ibus,clipboard button=enabled warning=hidden$`)},
	{"[入れ方] 切り替え前の確定文字列は IBus 方式で届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語テキスト" method=ibus$`)},
	{"[入れ方] ボタンでクリップボード方式になり、警告を表示", regexp.MustCompile(`^SELFTEST text_method clipboard methods=ibus,clipboard button=enabled warning=visible$`)},
	{"[入れ方] 切り替え後の確定文字列はクリップボード方式で届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "切り替え後" method=clipboard$`)},
}

// タッチ操作の成功条件。準備（新しいページでチャネルが開き、その後に映像が来る）と、操作後の往復に分ける。
// 前のページの行で満たされないよう、チャネルが開いたことを先に確かめてから映像を待つ
var touchChannels = []check{
	{"[タッチ] input チャネルが開いた", regexp.MustCompile(`^SELFTEST channel open input`)},
	{"[タッチ] motion チャネルが開いた", regexp.MustCompile(`^SELFTEST channel open motion`)},
	{"[タッチ] 接続した時点で新しい画面（キーフレーム）を要求した", regexp.MustCompile(`^SELFTEST keyframe_request reason=connected$`)},
	{"[タッチ] ホストのスクロールの向き（scroll_pref）を受け取った", regexp.MustCompile(`^SELFTEST scroll_pref natural=true$`)},
	{"[理由] 接続を始めた理由（connect_initial）を知らせた", regexp.MustCompile(`^SELFTEST client_event connect_initial$`)},
}

var touchVideo = []check{
	{"[タッチ] 映像受信", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*size=1280x720`)},
}

var touchChecks = []check{
	{"[カーソル] タッチでは、手元で操作した位置にホストの形を重ねて描いた", regexp.MustCompile(`^SELFTEST cursor render overlay kind=touch pos=local$`)},
	{"[タッチ] タップの押下がモックに届きエコーが返った", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.500 buttons=\[left\]`)},
	{"[タッチ] タップの解放がモックに届きエコーが返った", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.500 buttons=\[\]`)},
	{"[タッチ] ドラッグ（スクロール操作）の移動がモックに届きエコーが返った", regexp.MustCompile(`^SELFTEST echo MOTION x=0\.500 y=0\.[0-46-9][0-9]{2}`)},
	{"[タッチ] ドラッグの押下がモックに届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.6[0-9]{2} buttons=\[left\]`)},
	// 離した位置（上端）での解放。途中で pointercancel になると、この位置の解放は届かない
	{"[タッチ] ドラッグの解放が離した位置でモックに届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.3[0-9]{2} buttons=\[\]`)},
}

// 文字入力の成功条件（タッチ操作のエミュレーション中に、入力欄へ直接文字を入れる）
var textChecks = []check{
	{"[文字] 英字（Input.insertText → beforeinput insertText）が TEXT で届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "abc"`)},
	{"[文字] 日本語の確定（Input.imeSetComposition → 確定）が TEXT で届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語"`)},
	{"[文字] code なしの Backspace が KEY Backspace で届いた", regexp.MustCompile(`^SELFTEST echo KEY Backspace down`)},
	{"[文字] code なしの Enter が KEY Enter で届いた", regexp.MustCompile(`^SELFTEST echo KEY Enter down`)},
	{"[文字] code 付きのキー（iOS の英字キーボード相当）の押下と解放が KEY で届いた", regexp.MustCompile(`^SELFTEST echo KEY KeyZ up`)},
	{"[文字] 変換の終了後に届いた、押下を送っていない ShiftLeft の解放は送らなかった", regexp.MustCompile(`^SELFTEST kbd keyup ShiftLeft（押下を送っていないため送らない）`)},
	{"[文字] Safari の順序の確定（insertFromComposition が compositionend の前）が 1 回だけ届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "かな"`)},
	{"[文字] Safari の順序の確定（insertFromComposition が compositionend の後）が 1 回だけ届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "カナ"`)},
}

// キー入力として送る欄（パスワード用。2026-12-15）の成功条件。"aB@:_" を入れて送信すると、ホストの日本語配列の
// キー入力（Shift を含む）として届き、TEXT では届かない。入力できない文字を含むと何も送らない
var keyFieldChecks = []check{
	{"[鍵入力] 英小文字が KEY で届いた（KeyA）", regexp.MustCompile(`^SELFTEST echo KEY KeyA up`)},
	{"[鍵入力] 英大文字が Shift 付きの KEY で届いた（KeyB）", regexp.MustCompile(`^SELFTEST echo KEY KeyB down mods=\[shift\]`)},
	{"[鍵入力] @ が日本語配列の位置（BracketLeft）で届いた（-host-layout jp を /api/session で受け取った）", regexp.MustCompile(`^SELFTEST echo KEY BracketLeft down mods=\[\] `)},
	{"[鍵入力] : が日本語配列の位置（Quote）で届いた", regexp.MustCompile(`^SELFTEST echo KEY Quote down mods=\[\] `)},
	{"[鍵入力] _ が日本語配列の位置（IntlRo + Shift）で届いた", regexp.MustCompile(`^SELFTEST echo KEY IntlRo down mods=\[shift\]`)},
	{"[鍵入力] Shift が解放された", regexp.MustCompile(`^SELFTEST echo KEY ShiftLeft up`)},
	{"[鍵入力] 最後に Enter が届いた", regexp.MustCompile(`^SELFTEST echo KEY Enter up`)},
	{"[鍵入力] 送信の結果は ok", regexp.MustCompile(`^SELFTEST keyfield ok`)},
}

var keyFieldInvalid = []check{
	{"[鍵入力] 入力できない文字を含むと送信しない（bad）", regexp.MustCompile(`^SELFTEST keyfield bad`)},
}

// safariComposition は、WebKit（Input Events Level 1）の確定時のイベント列を合成イベントで再現する。
// Chrome は確定時に insertFromComposition を出さないので、DevTools Protocol の IME 操作では確かめられない。
// before=true なら insertFromComposition を compositionend の前に、false なら後に出す（どちらでも二重送信しないこと）
func safariComposition(text string, before bool) string {
	return fmt.Sprintf(`(() => {
	  const s = document.getElementById('sink'), t = %q;
	  const ie = (type, inputType, data, isComposing) => s.dispatchEvent(new InputEvent(type, {inputType, data, isComposing, cancelable: type === 'beforeinput'}));
	  s.dispatchEvent(new CompositionEvent('compositionstart', {data: ''}));
	  ie('beforeinput', 'insertCompositionText', t, true);
	  ie('input', 'insertCompositionText', t, true);
	  const commit = () => { ie('beforeinput', 'deleteCompositionText', null, %[2]t); ie('beforeinput', 'insertFromComposition', t, %[2]t); ie('input', 'insertFromComposition', t, %[2]t); };
	  if (%[2]t) commit();
	  s.dispatchEvent(new CompositionEvent('compositionend', {data: t}));
	  if (!%[2]t) commit();
	  return 'ok';
	})()`, text, before)
}

// orphanKeyup は、iOS の日本語キーボードで見られた順序を合成イベントで再現する：
// 変換中に ShiftLeft の押下（isComposing=true。送らない）→ 確定 → 変換の終了後に ShiftLeft の解放（isComposing=false）
const orphanKeyup = `(() => {
  const s = document.getElementById('sink'), t = 'じしょ';
  const k = (type, isComposing) => s.dispatchEvent(new KeyboardEvent(type, {key: 'Shift', code: 'ShiftLeft', keyCode: isComposing ? 229 : 16, isComposing, bubbles: true, cancelable: true}));
  s.dispatchEvent(new CompositionEvent('compositionstart', {data: ''}));
  k('keydown', true);
  s.dispatchEvent(new CompositionEvent('compositionend', {data: t}));
  k('keyup', false);
  return 'ok';
})()`

// タッチ（タップ 2 + ドラッグ 2）、入力欄にフォーカスがないときの物理キーボード（2）と、文字入力（英字 1、日本語 1、
// Backspace 2、Enter 2、code 付きのキー 2、Safari の順序の確定 2、変換後の解放の再現での確定 1）、キーボードを閉じたとき
// （入力欄のフォーカスが外れる）の release_all（1）で input チャネルに送るメッセージの数。
// 二重送信（例：日本語の確定を compositionend と beforeinput の両方で送る）や、押下のない解放の送信があると、これより多くなる
const expectedInputs = 4 + 2 + 1 + 1 + 2 + 2 + 2 + 2 + 1 + 1

// 入力欄にフォーカスがないときの物理キーボード（iPad の Magic Keyboard など）の成功条件
var docKeyChecks = []check{
	{"[物理キー] フォーカスなしの KeyQ の押下が KEY で届いた", regexp.MustCompile(`^SELFTEST echo KEY KeyQ down`)},
	{"[物理キー] フォーカスなしの KeyQ の解放が KEY で届いた", regexp.MustCompile(`^SELFTEST echo KEY KeyQ up`)},
}

// iPhone（Safari）相当の UA と画面
const iPhoneUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"

// faultScripts は、実機の Safari で起こりうる（Chrome では起きない）挙動をページに注入するスクリプト。
// 注入しても入力が届くことを確かめ、ブラウザ間の差に対して入力処理が頑健であることを保証する。
var faultScripts = map[string]string{
	// setPointerCapture が例外を投げる（WebKit では、ポインタの状態によって NotFoundError などを投げうる）
	"capture-throws": `Element.prototype.setPointerCapture = function () { throw new DOMException('注入した例外', 'NotFoundError'); };`,
	// 調査用：入力欄へのフォーカスを無効にする（既定の試験には含めない）
	"no-focus": `HTMLElement.prototype.focus = function () {};`,
	// タッチの pointerdown で buttons が 0 になる（実装によって buttons の扱いが異なる）
	"buttons-zero": `(() => { const d = Object.getOwnPropertyDescriptor(MouseEvent.prototype, 'buttons');
	  Object.defineProperty(PointerEvent.prototype, 'buttons', { configurable: true,
	    get() { return this.pointerType === 'touch' && this.type !== 'pointermove' ? 0 : d.get.call(this); } }); })();`,
}

func faultNames() string {
	return "capture-throws, buttons-zero, no-focus"
}

func run(chromePath, url, touchURL string, faults []string, timeout, linger time.Duration) error {
	// Ctrl+C（SIGINT）・SIGTERM でも、Chrome を止めて一時プロファイルを消してから終わる
	sctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(sctx, timeout)
	defer cancel()
	return runChecks(ctx, chromePath, url, touchURL, faults, linger)
}

func runChecks(ctx context.Context, chromePath, url, touchURL string, faults []string, linger time.Duration) (err error) {

	args := []string{"--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--remote-debugging-port=0"}
	if os.Geteuid() == 0 {
		// root では Chrome がサンドボックスなしでないと起動しない（CI のコンテナなど）。試験の中だけで使う
		args = append(args, "--no-sandbox")
	}
	args = append(args, chromeArgs...)
	chrome, err := startChrome(ctx, chromePath, args)
	if err != nil {
		return err
	}
	defer chrome.stop() // Chrome のプロセスグループを止め、一時プロファイルを消す（profile.go）
	profile := chrome.profile

	port, err := waitPort(ctx, filepath.Join(profile, "DevToolsActivePort"))
	if err != nil {
		return err
	}
	wsURL, err := pageTarget(ctx, port)
	if err != nil {
		return err
	}
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("DevTools に接続できません: %w", err)
	}
	defer c.CloseNow()
	c.SetReadLimit(64 << 20)
	cdp := &client{c: c, pending: map[int]chan json.RawMessage{}}
	lines := make(chan string, 256)
	go cdp.readLoop(ctx, lines)

	steps := []struct {
		method string
		params any
	}{
		{"Runtime.enable", nil},
		{"Page.enable", nil},
		{"WebAuthn.enable", map[string]any{"enableUI": false}},
		{"WebAuthn.addVirtualAuthenticator", map[string]any{"options": map[string]any{
			"protocol": "ctap2", "ctap2Version": "ctap2_1", "transport": "internal",
			"hasResidentKey": true, "hasUserVerification": true, "isUserVerified": true,
			"automaticPresenceSimulation": true,
		}}},
		{"Page.navigate", map[string]any{"url": url}},
	}
	for _, s := range steps {
		if _, err := cdp.call(ctx, s.method, s.params); err != nil {
			return fmt.Errorf("%s: %w", s.method, err)
		}
	}

	if err := expect(ctx, lines, checks); err != nil {
		return err
	}
	if len(afterVideo) > 0 {
		if _, err := evaluate(ctx, cdp, `window.__y2SelftestCursorToggle(), 'started'`); err != nil {
			return err
		}
		if err := expect(ctx, lines, afterVideo); err != nil {
			return err
		}
	}
	if checkIME {
		if err := runIME(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkIdle {
		if err := runIdle(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if settingsCmd != "" {
		if err := runSettings(ctx, cdp, lines); err != nil {
			return err
		}
	}
	defer func() {
		if linger <= 0 || err != nil {
			return
		}
		// 確認の完了を知らせ、Chrome を接続したまま待つ（この間に呼び出し側がゲートウェイを止める）
		fmt.Println("SELFTEST-CDP 確認完了。接続を保ったまま待機します")
		end := time.After(linger)
		for {
			select {
			case <-end:
				return
			case l := <-lines:
				if strings.HasPrefix(l, "SELFTEST state=") || strings.Contains(l, "release_all") {
					fmt.Println("（待機中）" + l)
				}
			}
		}
	}()
	if touchURL == "" {
		return nil
	}
	if err := runTouch(ctx, cdp, lines, touchURL, ""); err != nil {
		return err
	}
	for i, f := range faults {
		u := strings.Replace(touchURL, "#", fmt.Sprintf("&fault%d#", i), 1)
		if !strings.Contains(touchURL, "?") {
			u = strings.Replace(touchURL, "#", fmt.Sprintf("?fault%d#", i), 1)
		}
		if err := runTouch(ctx, cdp, lines, u, f); err != nil {
			return fmt.Errorf("注入 %s: %w", f, err)
		}
	}
	return nil
}

// runTouch は iPhone 相当のタッチ環境をエミュレーションしてページを開き直し、
// 映像の中央をタップし、続けて縦にドラッグして、モックからのエコーを確かめる。
func runTouch(ctx context.Context, cdp *client, lines <-chan string, url, fault string) error {
	fmt.Println("--- タッチ操作のエミュレーション（iPhone 相当：390×844、DPR 3、タッチのみ）" + map[bool]string{true: "、注入: " + fault}[fault != ""])
	if fault != "" {
		r, err := cdp.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": faultScripts[fault]})
		if err != nil {
			return err
		}
		var v struct {
			Identifier string `json:"identifier"`
		}
		_ = json.Unmarshal(r, &v)
		defer cdp.call(ctx, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{"identifier": v.Identifier})
	}
	steps := []struct {
		method string
		params any
	}{
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}},
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5}},
		{"Emulation.setUserAgentOverride", map[string]any{"userAgent": iPhoneUA, "platform": "iPhone"}},
		{"Page.navigate", map[string]any{"url": url}},
	}
	for _, s := range steps {
		if _, err := cdp.call(ctx, s.method, s.params); err != nil {
			return fmt.Errorf("%s: %w", s.method, err)
		}
	}
	if err := expect(ctx, lines, touchChannels); err != nil {
		return err
	}
	// 再接続でページが再読み込みされないことを確かめるための目印（再読み込みされると消える）
	if _, err := evaluate(ctx, cdp, `window.__y2NoReload = true`); err != nil {
		return err
	}
	if err := expect(ctx, lines, touchVideo); err != nil {
		return err
	}
	// 実機と同じく、ページの環境がタッチになっていることを確かめる
	env, err := evaluate(ctx, cdp, `JSON.stringify({touch: navigator.maxTouchPoints, coarse: matchMedia('(pointer: coarse)').matches, ua: navigator.userAgent.includes('iPhone')})`)
	if err != nil {
		return err
	}
	fmt.Println("  ページの環境:", env)
	rectJSON, err := evaluate(ctx, cdp, `(() => { const v = document.getElementById('video'); const r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight);
	  return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2, h: v.videoHeight * s}); })()`)
	if err != nil {
		return err
	}
	var c struct{ X, Y, H float64 }
	if err := json.Unmarshal([]byte(rectJSON), &c); err != nil {
		return fmt.Errorf("映像の位置を取得できません: %s", rectJSON)
	}
	touch := func(typ string, pts ...[2]float64) error {
		tp := []map[string]any{}
		for _, p := range pts {
			tp = append(tp, map[string]any{"x": p[0], "y": p[1], "radiusX": 5, "radiusY": 5, "force": 1, "id": 1})
		}
		_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": tp})
		return err
	}
	// タップ（映像の中央）
	if err := touch("touchStart", [2]float64{c.X, c.Y}); err != nil {
		return err
	}
	time.Sleep(80 * time.Millisecond)
	if err := touch("touchEnd"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	// ドラッグ（スクロール操作）：中央から映像の高さの 3 割だけ上へ
	if err := touch("touchStart", [2]float64{c.X, c.Y + c.H*0.15}); err != nil {
		return err
	}
	for i := 1; i <= 12; i++ {
		time.Sleep(25 * time.Millisecond)
		if err := touch("touchMove", [2]float64{c.X, c.Y + c.H*0.15 - c.H*0.3*float64(i)/12}); err != nil {
			return err
		}
	}
	time.Sleep(250 * time.Millisecond)
	if err := touch("touchEnd"); err != nil {
		return err
	}
	if err := expect(ctx, lines, touchChecks); err != nil {
		return err
	}
	// 映像のタップでは入力欄にフォーカスしない（ソフトウェアキーボードを出さない。2026-12-15）
	if active, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`); err != nil {
		return err
	} else if active == "sink" {
		return errors.New("映像のタップで入力欄にフォーカスが移りました（キーボードが出てしまう）")
	}
	fmt.Println("  ✔ [キーボード] 映像のタップでは入力欄にフォーカスが移らない")
	// 入力欄にフォーカスがなくても、物理キーボードのキー（code 付き）は送る
	for _, typ := range []string{"keyDown", "keyUp"} {
		p := map[string]any{"type": typ, "key": "q", "code": "KeyQ", "windowsVirtualKeyCode": 81, "nativeVirtualKeyCode": 81}
		if typ == "keyDown" {
			p["text"], p["unmodifiedText"] = "q", "q"
		}
		if _, err := cdp.call(ctx, "Input.dispatchKeyEvent", p); err != nil {
			return err
		}
	}
	if err := expect(ctx, lines, docKeyChecks); err != nil {
		return err
	}
	// 「キーボード」のボタンで入力欄にフォーカスする
	if err := tapElement(ctx, cdp, "kbd-toggle"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[キーボード] ボタンでキーボードを出した", regexp.MustCompile(`^SELFTEST keyboard open$`)}}); err != nil {
		return err
	}
	if err := runText(ctx, cdp, lines); err != nil {
		return err
	}
	// もう一度押すと閉じる（入力欄からフォーカスが外れる）
	if err := tapElement(ctx, cdp, "kbd-toggle"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[キーボード] もう一度押すとキーボードを閉じた", regexp.MustCompile(`^SELFTEST keyboard closed$`)}}); err != nil {
		return err
	}
	if active, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`); err != nil {
		return err
	} else if active == "sink" {
		return errors.New("キーボードを閉じた後も入力欄にフォーカスがあります")
	}
	time.Sleep(400 * time.Millisecond) // 画面隅の表示は 100ms ごとに更新される
	sent, err := evaluate(ctx, cdp, `document.getElementById('st-sent').textContent + ' ／ キー: ' + document.getElementById('st-kbd').textContent`)
	if err != nil {
		return err
	}
	fmt.Println("  画面隅の表示:", sent)
	if !strings.Contains(sent, fmt.Sprintf("input %d ", expectedInputs)) {
		return fmt.Errorf("input の送信数が %d ではありません（二重送信か取りこぼし）: %s", expectedInputs, sent)
	}
	fmt.Printf("  ✔ [文字] input の送信数が %d（二重送信なし）\n", expectedInputs)
	// 送信数の確認の後に、キー入力として送る欄と、ページの表示・指の追跡・再接続を確かめる（送信数には含めない）
	if err := runKeyField(ctx, cdp, lines); err != nil {
		return err
	}
	if err := runLifecycle(ctx, cdp, lines); err != nil {
		return err
	}
	if fault != "" {
		return nil
	}
	return runHud(ctx, cdp, lines, url)
}

// setDetails は、HUD の詳細の開閉を open にする（違っていれば「詳細」のボタンをタップし、保存されたことを確かめる）。
func setDetails(ctx context.Context, cdp *client, lines <-chan string, open bool) error {
	hidden, err := evaluate(ctx, cdp, `String(document.getElementById('hud-details').hidden)`)
	if err != nil {
		return err
	}
	want := map[bool]string{true: "open saved=1", false: "closed saved=0"}[open]
	if hidden == fmt.Sprint(!open) {
		fmt.Println("  （HUD の詳細はすでに " + map[bool]string{true: "開いている", false: "閉じている"}[open] + "）")
		return nil
	}
	if err := tapElement(ctx, cdp, "hud-more"); err != nil {
		return err
	}
	return expect(ctx, lines, []check{{"[HUD] 「詳細」のボタンで " + want, regexp.MustCompile(`^SELFTEST hud details=` + want + `$`)}})
}

// hudGeomJS は、HUD の置き場所と、HUD とその操作部品のうち、映像（object-fit の余白を除いた領域）と重なるものを返す。
const hudGeomJS = `(() => { const v = document.getElementById('video'), r = v.getBoundingClientRect();
  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight), w = v.videoWidth * s, h = v.videoHeight * s;
  const vr = {l: r.left + (r.width - w) / 2, t: r.top + (r.height - h) / 2}; vr.r = vr.l + w; vr.b = vr.t + h;
  const hud = document.getElementById('hud'), hr = hud.getBoundingClientRect();
  const hit = (b) => b.width > 0 && b.height > 0 && b.left < vr.r - 0.5 && b.right > vr.l + 0.5 && b.top < vr.b - 0.5 && b.bottom > vr.t + 0.5;
  const ctrls = [...hud.querySelectorAll('button, input, a, label')].filter((e) => e.getClientRects().length > 0);
  const bar = document.getElementById('hud-bar').getBoundingClientRect();
  return JSON.stringify({layout: hud.dataset.layout, float: hud.classList.contains('details-float'),
    details: !document.getElementById('hud-details').hidden, saved: localStorage.getItem('y2-remote.hud.details'),
    win: [innerWidth, innerHeight], video: [vr.l, vr.t, w, h].map(Math.round), hud: [hr.left, hr.top, hr.width, hr.height].map(Math.round),
    bar: [bar.left, bar.top, bar.width, bar.height].map(Math.round), controls: ctrls.length,
    overlapping: ctrls.filter((e) => hit(e.getBoundingClientRect())).map((e) => e.id || e.tagName.toLowerCase()),
    hudOverlaps: hit(hr), barOverlaps: hit(bar)}); })()`

type hudGeom struct {
	Layout      string    `json:"layout"`
	Float       bool      `json:"float"`
	Details     bool      `json:"details"`
	Saved       string    `json:"saved"`
	Win         []float64 `json:"win"`
	Video       []float64 `json:"video"`
	Hud         []float64 `json:"hud"`
	Bar         []float64 `json:"bar"`
	Controls    int       `json:"controls"`
	Overlapping []string  `json:"overlapping"`
	HudOverlaps bool      `json:"hudOverlaps"`
	BarOverlaps bool      `json:"barOverlaps"`
}

func hudGeometry(ctx context.Context, cdp *client) (hudGeom, error) {
	var g hudGeom
	v, err := evaluate(ctx, cdp, hudGeomJS)
	if err != nil {
		return g, err
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, fmt.Errorf("HUD の位置を取得できません: %s", v)
	}
	fmt.Printf("  HUD: 画面 %v、置き場所 %s（詳細 %v、浮かせる %v、保存 %q）、映像 %v、HUD %v、帯 %v、操作部品 %d 個、映像と重なる操作部品 %v\n",
		g.Win, g.Layout, g.Details, g.Float, g.Saved, g.Video, g.Hud, g.Bar, g.Controls, g.Overlapping)
	return g, nil
}

// setViewport は画面の大きさを変え、HUD の置き場所が want になるのを待つ（SELFTEST hud の行）。
func setViewport(ctx context.Context, cdp *client, lines <-chan string, w, h int, want string) error {
	if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 3, "mobile": true}); err != nil {
		return err
	}
	return expect(ctx, lines, []check{{fmt.Sprintf("[HUD] %d×%d で置き場所が %s になった", w, h, want),
		regexp.MustCompile(`^SELFTEST hud layout=` + want + ` .*stage=`)}})
}

// runHud は、HUD の置き場所と詳細の開閉・保存を確かめる（2026-12-15 追加）。
//  1. 縦向き（390×844）：映像の下の余白に置き、詳細を開いても閉じても、HUD が映像と重ならない
//  2. 詳細の開閉の保存：開いたままページを読み込み直すと開いた状態で始まり、閉じると保存が 0 になる
//  3. 横向き（844×390）：映像の右の余白に置き、折りたたんだ HUD が映像と重ならない。詳細を開くと映像に重ねる
//  4. 余白が足りないとき（640×360、映像と同じ 16:9）：帯を映像の右上に重ねる。帯の部分のタップは HUD が受け
//     （ホストに送らない）、それ以外の部分のタップはホストに届く
func runHud(ctx context.Context, cdp *client, lines <-chan string, url string) error {
	fmt.Println("--- HUD の置き場所と詳細の開閉")
	// 1. 縦向き・詳細を開いた状態（鍵入力の確認で開いている）
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	g, err := hudGeometry(ctx, cdp)
	if err != nil {
		return err
	}
	if g.Layout != "below" || g.Float || g.HudOverlaps {
		return fmt.Errorf("縦向き・詳細を開いた状態で、HUD が映像の下の余白に収まっていません: %+v", g)
	}
	fmt.Println("  ✔ [HUD] 縦向き・詳細を開いた状態で、HUD 全体が映像の下の余白にあり、映像と重ならない")

	// 2. 保存：読み込み直すと開いた状態で始まる
	if _, err := cdp.call(ctx, "Page.reload", nil); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[HUD] 読み込み直すと、保存した状態（開いている）で始まった", regexp.MustCompile(`^SELFTEST hud details=open \(restored\)$`)}}); err != nil {
		return err
	}
	if err := expect(ctx, lines, append(append([]check{}, touchChannels...), touchVideo...)); err != nil {
		return err
	}
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if g.Layout != "below" || g.Details || g.Saved != "0" || g.HudOverlaps || len(g.Overlapping) > 0 || g.Bar[3] > 120 {
		return fmt.Errorf("縦向き・折りたたんだ状態の HUD が想定と違います: %+v", g)
	}
	fmt.Println("  ✔ [HUD] 縦向き・折りたたんだ状態で、帯だけ（高さ 120px 以下）が映像の下の余白にあり、映像と重ならない")

	// 3. 横向き
	if err := setViewport(ctx, cdp, lines, 844, 390, "side"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if g.HudOverlaps || len(g.Overlapping) > 0 {
		return fmt.Errorf("横向き・折りたたんだ状態で、HUD が映像と重なっています: %+v", g)
	}
	fmt.Println("  ✔ [HUD] 横向き・折りたたんだ状態で、帯が映像の右の余白にあり、映像と重ならない")
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if g.Layout != "side" || !g.Float || !g.Details || g.BarOverlaps {
		return fmt.Errorf("横向き・詳細を開いた状態が想定と違います: %+v", g)
	}
	fmt.Println("  ✔ [HUD] 横向きで詳細を開くと、帯は余白に残し、詳細だけを映像に重ねる")
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}

	// 4. 余白が足りないとき
	if err := setViewport(ctx, cdp, lines, 640, 360, "overlay"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if !g.BarOverlaps || g.Details || g.Bar[2] > 380 || g.Bar[3] > 120 {
		return fmt.Errorf("余白が足りないときの帯が想定と違います: %+v", g)
	}
	fmt.Println("  ✔ [HUD] 余白が足りないときは、折りたたんだ帯（幅 380px・高さ 120px 以下）を映像に重ねる")
	// 帯の中の、操作部品のない部分（接続の状態の文字）のタップは HUD が受け、ホストには送らない
	pos, err := evaluate(ctx, cdp, `(() => { const r = document.getElementById('st-conn').getBoundingClientRect();
	  return JSON.stringify({x: r.left + 4, y: r.top + r.height / 2}); })()`)
	if err != nil {
		return err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(pos), &p); err != nil {
		return fmt.Errorf("帯の位置を取得できません: %s", pos)
	}
	if err := tapAt(ctx, cdp, p.X, p.Y); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD] 映像に重なった帯のタップは HUD が受け、ホストに送らない", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	// 帯の外（映像の左下）のタップはホストに届く
	x, y, err := videoPoint(ctx, cdp, 0.2, 0.8)
	if err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, x, y); err != nil {
		return err
	}
	if err := waitEcho(ctx, lines, "[HUD] 帯の外の映像のタップはホストに届く", 0.2, 0.8); err != nil {
		return err
	}

	// 縦向きに戻す
	if err := setViewport(ctx, cdp, lines, 390, 844, "below"); err != nil {
		return err
	}
	if err := runHudMove(ctx, cdp, lines); err != nil {
		return err
	}
	return runLowLatency(ctx, cdp, lines)
}

// runLowLatency は「詳細」の「低遅延」を切り替えると、接続を張り直して playout-delay と jitterBufferTarget が変わり、
// 端末に保存されることを確かめる（切って確かめた後、入に戻す）
func runLowLatency(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- 低遅延の再生の切り替え")
	for _, c := range []struct {
		state, v, playout, jbt string
	}{{"切る", "0", "0", "null"}, {"入れる", "1", "1", "0"}} {
		if _, err := evaluate(ctx, cdp, `document.getElementById('lowlat').click()`); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{
			{"[再生] 低遅延を" + c.state + "と、接続を張り直した", regexp.MustCompile(`^SELFTEST lowlat ` + c.v + `$`)},
			{"[再生] 張り直した接続の playout-delay と待ちが設定どおり（" + c.state + "）", regexp.MustCompile(`^SELFTEST play lowlat=` + c.v + ` playout=` + c.playout + ` jbt=` + c.jbt + `$`)},
			{"[再生] 張り直した接続の映像を受信", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) `)},
		}); err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `localStorage.getItem('y2-remote.lowlatency')`)
		if err != nil {
			return err
		}
		if v != c.v {
			return fmt.Errorf("低遅延の設定が端末に保存されていません（%q）", v)
		}
		fmt.Println("  ✔ [再生] 設定を端末に保存した（" + c.v + "）")
	}
	return nil
}

// hudBox は、HUD の置き場所と矩形（左・上・右・下）、保存された位置、#stage の寄せを返す。
type hudBox struct {
	Layout    string  `json:"layout"`
	L         float64 `json:"l"`
	T         float64 `json:"t"`
	R         float64 `json:"r"`
	B         float64 `json:"b"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	Portrait  string  `json:"portrait"`
	Landscape string  `json:"landscape"`
	Stage     string  `json:"stage"`
	Reset     bool    `json:"resetDisabled"`
	GripX     float64 `json:"gx"`
	GripY     float64 `json:"gy"`
}

func hudBoxNow(ctx context.Context, cdp *client) (hudBox, error) {
	var b hudBox
	v, err := evaluate(ctx, cdp, `(() => { const h = document.getElementById('hud'), r = h.getBoundingClientRect();
	  const g = document.getElementById('hud-grip').getBoundingClientRect(), st = document.getElementById('stage').style;
	  return JSON.stringify({layout: h.dataset.layout, l: r.left, t: r.top, r: r.right, b: r.bottom, w: innerWidth, h: innerHeight,
	    portrait: localStorage.getItem('y2-remote.hud.pos.portrait') || '', landscape: localStorage.getItem('y2-remote.hud.pos.landscape') || '',
	    stage: (st.right || '0') + '/' + (st.bottom || '0'), resetDisabled: document.getElementById('hud-reset').disabled,
	    gx: g.left + g.width / 2, gy: g.top + g.height / 2}); })()`)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal([]byte(v), &b); err != nil {
		return b, fmt.Errorf("HUD の位置を取得できません: %s", v)
	}
	fmt.Printf("  HUD: 置き場所 %s、矩形 (%.0f,%.0f)-(%.0f,%.0f)、画面 %.0f×%.0f、保存 縦=%q 横=%q、映像の寄せ %s\n",
		b.Layout, b.L, b.T, b.R, b.B, b.W, b.H, b.Portrait, b.Landscape, b.Stage)
	return b, nil
}

// dragGrip は、HUD の取っ手を指でつかみ、取っ手の中心が (x, y) に来るように 10 回に分けて動かして離す。
func dragGrip(ctx context.Context, cdp *client, x, y float64) error {
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchStart", [2]float64{b.GripX, b.GripY}); err != nil {
		return err
	}
	for i := 1; i <= 10; i++ {
		time.Sleep(20 * time.Millisecond)
		f := float64(i) / 10
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{b.GripX + (x-b.GripX)*f, b.GripY + (y-b.GripY)*f}); err != nil {
			return err
		}
	}
	time.Sleep(50 * time.Millisecond)
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

func near(a, b float64) bool { return math.Abs(a-b) <= 1.5 }

// runHudMove は、HUD の取っ手での移動を確かめる（2026-12-15 追加）。縦向き（390×844）の自動の配置から始める。
//  1. 取っ手のドラッグで HUD が指に合わせて動き（映像に重ねる）、その間ホストに入力が送られない。位置は縦向きの分として保存される
//  2. 映像に重なった HUD（取っ手以外）のタップは HUD が受ける
//  3. 端の近く（10px）まで動かすと端にそろえ、画面の外まで動かしてもはみ出さない
//  4. 読み込み直すと保存した位置で始まり、画面が小さくなってもはみ出さない
//  5. 横向きの位置は縦向きとは別に保存され、縦向きに戻ると縦向きの位置に戻る
//  6. 「HUD の位置を自動に戻す」で両方の保存を消し、自動の配置（映像の下）に戻る
func runHudMove(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- HUD の移動（取っ手）")
	b0, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if b0.Layout != "below" || b0.Portrait != "" || !b0.Reset {
		return fmt.Errorf("前提：自動の配置で、位置が保存されていないはず: %+v", b0)
	}
	// 0. 取っ手をタップしただけ（動かさない）では、自動の配置のまま・ホストにも送らない
	if err := tapAt(ctx, cdp, b0.GripX, b0.GripY); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD 移動] 取っ手のタップだけではホストに送らない", reSentInput, 600*time.Millisecond); err != nil {
		return err
	}
	if b, err := hudBoxNow(ctx, cdp); err != nil {
		return err
	} else if b.Layout != "below" || b.Portrait != "" {
		return fmt.Errorf("取っ手のタップだけで、自動の配置から外れました: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 取っ手をタップしただけでは、自動の配置のまま")
	// 1. 取っ手の中心を (60, 300) へ（HUD の幅は約 250px なので、右端にはかからない）。HUD の左上は、取っ手とのずれを保って動く
	offX, offY := b0.GripX-b0.L, b0.GripY-b0.T
	if err := dragGrip(ctx, cdp, 60, 300); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD 移動] 取っ手のドラッグの間、ホストに入力を送らない", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if b.Layout != "free" || !near(b.L, 60-offX) || !near(b.T, 300-offY) || b.Portrait == "" || b.Stage != "0/0" || b.Reset {
		return fmt.Errorf("取っ手のドラッグの後の HUD が想定と違います（左上は %.0f,%.0f のはず）: %+v", 60-offX, 300-offY, b)
	}
	fmt.Println("  ✔ [HUD 移動] 取っ手のドラッグで HUD が指に合わせて動き、縦向きの位置として保存された（映像は画面全体）")
	// 2. 映像に重なった HUD の、取っ手以外（接続の状態の文字）のタップ
	if err := tapElement(ctx, cdp, "st-conn"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD 移動] 映像に重なった HUD のタップは HUD が受け、ホストに送らない", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	// 3. 左端の近く（HUD の左が 10px）へ → 左端にそろう
	if err := dragGrip(ctx, cdp, 10+offX, 400+offY); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.L != 0 || !near(b.T, 400) {
		return fmt.Errorf("端の近くまで動かしても端にそろいません: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 端から 10px まで近づけると端にそろえる")
	// 画面の外（右下のはるか先）へ → 右下の角に収まる
	if err := dragGrip(ctx, cdp, 2000, 3000); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if !near(b.R, b.W) || !near(b.B, b.H) || b.L < 0 || b.T < 0 {
		return fmt.Errorf("画面の外まで動かすと、HUD がはみ出しました: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 画面の外まで動かしても、HUD は画面の中（右下の角）に収まる")
	corner := b
	// 4. 読み込み直す → 保存した位置で始まる
	if _, err := cdp.call(ctx, "Page.reload", nil); err != nil {
		return err
	}
	if err := expect(ctx, lines, append([]check{{"[HUD 移動] 読み込み直すと、保存した位置（layout=free）で始まった", regexp.MustCompile(`^SELFTEST hud layout=free `)}},
		append(append([]check{}, touchChannels...), touchVideo...)...)); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "free" || !near(b.L, corner.L) || !near(b.T, corner.T) {
		return fmt.Errorf("読み込み直した後の位置が保存した位置と違います: %+v（前 %+v）", b, corner)
	}
	fmt.Println("  ✔ [HUD 移動] 読み込み直した後も、同じ位置（右下の角）にある")
	if err := setViewport(ctx, cdp, lines, 390, 600, "free"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if !near(b.R, 390) || !near(b.B, 600) {
		return fmt.Errorf("画面が小さくなった後、HUD がはみ出しているか角から外れました: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 画面が小さくなっても、はみ出さない位置（右下の角）に直した")
	// 5. 横向き：保存がないので自動の配置（右の余白）。動かすと横向きの分として保存される
	if err := setViewport(ctx, cdp, lines, 844, 390, "side"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if err := dragGrip(ctx, cdp, 300, 100); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD 移動] 横向きでのドラッグの間も、ホストに入力を送らない", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "free" || b.Landscape == "" || b.Landscape == b.Portrait || b.R > b.W+0.5 || b.B > b.H+0.5 {
		return fmt.Errorf("横向きでの移動が想定と違います: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 横向きの位置は縦向きとは別に保存された")
	if err := setViewport(ctx, cdp, lines, 390, 844, "free"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if !near(b.R, 390) || !near(b.B, 844) {
		return fmt.Errorf("縦向きに戻した後、縦向きの位置（右下の角）に戻りません: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 縦向きに戻すと、縦向きの保存した位置に戻る")
	// 詳細を開いて HUD が大きくなっても、はみ出さない
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.T < 0 || b.B > b.H+0.5 || b.R > b.W+0.5 || b.Reset {
		return fmt.Errorf("詳細を開いた後、HUD がはみ出しました: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 詳細を開いて HUD が大きくなっても、画面の中に収まる")
	// 6. 自動に戻す
	if err := tapElement(ctx, cdp, "hud-reset"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[HUD 移動] 「HUD の位置を自動に戻す」で縦向き・横向きの保存を消した", regexp.MustCompile(`^SELFTEST hud pos reset portrait=ok landscape=ok$`)},
	}); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "below" || b.Portrait != "" || b.Landscape != "" || !b.Reset {
		return fmt.Errorf("自動に戻した後が想定と違います: %+v", b)
	}
	fmt.Println("  ✔ [HUD 移動] 自動の配置（映像の下）に戻った")
	return setDetails(ctx, cdp, lines, false)
}

// tapElement は、要素の中央をタッチでタップする。
func tapElement(ctx context.Context, cdp *client, id string) error {
	js := fmt.Sprintf(`(() => { const r = document.getElementById(%q).getBoundingClientRect();
	  return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2}); })()`, id)
	v, err := evaluate(ctx, cdp, js)
	if err != nil {
		return err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return fmt.Errorf("%s の位置を取得できません: %s", id, v)
	}
	return tapAt(ctx, cdp, p.X, p.Y)
}

func tapAt(ctx context.Context, cdp *client, x, y float64) error {
	pt := []map[string]any{{"x": x, "y": y, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": pt}); err != nil {
		return err
	}
	time.Sleep(80 * time.Millisecond)
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []any{}}); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

// videoPoint は、映像の正規化座標 (nx, ny) の画面上の位置を返す（object-fit: contain の余白を除く）。
func videoPoint(ctx context.Context, cdp *client, nx, ny float64) (float64, float64, error) {
	js := fmt.Sprintf(`(() => { const v = document.getElementById('video'); const r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight), w = v.videoWidth * s, h = v.videoHeight * s;
	  return JSON.stringify({x: r.left + (r.width - w) / 2 + w * %[1]v, y: r.top + (r.height - h) / 2 + h * %[2]v}); })()`, nx, ny)
	v, err := evaluate(ctx, cdp, js)
	if err != nil {
		return 0, 0, err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return 0, 0, fmt.Errorf("映像の位置を取得できません: %s", v)
	}
	return p.X, p.Y, nil
}

// setVisibility は、ページが隠れた・表示に戻ったことを合成イベントで再現する
// （ヘッドレス Chrome では、アプリの切り替えによる visibilitychange を起こせないため）。
func setVisibility(ctx context.Context, cdp *client, state string) error {
	_, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => {
	  Object.defineProperty(document, 'visibilityState', {configurable: true, get: () => %[1]q});
	  Object.defineProperty(document, 'hidden', {configurable: true, get: () => %[1]q === 'hidden'});
	  document.dispatchEvent(new Event('visibilitychange'));
	  return 'ok'; })()`, state))
	return err
}

// runLifecycle は、iPhone でアプリを行き来したときに起きうることを再現して確かめる。
//  1. 指の pointerup を取りこぼした状態（追跡中の指が残る）で、次のタップが効くこと
//  2. 指を置いたままページが隠れると、押下が解放され（release_all）、表示に戻ると映像を再生し直して新しい画面を求めること
//  3. 「再接続」のボタンで、ページを再読み込みせずに接続を張り直し、その後のタップが届くこと
//  4. 鍵入力の欄が、パスワードの欄として変換学習・自動修正・自動の大文字化の対象から外れる属性を持つこと
func runLifecycle(ctx context.Context, cdp *client, lines <-chan string) error {
	// 1. pointerup を取りこぼした指（pointerId 99）を合成イベントで作り、続けて本物のタップをする
	x, y, err := videoPoint(ctx, cdp, 0.2, 0.2)
	if err != nil {
		return err
	}
	// タッチは、指が動いた時点で押下を送る（ドラッグ）ので、合成の pointermove で 40px 動かす
	if _, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const v = document.getElementById('video');
	  const o = {pointerId: 99, pointerType: 'touch', isPrimary: true, bubbles: true, cancelable: true};
	  v.dispatchEvent(new PointerEvent('pointerdown', {...o, clientX: %[1]v, clientY: %[2]v}));
	  v.dispatchEvent(new PointerEvent('pointermove', {...o, clientX: %[1]v, clientY: %[2]v + 40}));
	  return 'ok'; })()`, x, y)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[指] 取りこぼした指の押下が届いた（前提）", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.200 buttons=\[left\]`)}}); err != nil {
		return err
	}
	x, y, err = videoPoint(ctx, cdp, 0.3, 0.3)
	if err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, x, y); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[指] 次のタップで古い指の追跡を初めに戻した", regexp.MustCompile(`^SELFTEST pointer reset reason=stale pointer$`)},
		{"[指] 押されたままの左ボタンを release_all で解放した", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL .*buttons=\[left\]`)},
		{"[指] 次のタップの押下が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.300 buttons=\[left\]`)},
		{"[指] 次のタップの解放が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.300 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// 2. 指を置いたまま隠れる → 表示に戻る
	x, y, err = videoPoint(ctx, cdp, 0.4, 0.4)
	if err != nil {
		return err
	}
	pt := []map[string]any{{"x": x, "y": y, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": pt}); err != nil {
		return err
	}
	// 指を動かしてドラッグにする（押下が送られる）
	pt2 := []map[string]any{{"x": x, "y": y + 40, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchMove", "touchPoints": pt2}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[表示] 指を置いた押下が届いた（前提）", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.400 y=0\.400 buttons=\[left\]`)}}); err != nil {
		return err
	}
	if err := setVisibility(ctx, cdp, "hidden"); err != nil {
		return err
	}
	// 隠れている間に Safari が映像を止めた状態を再現する
	if _, err := evaluate(ctx, cdp, `document.getElementById('video').pause()`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[表示] 隠れたときに指の追跡を初めに戻した", regexp.MustCompile(`^SELFTEST pointer reset reason=visibilitychange hidden$`)},
		{"[表示] 隠れたときに押されたままの左ボタンを release_all で解放した", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL .*buttons=\[left\]`)},
		{"[理由] 隠れたことを知らせた（page_hidden）", regexp.MustCompile(`^SELFTEST client_event page_hidden$`)},
	}); err != nil {
		return err
	}
	// 隠れている間に指を離した（その pointerup は追跡していない指のものなので、何も送らない）
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []any{}}); err != nil {
		return err
	}
	if err := setVisibility(ctx, cdp, "visible"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[表示] 表示に戻ったときに指の追跡を初めに戻した", regexp.MustCompile(`^SELFTEST pointer reset reason=visibilitychange visible$`)},
		{"[表示] 表示に戻ったときに新しい画面（キーフレーム）を要求した", regexp.MustCompile(`^SELFTEST keyframe_request reason=visibilitychange visible$`)},
		{"[理由] 表示に戻ったことを知らせた（page_visible）", regexp.MustCompile(`^SELFTEST client_event page_visible$`)},
	}); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if paused, err := evaluate(ctx, cdp, `document.getElementById('video').paused`); err != nil {
		return err
	} else if paused != "false" {
		return errors.New("表示に戻った後も映像が止まったままです")
	}
	fmt.Println("  ✔ [表示] 止められていた映像を再生し直した")

	// 3. 再接続
	// 直前のドラッグ（指を動かして離した）の直後のタップには、ヘッドレス Chrome が click を出さないことがある
	// （待ち時間を置くと出る。慣性の動きを止めるタップとして扱っていると推定）。実機の確認は iPhone で行う
	time.Sleep(3 * time.Second)
	if err := tapElement(ctx, cdp, "reconnect"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[再接続] ボタンを押した", regexp.MustCompile(`^SELFTEST reconnect$`)}}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[理由] 切断の理由（close_reconnect）を知らせた", regexp.MustCompile(`^SELFTEST client_event close_reconnect$`)},
		{"[理由] 接続を始めた理由（connect_reconnect）を知らせた", regexp.MustCompile(`^SELFTEST client_event connect_reconnect$`)},
		{"[再接続] input チャネルが開き直した", regexp.MustCompile(`^SELFTEST channel open input`)},
		{"[再接続] WebRTC が接続し直した", regexp.MustCompile(`^SELFTEST state=connected`)},
		{"[再接続] 新しい画面（キーフレーム）を要求した", regexp.MustCompile(`^SELFTEST keyframe_request reason=connected$`)},
	}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[再接続] 映像を受信した", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) `)}}); err != nil {
		return err
	}
	if reloaded, err := evaluate(ctx, cdp, `performance.getEntriesByType('navigation').length + ':' + (window.__y2NoReload === true)`); err != nil {
		return err
	} else if reloaded != "1:true" {
		return fmt.Errorf("再接続でページが再読み込みされました（%s）", reloaded)
	}
	fmt.Println("  ✔ [再接続] ページは再読み込みされていない")
	x, y, err = videoPoint(ctx, cdp, 0.6, 0.6)
	if err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, x, y); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[再接続] 再接続の後のタップの押下が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.600 y=0\.600 buttons=\[left\]`)},
		{"[再接続] 再接続の後のタップの解放が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.600 y=0\.600 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// 4. 鍵入力の欄の属性
	attrs, err := evaluate(ctx, cdp, `(() => { const e = document.getElementById('kf-input');
	  return ['type', 'autocomplete', 'autocapitalize', 'autocorrect', 'spellcheck', 'writingsuggestions'].map((a) => a + '=' + e.getAttribute(a)).join(' '); })()`)
	if err != nil {
		return err
	}
	if attrs != "type=password autocomplete=off autocapitalize=off autocorrect=off spellcheck=false writingsuggestions=false" {
		return fmt.Errorf("鍵入力の欄の属性が想定と違います: %s", attrs)
	}
	fmt.Println("  ✔ [鍵入力] 欄の属性:", attrs)
	return runGestures(ctx, cdp, lines)
}

// touchPoints は、CDP の touchPoints（id は 1 から）を作る。
func touchPoints(pts ...[2]float64) []map[string]any {
	tp := []map[string]any{}
	for i, p := range pts {
		tp = append(tp, map[string]any{"x": p[0], "y": p[1], "radiusX": 5, "radiusY": 5, "force": 1, "id": i + 1})
	}
	return tp
}

func touchEvent(ctx context.Context, cdp *client, typ string, pts ...[2]float64) error {
	_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": touchPoints(pts...)})
	return err
}

// gesture は、指を pts から、各指を (ddx, ddy) だけ steps 回に分けて動かして離す（spread は中心からの広がりの倍率の終値）。
func gesture(ctx context.Context, cdp *client, pts [][2]float64, ddx, ddy, spread float64, steps int) error {
	if err := touchEvent(ctx, cdp, "touchStart", pts...); err != nil {
		return err
	}
	var cx, cy float64
	for _, p := range pts {
		cx += p[0] / float64(len(pts))
		cy += p[1] / float64(len(pts))
	}
	for i := 1; i <= steps; i++ {
		f := float64(i) / float64(steps)
		k := 1 + (spread-1)*f
		cur := make([][2]float64, len(pts))
		for j, p := range pts {
			cur[j] = [2]float64{cx + (p[0]-cx)*k + ddx*f, cy + (p[1]-cy)*k + ddy*f}
		}
		time.Sleep(20 * time.Millisecond)
		if err := touchEvent(ctx, cdp, "touchMove", cur...); err != nil {
			return err
		}
	}
	time.Sleep(50 * time.Millisecond)
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

// expectCount は、re に合う行が n 回現れるまで待つ。
func expectCount(ctx context.Context, lines <-chan string, name string, re *regexp.Regexp, n int) error {
	got := 0
	for got < n {
		select {
		case <-ctx.Done():
			return fmt.Errorf("時間内に確認できなかった項目: %s（%d/%d 回）", name, got, n)
		case l := <-lines:
			fmt.Println(l)
			if re.MatchString(l) {
				got++
			}
		}
	}
	fmt.Printf("  ✔ %s\n", name)
	return nil
}

// expectNone は、d の間に re に合う行が現れないことを確かめる。
func expectNone(ctx context.Context, lines <-chan string, name string, re *regexp.Regexp, d time.Duration) error {
	end := time.After(d)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-end:
			fmt.Printf("  ✔ %s\n", name)
			return nil
		case l := <-lines:
			fmt.Println(l)
			if re.MatchString(l) {
				return fmt.Errorf("%s のはずが、送信があった: %s", name, l)
			}
		}
	}
}

var (
	reSentInput = regexp.MustCompile(`^SELFTEST sent input `)
	reZoom      = regexp.MustCompile(`^SELFTEST zoom s=([0-9.]+) tx=(-?[0-9.]+) ty=(-?[0-9.]+)$`)
	reEchoBtn   = regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=([0-9.]+) y=([0-9.]+) buttons=\[left\]`)
)

// waitZoom は、拡大の状態の行（SELFTEST zoom）を待ち、最後の値を返す（少し待って、続く行があれば更新する）。
func waitZoom(ctx context.Context, lines <-chan string) (s, tx, ty float64, err error) {
	got := false
	for {
		var timeout <-chan time.Time
		if got {
			timeout = time.After(300 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return 0, 0, 0, errors.New("拡大の状態が届きません")
		case <-timeout:
			return s, tx, ty, nil
		case l := <-lines:
			fmt.Println(l)
			if reSentInput.MatchString(l) {
				return 0, 0, 0, fmt.Errorf("拡大・表示位置の移動の間にホストへの送信があった: %s", l)
			}
			if m := reZoom.FindStringSubmatch(l); m != nil {
				s, _ = strconv.ParseFloat(m[1], 64)
				tx, _ = strconv.ParseFloat(m[2], 64)
				ty, _ = strconv.ParseFloat(m[3], 64)
				got = true
			}
		}
	}
}

// runGestures は、タッチ操作の各種（2026-12-15 追加）を確かめる。モックは scroll_pref で natural=true を知らせる。
func runGestures(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("  --- タッチ操作の各種")
	if g, err := evaluate(ctx, cdp, `(() => { const h = document.getElementById('hud').getBoundingClientRect(), v = document.getElementById('video'), r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight);
	  return 'HUD ' + [h.left, h.top, h.right, h.bottom].map(Math.round) + ' 映像 ' + [r.left + (r.width - v.videoWidth * s) / 2, r.top + (r.height - v.videoHeight * s) / 2, v.videoWidth * s, v.videoHeight * s].map(Math.round); })()`); err == nil {
		fmt.Println("  配置（左, 上, 右, 下 / 映像の左, 上, 幅, 高さ）:", g)
	}
	pt := func(nx, ny float64) [2]float64 {
		x, y, err := videoPoint(ctx, cdp, nx, ny)
		if err != nil {
			return [2]float64{-1, -1}
		}
		return [2]float64{x, y}
	}

	// 指の位置は、HUD の操作部品（右上）と重ならない、映像の左側と下側にする
	// ダブルタップ：同じ位置に左ボタンの押下が 2 回
	p := pt(0.25, 0.5)
	if err := tapAt(ctx, cdp, p[0], p[1]); err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, p[0]+6, p[1]+4); err != nil { // 少しずれても 1 回目の位置に送る
		return err
	}
	if err := expectCount(ctx, lines, "[操作] ダブルタップ：同じ位置（1 回目の位置）に左クリックが 2 回届いた",
		regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.250 y=0\.500 buttons=\[left\]`), 2); err != nil {
		return err
	}

	// 長押し：右クリック
	p = pt(0.2, 0.8)
	if err := touchEvent(ctx, cdp, "touchStart", p); err != nil {
		return err
	}
	time.Sleep(700 * time.Millisecond)
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[操作] 長押し：右ボタンの押下が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.800 buttons=\[right\]`)},
		{"[操作] 長押し：右ボタンの解放が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.800 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// 2 本指のタップ：指の中心で右クリック
	if err := gesture(ctx, cdp, [][2]float64{pt(0.15, 0.4), pt(0.35, 0.4)}, 0, 0, 1, 1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[操作] 2 本指のタップ：中心で右クリックが届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.250 y=0\.400 buttons=\[right\]`)},
	}); err != nil {
		return err
	}

	// 3 本指のタップ：中クリック
	if err := gesture(ctx, cdp, [][2]float64{pt(0.1, 0.7), pt(0.3, 0.7), pt(0.2, 0.7)}, 0, 0, 1, 1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[操作] 3 本指のタップ：中心で中クリックが届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.700 buttons=\[middle\]`)},
	}); err != nil {
		return err
	}

	// 2 本指のドラッグ：上へ動かすと、自然なスクロール（natural=true）では下へスクロール（ホイールの dy > 0）。
	// 左へ動かすと右へスクロール（dx > 0）
	a, b := pt(0.15, 0.95), pt(0.35, 0.95)
	if err := gesture(ctx, cdp, [][2]float64{a, b}, 0, -(a[1] - pt(0.15, 0.65)[1]), 1, 12); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[操作] 2 本指で上へ：下へのスクロール（dy > 0）が届いた", regexp.MustCompile(`^SELFTEST echo WHEEL #\d+ x=0\.250 y=0\.(6[5-9]|[7-9][0-9])[0-9] delta=\(0,[1-9][0-9]*\)`)},
	}); err != nil {
		return err
	}
	if err := gesture(ctx, cdp, [][2]float64{pt(0.4, 0.75), pt(0.4, 0.9)}, -(pt(0.4, 0.75)[0] - pt(0.1, 0.75)[0]), 0, 1, 12); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[操作] 2 本指で左へ：右へのスクロール（dx > 0）が届いた", regexp.MustCompile(`^SELFTEST echo WHEEL #\d+ x=0\.[1-4][0-9]{2} y=0\.825 delta=\([1-9][0-9]*,-?[0-9]+\)`)},
	}); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[操作] スクロールの後に、クリックやドラッグは送られていない",
		regexp.MustCompile(`^SELFTEST sent input button`), 300*time.Millisecond); err != nil {
		return err
	}

	// ピンチ：拡大（ホストには何も送らない）。拡大前の映像の位置を覚えておき、拡大中のタップの座標を独立に計算して比べる
	geo, err := evaluate(ctx, cdp, `(() => { const v = document.getElementById('video'); const r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight), w = v.videoWidth * s, h = v.videoHeight * s;
	  return JSON.stringify({l: r.left, t: r.top, cx: r.left + (r.width - w) / 2, cy: r.top + (r.height - h) / 2, cw: w, ch: h}); })()`)
	if err != nil {
		return err
	}
	var g struct{ L, T, Cx, Cy, Cw, Ch float64 }
	if err := json.Unmarshal([]byte(geo), &g); err != nil {
		return fmt.Errorf("映像の位置を取得できません: %s", geo)
	}
	c := pt(0.25, 0.75)
	if err := gesture(ctx, cdp, [][2]float64{{c[0] - 40, c[1]}, {c[0] + 40, c[1]}}, 0, 0, 2.5, 10); err != nil {
		return err
	}
	zs, ztx, zty, err := waitZoom(ctx, lines)
	if err != nil {
		return err
	}
	if zs < 2 {
		return fmt.Errorf("ピンチで拡大されていません（s=%.3f）", zs)
	}
	fmt.Printf("  ✔ [拡大] ピンチで拡大した（s=%.3f tx=%.1f ty=%.1f）。ホストへの送信なし\n", zs, ztx, zty)
	// 拡大中のタップ：画面上の点 S は、拡大前の要素の点 L = 原点 + (S - 原点 - t) / s にあたる
	sx, sy := c[0]+30, c[1]-20
	ex := (g.L + (sx-g.L-ztx)/zs - g.Cx) / g.Cw
	ey := (g.T + (sy-g.T-zty)/zs - g.Cy) / g.Ch
	if err := tapAt(ctx, cdp, sx, sy); err != nil {
		return err
	}
	if err := waitEcho(ctx, lines, "[拡大] 拡大中のタップの座標が、拡大・表示位置を反映した位置になった", ex, ey); err != nil {
		return err
	}

	// 3 本指のドラッグ：表示位置の移動（拡大中）。ホストには何も送らない
	if err := gesture(ctx, cdp, [][2]float64{{c[0] - 40, c[1]}, {c[0] + 40, c[1]}, {c[0], c[1] + 40}}, 60, 30, 1, 8); err != nil {
		return err
	}
	_, ptx, pty, err := waitZoom(ctx, lines)
	if err != nil {
		return err
	}
	if ptx == ztx && pty == zty {
		return errors.New("3 本指のドラッグで表示位置が動いていません")
	}
	fmt.Printf("  ✔ [拡大] 3 本指のドラッグで表示位置が動いた（tx %.1f→%.1f、ty %.1f→%.1f）。ホストへの送信なし\n", ztx, ptx, zty, pty)

	// 等倍に戻すボタン
	if err := tapElement(ctx, cdp, "zoom-reset"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[拡大] 「等倍に戻す」で 1 倍に戻った", regexp.MustCompile(`^SELFTEST zoom s=1\.000 tx=0\.0 ty=0\.0$`)}}); err != nil {
		return err
	}
	if hidden, err := evaluate(ctx, cdp, `document.getElementById('zoom-reset').hidden`); err != nil {
		return err
	} else if hidden != "true" {
		return errors.New("等倍に戻した後も「等倍に戻す」のボタンが表示されています")
	}

	// 指の数が途中で変わる：1 本指のドラッグ中に 2 本目が触れると、左ボタンを離し、その後は何も送らない
	d1 := pt(0.3, 0.6)
	if err := touchEvent(ctx, cdp, "touchStart", d1); err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchMove", [2]float64{d1[0], d1[1] - 30}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[指の数] 1 本指のドラッグの押下が届いた（前提）", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.600 buttons=\[left\]`)}}); err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchStart", [2]float64{d1[0], d1[1] - 30}, pt(0.6, 0.9)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[指の数] 2 本目が触れた時点で左ボタンが解放された", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.[45][0-9]{2} buttons=\[\]`)}}); err != nil {
		return err
	}
	for i := 1; i <= 6; i++ {
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{d1[0], d1[1] - 30 - float64(i)*15}, [2]float64{pt(0.6, 0.9)[0], pt(0.6, 0.9)[1] - float64(i)*15}); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[指の数] その後の 2 本指の移動では、スクロールもクリックも送らない", reSentInput, 400*time.Millisecond); err != nil {
		return err
	}

	// 最後に普通のタップが効く（押されたままの入力が残っていない）
	p = pt(0.8, 0.8)
	if err := tapAt(ctx, cdp, p[0], p[1]); err != nil {
		return err
	}
	return expect(ctx, lines, []check{
		{"[指の数] その後のタップの押下が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.800 y=0\.800 buttons=\[left\]`)},
		{"[指の数] その後のタップの解放が届いた", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.800 y=0\.800 buttons=\[\]`)},
	})
}

// waitEcho は、左ボタンの押下のエコーを待ち、座標が (ex, ey) と 0.003 以内で合うことを確かめる。
func waitEcho(ctx context.Context, lines <-chan string, name string, ex, ey float64) error {
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("時間内に確認できなかった項目: %s", name)
		case l := <-lines:
			fmt.Println(l)
			m := reEchoBtn.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			x, _ := strconv.ParseFloat(m[1], 64)
			y, _ := strconv.ParseFloat(m[2], 64)
			if math.Abs(x-ex) > 0.003 || math.Abs(y-ey) > 0.003 {
				return fmt.Errorf("%s：届いた座標 (%.3f, %.3f)、期待 (%.3f, %.3f)", name, x, y, ex, ey)
			}
			fmt.Printf("  ✔ %s（届いた (%.3f, %.3f)、計算 (%.3f, %.3f)）\n", name, x, y, ex, ey)
			return nil
		}
	}
}

// runText は、タップで入力欄にフォーカスが移った状態で、ソフトキーボードに近い経路で文字を入れる。
// 英字は Input.insertText（keydown を伴わない挿入。iOS のソフトキーボードと同じく beforeinput/input だけが届く）、
// 日本語は Input.imeSetComposition で変換中の文字を置いてから Input.insertText で確定する。
// Backspace と Enter は code を空にしたキーイベント（iOS のソフトキーボードと同じ）として送る。
func runText(ctx context.Context, cdp *client, lines <-chan string) error {
	active, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`)
	if err != nil {
		return err
	}
	if active != "sink" {
		return fmt.Errorf("「キーボード」のボタンの後に入力欄へフォーカスが移っていません（activeElement=%s）", active)
	}
	type step struct {
		method string
		params map[string]any
	}
	key := func(typ, k string, vk int, text string) step {
		p := map[string]any{"type": typ, "key": k, "code": "", "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk}
		if text != "" {
			p["text"] = text
			p["unmodifiedText"] = text
		}
		return step{"Input.dispatchKeyEvent", p}
	}
	steps := []step{
		{"Input.insertText", map[string]any{"text": "abc"}},
		{"Input.imeSetComposition", map[string]any{"text": "にほんご", "selectionStart": 4, "selectionEnd": 4}},
		{"Input.imeSetComposition", map[string]any{"text": "日本語", "selectionStart": 3, "selectionEnd": 3}},
		{"Input.insertText", map[string]any{"text": "日本語"}},
		key("rawKeyDown", "Backspace", 8, ""),
		key("keyUp", "Backspace", 8, ""),
		key("keyDown", "Enter", 13, "\r"),
		key("keyUp", "Enter", 13, ""),
		// code 付きのキー（2026-12-14 の実機確認で、iOS の英字キーボードは code を付けていた）。押下・解放とも KEY で送り、
		// 既定の文字入力は止める（TEXT との二重送信にならない）
		{"Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "z", "code": "KeyZ", "text": "z", "unmodifiedText": "z", "windowsVirtualKeyCode": 90, "nativeVirtualKeyCode": 90}},
		{"Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "z", "code": "KeyZ", "windowsVirtualKeyCode": 90, "nativeVirtualKeyCode": 90}},
	}
	for _, st := range steps {
		if _, err := cdp.call(ctx, st.method, st.params); err != nil {
			return fmt.Errorf("%s: %w", st.method, err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	for _, c := range []struct {
		text   string
		before bool
	}{{"かな", true}, {"カナ", false}} {
		if _, err := evaluate(ctx, cdp, safariComposition(c.text, c.before)); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
	}
	if _, err := evaluate(ctx, cdp, orphanKeyup); err != nil {
		return err
	}
	return expect(ctx, lines, textChecks)
}

// runKeyField は、キー入力として送る欄に文字を入れて送信し、KEY だけで届くこと、送信の後に欄が空になること、
// 入力できない文字を含むと何も送らないことを確かめる。欄に入れるのは Input.insertText（ソフトウェアキーボード相当）
func runKeyField(ctx context.Context, cdp *client, lines <-chan string) error {
	// 鍵入力の欄は HUD の詳細にある。閉じていれば「詳細」のボタンで開く
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	submit := func(text string) error {
		if _, err := evaluate(ctx, cdp, `document.getElementById('kf-input').focus()`); err != nil {
			return err
		}
		if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": text}); err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `document.getElementById('kf-input').value.length`)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(len([]rune(text))) {
			return fmt.Errorf("鍵入力の欄に文字が入っていません（長さ %s）", v)
		}
		_, err = evaluate(ctx, cdp, `document.getElementById('kf').requestSubmit()`)
		return err
	}
	cleared := func() error {
		v, err := evaluate(ctx, cdp, `document.getElementById('kf-input').value`)
		if err != nil {
			return err
		}
		if v != "" {
			return errors.New("送信の後に鍵入力の欄が消去されていません")
		}
		fmt.Println("  ✔ [鍵入力] 送信の後に欄が消去された")
		return nil
	}
	allowShiftUp = true
	defer func() { allowShiftUp = false }()
	// 入力できない文字を含むものを先に送る（最後に有効な入力を送っておくと、続く TERM の確認で、ゲートウェイが
	// 押下の後の release_all を送る状態になる）
	if err := submit("xあ"); err != nil {
		return err
	}
	if err := cleared(); err != nil {
		return err
	}
	if err := expect(ctx, lines, keyFieldInvalid); err != nil {
		return err
	}
	if err := submit("aB@:_"); err != nil {
		return err
	}
	if err := cleared(); err != nil {
		return err
	}
	return expect(ctx, lines, keyFieldChecks)
}

func evaluate(ctx context.Context, cdp *client, expr string) (string, error) {
	r, err := cdp.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
	if err != nil {
		return "", err
	}
	var v struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		ExceptionDetails any `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(r, &v); err != nil {
		return "", err
	}
	if v.ExceptionDetails != nil {
		return "", fmt.Errorf("評価に失敗: %v", v.ExceptionDetails)
	}
	return fmt.Sprint(v.Result.Value), nil
}

// expect はコンソールの行を読み、すべての条件が満たされるまで待つ。
func expect(ctx context.Context, lines <-chan string, cs []check) error {
	done := make([]bool, len(cs))
	remaining := len(cs)
	for remaining > 0 {
		select {
		case <-ctx.Done():
			var missing []string
			for i, ok := range done {
				if !ok {
					missing = append(missing, cs[i].name)
				}
			}
			return fmt.Errorf("時間内に確認できなかった項目: %s", strings.Join(missing, "、"))
		case l := <-lines:
			fmt.Println(l)
			if strings.HasPrefix(l, "SELFTEST auth failed") {
				return errors.New(l)
			}
			for _, f := range forbidden {
				if allowShiftUp && strings.Contains(f.name, "ShiftLeft") {
					continue
				}
				if f.re.MatchString(l) {
					return fmt.Errorf("%s: %s", f.name, l)
				}
			}
			for i, ch := range cs {
				if !done[i] && ch.re.MatchString(l) {
					done[i] = true
					remaining--
					fmt.Printf("  ✔ %s\n", ch.name)
				}
			}
		}
	}
	return nil
}

func waitPort(ctx context.Context, path string) (int, error) {
	for {
		if b, err := os.ReadFile(path); err == nil {
			first, _, _ := strings.Cut(string(b), "\n")
			if p, err := strconv.Atoi(strings.TrimSpace(first)); err == nil {
				return p, nil
			}
		}
		select {
		case <-ctx.Done():
			return 0, errors.New("Chrome の DevTools ポートが分かりません")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func pageTarget(ctx context.Context, port int) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/json/list", port), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var targets []struct {
		Type string `json:"type"`
		WS   string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return "", err
	}
	for _, t := range targets {
		if t.Type == "page" && t.WS != "" {
			return t.WS, nil
		}
	}
	return "", errors.New("ページのターゲットがありません")
}

type client struct {
	c       *websocket.Conn
	mu      sync.Mutex
	nextID  int
	pending map[int]chan json.RawMessage
}

type cdpMsg struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (cl *client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	cl.mu.Lock()
	cl.nextID++
	id := cl.nextID
	ch := make(chan json.RawMessage, 1)
	cl.pending[id] = ch
	cl.mu.Unlock()
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	b, _ := json.Marshal(msg)
	if err := cl.c.Write(ctx, websocket.MessageText, b); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		var m cdpMsg
		_ = json.Unmarshal(r, &m)
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (cl *client) readLoop(ctx context.Context, lines chan<- string) {
	for {
		_, b, err := cl.c.Read(ctx)
		if err != nil {
			return
		}
		var m cdpMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.ID != 0 {
			cl.mu.Lock()
			ch := cl.pending[m.ID]
			delete(cl.pending, m.ID)
			cl.mu.Unlock()
			if ch != nil {
				ch <- b
			}
			continue
		}
		switch m.Method {
		case "Runtime.consoleAPICalled":
			var p struct {
				Args []struct {
					Value any `json:"value"`
				} `json:"args"`
			}
			_ = json.Unmarshal(m.Params, &p)
			var parts []string
			for _, a := range p.Args {
				parts = append(parts, fmt.Sprint(a.Value))
			}
			lines <- strings.Join(parts, " ")
		case "Runtime.exceptionThrown":
			lines <- "例外: " + string(m.Params)
		}
	}
}

// genCert は直接 TLS の確認用に、自己署名の証明書（fullchain.pem）と鍵（privkey.pem）を dir に作る。
// 置き換えは本番の取り決めと同じく、同じディレクトリ内の一時ファイルからの rename で、鍵 → 証明書の順に行う
// （-key-only / -cert-from で、更新の途中の状態も作れる）。
// 標準出力に、公開鍵の SHA-256（base64。Chrome の --ignore-certificate-errors-spki-list と curl の --pinnedpubkey 用）を出す。
func genCert(args []string) int {
	fs := flag.NewFlagSet("gencert", flag.ExitOnError)
	dir := fs.String("dir", "", "出力先のディレクトリ")
	name := fs.String("name", "", "証明書の名前（ワイルドカード可。例: *.rd.y2-selftest.test）")
	serial := fs.Int64("serial", 1, "シリアル番号（更新の確認で区別するため）")
	stage := fs.String("stage", "", "空なら鍵と証明書の両方、key なら鍵だけ（新しい組を作り、証明書は stage-cert で置く）、cert なら残りの証明書だけを置く")
	_ = fs.Parse(args)
	if *dir == "" || *name == "" {
		fs.Usage()
		return 2
	}
	pending := filepath.Join(*dir, ".pending-cert.pem")
	if *stage == "cert" {
		if err := os.Rename(pending, filepath.Join(*dir, "fullchain.pem")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	certPEM, keyPEM, spki, err := makeSelfSigned(*name, *serial)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	place := func(path string, data []byte, mode os.FileMode) error {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, mode); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	if err := place(filepath.Join(*dir, "privkey.pem"), keyPEM, 0o640); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	certPath := filepath.Join(*dir, "fullchain.pem")
	if *stage == "key" {
		certPath = pending
	}
	if err := place(certPath, certPEM, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(spki)
	return 0
}
