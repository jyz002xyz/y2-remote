package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

// 日本語入力（2026-12-19 追加）：入力欄の位置（案 B）、変換中の文字の表示と消去（案 A）、
// ホストの入力ソースを戻したときの知らせ（接続ごとに一度だけ）。PC の Chrome 相当（マウス）のページで確かめる。
// モックヘルパーは -ime-reverted で、IBus 方式の確定文字列を受けるたびに ime_reverted を送る

type rect struct{ L, T, R, B float64 }

func (r rect) String() string { return fmt.Sprintf("(%.0f,%.0f)-(%.0f,%.0f)", r.L, r.T, r.R, r.B) }

func (r rect) overlaps(o rect) bool { return r.L < o.R && o.L < r.R && r.T < o.B && o.T < r.B }

// dist は、点 (x, y) から矩形までの距離（中なら 0）
func (r rect) dist(x, y float64) float64 {
	dx := math.Max(0, math.Max(r.L-x, x-r.R))
	dy := math.Max(0, math.Max(r.T-y, y-r.B))
	return math.Hypot(dx, dy)
}

type imeGeom struct {
	Anchor  [2]float64 `json:"anchor"`
	Sink    rect       `json:"sink"`
	Preedit *rect      `json:"preedit"`
	Hud     rect       `json:"hud"`
	Bounds  rect       `json:"bounds"`
	Toast   bool       `json:"toast"`
}

func (r *rect) UnmarshalJSON(b []byte) error {
	var v struct{ L, T, R, B float64 }
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = rect(v)
	return nil
}

func imeGeomNow(ctx context.Context, cdp *client) (imeGeom, error) {
	var g imeGeom
	v, err := evaluate(ctx, cdp, `window.__y2SelftestIme()`)
	if err != nil {
		return g, err
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, fmt.Errorf("入力欄の位置を取得できません: %s", v)
	}
	pe := "なし"
	if g.Preedit != nil {
		pe = g.Preedit.String()
	}
	fmt.Printf("  入力欄: 基準 (%.0f,%.0f)、入力欄 %s、変換中の文字 %s、HUD %s、範囲 %s\n", g.Anchor[0], g.Anchor[1], g.Sink, pe, g.Hud, g.Bounds)
	return g, nil
}

// checkPlacement は、変換中の文字の枠が見えていて、画面の中にあり、HUD と重ならず、入力欄と同じ位置で、
// 基準の点の近く（maxDist 以内）にあることを確かめる。
func checkPlacement(g imeGeom, name string, maxDist float64) error {
	p := g.Preedit
	if p == nil {
		return fmt.Errorf("%s: 変換中の文字が見えていません", name)
	}
	const tol = 0.5
	if p.L < g.Bounds.L-tol || p.T < g.Bounds.T-tol || p.R > g.Bounds.R+tol || p.B > g.Bounds.B+tol {
		return fmt.Errorf("%s: 変換中の文字 %s が画面の範囲 %s の外に出ています", name, p, g.Bounds)
	}
	if p.overlaps(g.Hud) {
		return fmt.Errorf("%s: 変換中の文字 %s が HUD %s と重なっています", name, p, g.Hud)
	}
	if g.Sink.overlaps(g.Hud) || g.Sink.T < g.Bounds.T-tol || g.Sink.B > g.Bounds.B+tol {
		return fmt.Errorf("%s: 入力欄 %s が HUD %s と重なるか、画面の外です", name, g.Sink, g.Hud)
	}
	if math.Abs(g.Sink.T-p.T) > 1 {
		return fmt.Errorf("%s: 入力欄 %s と変換中の文字 %s の高さがそろっていません", name, g.Sink, p)
	}
	if d := p.dist(g.Anchor[0], g.Anchor[1]); d > maxDist {
		return fmt.Errorf("%s: 変換中の文字 %s が基準の点 (%.0f,%.0f) から %.0f px 離れています", name, p, g.Anchor[0], g.Anchor[1], d)
	}
	fmt.Printf("  ✔ %s\n", name)
	return nil
}

func mouseAt(ctx context.Context, cdp *client, typ string, x, y float64, buttons int) error {
	p := map[string]any{"type": typ, "x": x, "y": y, "buttons": buttons}
	if typ != "mouseMoved" {
		p["button"], p["clickCount"] = "left", 1
	} else if buttons != 0 {
		p["button"] = "left"
	}
	_, err := cdp.call(ctx, "Input.dispatchMouseEvent", p)
	return err
}

