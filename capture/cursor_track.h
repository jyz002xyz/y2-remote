/* カーソルの状態の追跡と、親（helper）へ送るメッセージの組み立て（y2-capture 段階 1。2026-12-15）。
 *
 * PipeWire のバッファごとに y2_cursor_parse の結果を渡すと、前回から変わったときだけメッセージを作る（同じ内容は間引く）：
 *   - 形（SHAPE）：まだ送っていない形になったときだけ、画像ごと送る。以後は番号（内容から作る 32 ビットの識別子）だけ
 *   - 状態（STATE）：表示の有無・形の番号・位置のどれかが変わったとき
 * メッセージの形（すべてリトルエンディアン。cursor_proto.md と helper-linux/internal/capture を参照）：
 *   ヘッダ 8 バイト：u32 種類、u32 本体の長さ
 *   FORMAT（1）：u32 幅、u32 高さ（ストリームの画素）
 *   SHAPE（2）：u32 番号、u16 幅、u16 高さ、u16 ホットスポット x、u16 ホットスポット y、幅×高さ×4 バイトの RGBA（乗算済み、詰めた行）
 *   STATE（3）：u32 表示（0＝描かない、1＝描く）、u32 形の番号（0＝まだ形がない）、i32 x、i32 y
 */
#ifndef Y2_CURSOR_TRACK_H
#define Y2_CURSOR_TRACK_H

#include <stddef.h>
#include <stdint.h>

#include "cursor_meta.h"

#define Y2_MSG_FORMAT 1u
#define Y2_MSG_SHAPE 2u
#define Y2_MSG_STATE 3u
#define Y2_MSG_HEADER 8u
#define Y2_SHAPE_HEADER 12u
/* 1 メッセージの最大の長さ（SHAPE の 384×384） */
#define Y2_MSG_MAX (Y2_MSG_HEADER + Y2_SHAPE_HEADER + Y2_CURSOR_MAX_W * Y2_CURSOR_MAX_H * 4u)
/* 送った形を覚えておく数（超えたら古いものから忘れ、次に出たらもう一度送る） */
#define Y2_SENT_SHAPES 64

struct y2_track {
	int visible;          /* 最後に送った表示の有無 */
	uint32_t shape_id;    /* 現在の形の番号（0＝まだない） */
	int32_t x, y;         /* 最後に送った位置 */
	int state_sent;       /* STATE を 1 回以上送った */
	uint32_t last_state_shape; /* 最後に送った STATE の形の番号 */
	uint32_t sent[Y2_SENT_SHAPES];
	unsigned nsent, next; /* sent の数と、次に上書きする位置 */
	/* 現在の形の画像（合成用。詰めた行の RGBA 乗算済み） */
	uint8_t img[Y2_CURSOR_MAX_W * Y2_CURSOR_MAX_H * 4];
	uint32_t img_w, img_h;
	int32_t hot_x, hot_y;
};

/* 送り先。msg は len バイトのメッセージ全体（ヘッダを含む）。0 以外を返すと失敗 */
typedef int (*y2_emit_fn)(void *ctx, const uint8_t *msg, size_t len);

void y2_track_init(struct y2_track *t);

/* 形の番号（画像・大きさ・ホットスポットから作る。0 にはならない） */
uint32_t y2_shape_id(const struct y2_cursor *c);

/* kind と c（y2_cursor_parse の結果）で状態を進め、要るメッセージを emit で送る。
 * buf は Y2_MSG_MAX バイト以上の作業領域。戻り値は送ったメッセージの数（失敗は -1）。INVALID は何もしない */
int y2_track_update(struct y2_track *t, enum y2_cursor_kind kind, const struct y2_cursor *c, uint8_t *buf,
		    y2_emit_fn emit, void *ctx);

/* 次の update で、今の形と状態をもう一度送らせる（送った形の記録も消す） */
void y2_track_reset_sent(struct y2_track *t);

/* 今の形（あれば）と状態を、間引かずにもう一度送る（新しいクライアントの接続のとき）。戻り値は送った数（失敗は -1） */
int y2_track_resend(struct y2_track *t, uint8_t *buf, y2_emit_fn emit, void *ctx);

/* FORMAT のメッセージを buf に作る。戻り値は長さ */
size_t y2_msg_format(uint8_t *buf, uint32_t w, uint32_t h);

#endif