// clickVideo は、映像の正規化座標 (nx, ny) をマウスでクリックする（入力欄にフォーカスし、基準の点になる）。
func clickVideo(ctx context.Context, cdp *client, nx, ny float64) error {
	x, y, err := videoPoint(ctx, cdp, nx, ny)
	if err != nil {
		return err
	}
	return clickAt(ctx, cdp, x, y)
}

func clickAt(ctx context.Context, cdp *client, x, y float64) error {
	for _, s := range []struct {
		typ string
		b   int
	}{{"mouseMoved", 0}, {"mousePressed", 1}, {"mouseReleased", 0}} {
		if err := mouseAt(ctx, cdp, s.typ, x, y, s.b); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
	}
	time.Sleep(120 * time.Millisecond) // requestAnimationFrame で置き直すのを待つ
	return nil
}

// dragGripMouse は、HUD の取っ手をマウスでつかみ、取っ手の中心が (x, y) に来るように動かして離す。
func dragGripMouse(ctx context.Context, cdp *client, x, y float64) error {
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if err := mouseAt(ctx, cdp, "mouseMoved", b.GripX, b.GripY, 0); err != nil {
		return err
	}
	if err := mouseAt(ctx, cdp, "mousePressed", b.GripX, b.GripY, 1); err != nil {
		return err
	}
	for i := 1; i <= 10; i++ {
		time.Sleep(20 * time.Millisecond)
		f := float64(i) / 10
		if err := mouseAt(ctx, cdp, "mouseMoved", b.GripX+(x-b.GripX)*f, b.GripY+(y-b.GripY)*f, 1); err != nil {
			return err
		}
	}
	if err := mouseAt(ctx, cdp, "mouseReleased", x, y, 0); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return nil
}

var (
	reCompose     = regexp.MustCompile(`^SELFTEST ime preedit len=4$`)
	rePreeditGone = regexp.MustCompile(`^SELFTEST ime preedit hidden$`)
	reNoticeShown = regexp.MustCompile(`^SELFTEST notice ime shown$`)
)

// compose は、入力欄で「にほんご」を変換中にし、変換中の文字が出たことを確かめて、位置を返す。
func compose(ctx context.Context, cdp *client, lines <-chan string, name string) (imeGeom, error) {
	if _, err := cdp.call(ctx, "Input.imeSetComposition", map[string]any{"text": "にほんご", "selectionStart": 4, "selectionEnd": 4}); err != nil {
		return imeGeom{}, err
	}
	if err := expect(ctx, lines, []check{{name + "：変換中の文字（4 文字）を出した", reCompose}}); err != nil {
		return imeGeom{}, err
	}
	time.Sleep(50 * time.Millisecond)
	return imeGeomNow(ctx, cdp)
}

// commit は、変換を確定し、変換中の文字が消え、確定文字列がモックに届いたことを確かめる。
func commit(ctx context.Context, cdp *client, lines <-chan string, name string) error {
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "日本語"}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{name + "：確定で変換中の文字を消した", rePreeditGone},
		{name + "：確定文字列がモックに届いた", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語"`)},
	}); err != nil {
		return err
	}
	g, err := imeGeomNow(ctx, cdp)
	if err != nil {
		return err
	}
	if g.Preedit != nil {
		return fmt.Errorf("%s：確定の後も変換中の文字が見えています", name)
	}
	return nil
}

func runIME(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- 日本語入力（入力欄の位置・変換中の文字・知らせ）")
	// 知らせは接続ごとに一度だけ：「再接続」で新しい接続にして（確定文字列の入れ方は IBus に戻る）、2 回確定する
	if _, err := evaluate(ctx, cdp, `document.getElementById('reconnect').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[日本語] 再接続した", regexp.MustCompile(`^SELFTEST state=connected$`)},
		{"[日本語] 新しい接続で IBus 方式に戻った", regexp.MustCompile(`^SELFTEST text_method ibus `)},
		{"[日本語] input チャネルが開いた", regexp.MustCompile(`^SELFTEST channel open input$`)},
	}); err != nil {
		return err
	}
	// 新しい接続でも、ページの自己テスト（runSelftest）がもう一度走る：IBus 方式の確定文字列（ここで知らせが一度出る）、
	// クリップボード方式への切り替え、カーソルの描き方の往復（合成のマウスの移動）。終わるのを待ってから始める
	if err := expect(ctx, lines, []check{
		{"[日本語] 映像を受信した", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*size=1280x720`)},
		{"[知らせ] 新しい接続で、ホストの入力ソースを戻したときに知らせを出した", reNoticeShown},
		{"[日本語] ページの自己テストがクリップボード方式に切り替えた", regexp.MustCompile(`^SELFTEST text_method clipboard `)},
		{"[日本語] ページの自己テストのカーソルの往復が終わった", regexp.MustCompile(`^SELFTEST cursor restored `)},
	}); err != nil {
		return err
	}
	shownAt := time.Now()
	if g, err := imeGeomNow(ctx, cdp); err != nil {
		return err
	} else if !g.Toast {
		return fmt.Errorf("[知らせ] 知らせが見えていません")
	}
	// IBus 方式に戻す（モックは IBus 方式の確定文字列にだけ ime_reverted を返す）
	if _, err := evaluate(ctx, cdp, `document.getElementById('tm-toggle').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[日本語] IBus 方式に戻した", regexp.MustCompile(`^SELFTEST text_method ibus `)}}); err != nil {
		return err
	}

	// 1. 等倍：クリックした位置の下に、変換中の文字を出す。確定で消える
	if err := clickVideo(ctx, cdp, 0.3, 0.4); err != nil {
		return err
	}
	g, err := compose(ctx, cdp, lines, "[日本語] 等倍")
	if err != nil {
		return err
	}
	if err := checkPlacement(g, "[日本語] 等倍：クリックした位置の近くに、画面の中で HUD と重ならずに出た", 12); err != nil {
		return err
	}
	if g.Preedit.T < g.Anchor[1] {
		return fmt.Errorf("[日本語] 等倍：余白があるのに基準の点の上に出ました")
	}
	if err := commit(ctx, cdp, lines, "[日本語] 等倍"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[知らせ] 同じ接続の 2 回目は出さなかった", regexp.MustCompile(`^SELFTEST notice ime ignored$`)}}); err != nil {
		return err
	}

	// 2. 拡大（2 倍、右下へ寄せた表示）：拡大した映像の上のクリックした位置の近くに出る。同じ接続の 2 回目の知らせは出さない
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestView(2, -200, -150)`); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	if err := clickVideo(ctx, cdp, 0.45, 0.5); err != nil {
		return err
	}
	if g, err = compose(ctx, cdp, lines, "[日本語] 拡大中"); err != nil {
		return err
	}
	if err := checkPlacement(g, "[日本語] 拡大中：拡大した映像のクリックした位置の近くに出た", 12); err != nil {
		return err
	}
	if err := commit(ctx, cdp, lines, "[日本語] 拡大中"); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestView(1, 0, 0)`); err != nil {
		return err
	}

	// 3. HUD を画面の中ほどに動かし、HUD のすぐ上をクリックする：下に出すと HUD と重なるので、上に出す
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if err := dragGripMouse(ctx, cdp, b.W/2, b.H/2); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "free" {
		return fmt.Errorf("[日本語] HUD を動かせませんでした（%s）", b.Layout)
	}
	if err := clickAt(ctx, cdp, b.L+20, b.T-4); err != nil {
		return err
	}
	if g, err = compose(ctx, cdp, lines, "[日本語] HUD を動かした後"); err != nil {
		return err
	}
	if err := checkPlacement(g, "[日本語] HUD を動かした後：HUD と重ならずに出た", 12); err != nil {
		return err
	}
	if g.Preedit.B > g.Anchor[1] {
		return fmt.Errorf("[日本語] HUD を動かした後：下に出すと HUD と重なるのに、基準の点の上に出ていません")
	}
	fmt.Println("  ✔ [日本語] HUD を動かした後：下に出すと HUD と重なるので、基準の点の上に出した")
	if err := commit(ctx, cdp, lines, "[日本語] HUD を動かした後"); err != nil {
		return err
	}
	// 変換中に HUD を動かして重ねても、置き直す（枠を HUD の外へ）ことは求めない。HUD の位置を自動に戻す
	if _, err := evaluate(ctx, cdp, `document.getElementById('hud-reset').click(), 'ok'`); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)

	// 4. 画面の右下の隅をクリックする：画面の外に出ない
	if err := clickVideo(ctx, cdp, 0.995, 0.995); err != nil {
		return err
	}
	if g, err = compose(ctx, cdp, lines, "[日本語] 右下の隅"); err != nil {
		return err
	}
	if err := checkPlacement(g, "[日本語] 右下の隅：画面の外に出ず、HUD とも重ならない", 200); err != nil {
		return err
	}
	if err := commit(ctx, cdp, lines, "[日本語] 右下の隅"); err != nil {
		return err
	}

	// 知らせは数秒で消える（表示の状態を問い合わせる。行は途中の確認で読み捨てられうるため）
	for {
		v, err := evaluate(ctx, cdp, `document.getElementById('toast').hidden`)
		if err != nil {
			return err
		}
		if v == "true" {
			break
		}
		if time.Since(shownAt) > 10*time.Second {
			return fmt.Errorf("[知らせ] 10 秒たっても消えません")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// 表示の長さはページの時計で測る（shownAt は後に続く処理を待ってから記録するので、遅い環境では実際より短く出る）
	v, err := evaluate(ctx, cdp, `String(Math.round(performance.now() - Number(document.getElementById('toast').dataset.shownAt)))`)
	if err != nil {
		return err
	}
	ms, err := strconv.Atoi(v)
	if err != nil {
		return fmt.Errorf("[知らせ] 表示の長さを読めません: %q", v)
	}
	if ms < 3000 {
		return fmt.Errorf("[知らせ] すぐに消えました（%.1f 秒）", float64(ms)/1000)
	} else {
		fmt.Printf("  ✔ [知らせ] 数秒で消えた（ページの時計で、出してから約 %.0f 秒以内）\n", float64(ms)/1000)
	}
	return expectNone(ctx, lines, "[知らせ] 同じ接続で知らせを出し直さない", reNoticeShown, 300*time.Millisecond)
}

// runIdle は、無操作の切断を確かめる（ゲートウェイは -idle-timeout を短くして起動する）。入力はポインタの移動だけ：
//  1. 予告（残り時間つき）が出る
//  2. 予告の間にマウスを動かすと、予告が消える（時間が延びる）
//  3. 操作しなければ、もう一度予告が出て、切断される。自動では再接続しない
//
// idleNoInput（-idle-no-input）のときは 2 を省き、入力を一切送らない（実際の helper-linux での確認用）
func runIdle(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- 無操作の切断")
	reWarn := regexp.MustCompile(`^SELFTEST idle warning remaining=[1-9][0-9]*$`)
	if err := expect(ctx, lines, []check{{"[無操作] 切る前に予告を出した（残り時間つき）", reWarn}}); err != nil {
		return err
	}
	shown, err := evaluate(ctx, cdp, `(() => { const e = document.getElementById('idle-warn'); return e.hidden ? 'hidden' : e.textContent; })()`)
	if err != nil {
		return err
	}
	fmt.Println("  予告の表示: " + shown)
	if shown == "hidden" || !regexp.MustCompile(`あと [0-9]+ 秒で切断します`).MatchString(shown) {
		return fmt.Errorf("[無操作] 予告が見えていません: %s", shown)
	}
	t0 := time.Now()
	final := []check{{"[無操作] 切断された", regexp.MustCompile(`^SELFTEST idle disconnected$`)}}
	if !idleNoInput {
		x, y, err := videoPoint(ctx, cdp, 0.5, 0.5)
		if err != nil {
			return err
		}
		if err := mouseAt(ctx, cdp, "mouseMoved", x, y, 0); err != nil {
			return err
		}
		if err := mouseAt(ctx, cdp, "mouseMoved", x+10, y+5, 0); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[無操作] 予告の間にマウスを動かすと、予告を取り消した", regexp.MustCompile(`^SELFTEST idle cleared$`)}}); err != nil {
			return err
		}
		t0 = time.Now()
		final = append([]check{{"[無操作] 操作がないまま、もう一度予告を出した", reWarn}}, final...)
	}
	if err := expect(ctx, lines, final); err != nil {
		return err
	}
	fmt.Printf("  %sから切断まで %.1f 秒\n", map[bool]string{true: "予告", false: "マウスの移動"}[idleNoInput], time.Since(t0).Seconds())
	status, err := evaluate(ctx, cdp, `document.getElementById('st-conn').textContent`)
	if err != nil {
		return err
	}
	fmt.Println("  接続の状態の表示: " + status)
	if !regexp.MustCompile(`操作がなかったため切断しました`).MatchString(status) {
		return fmt.Errorf("[無操作] 切断の理由が表示されていません: %s", status)
	}
	return expectNone(ctx, lines, "[無操作] 自動では再接続しない", regexp.MustCompile(`^SELFTEST (state=connecting|state=connected|channel open)`), 4*time.Second)
}
