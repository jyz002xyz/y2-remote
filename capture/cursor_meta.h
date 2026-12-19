/* PipeWire のカーソルのメタデータ（SPA_META_Cursor）を検証して読む（y2-capture の段階 0。2026-12-15）。
 *
 * PipeWire（Mutter）から受け取るメタデータは信頼しない：長さ・オフセット・大きさ・ストライドを、上限と整合性を
 * 確かめてから使う。範囲外なら Y2_CURSOR_INVALID を返し、呼び出し側はそのフレームのカーソルの情報を捨ててログに残す。
 * この部分は PipeWire に依存しない（構造体の定義だけを使う）ので、単体テストと fuzz の対象にする。 */
#ifndef Y2_CURSOR_META_H
#define Y2_CURSOR_META_H

#include <stddef.h>
#include <stdint.h>

/* カーソルの画像の上限（Mutter は 384×384 までを求める。CURSOR_META_SIZE(384, 384)） */
#define Y2_CURSOR_MAX_W 384u
#define Y2_CURSOR_MAX_H 384u
/* メタデータ全体の長さの上限（カーソルの構造体＋画像の構造体＋画像。余裕を見て 1 MiB） */
#define Y2_CURSOR_META_MAX (1u << 20)
/* 位置の絶対値の上限（ストリームの座標。画面外の大きな値は異常とみなす） */
#define Y2_CURSOR_POS_MAX 65536

enum y2_cursor_kind {
	Y2_CURSOR_INVALID = -1, /* 範囲外・不整合（捨てる） */
	Y2_CURSOR_HIDDEN = 0,   /* id 0：カーソルが画面の外か非表示（新しい情報なし） */
	Y2_CURSOR_POSITION,     /* 位置だけ（形は前のまま） */
	Y2_CURSOR_SHAPE,        /* 位置と、新しい形の画像 */
	Y2_CURSOR_EMPTY_SHAPE,  /* 位置と、空の形（画像なし＝見えないカーソル） */
};

struct y2_cursor {
	uint32_t id;
	int32_t x, y;           /* ストリームの画素の座標 */
	int32_t hot_x, hot_y;   /* 形の画像の中のホットスポット（SHAPE のときだけ意味がある） */
	uint32_t format;        /* enum spa_video_format（SHAPE のとき） */
	uint32_t width, height; /* 画像の大きさ（SHAPE のとき） */
	uint32_t stride;        /* 1 行のバイト数（SHAPE のとき。width * 4 以上） */
	const uint8_t *pixels;  /* 画像の先頭（SHAPE のとき。meta の中を指す。height 行 × stride） */
};

/* meta_data・meta_size（spa_meta の data と size）を検証して out に入れる。why には INVALID の理由（静的な文字列）を入れる。 */
enum y2_cursor_kind y2_cursor_parse(const void *meta_data, uint32_t meta_size, struct y2_cursor *out, const char **why);

/* 画像の内容のハッシュ（FNV-1a 64 ビット。行ごとに width * 4 バイト。行の詰め物は含めない） */
uint64_t y2_cursor_hash(const struct y2_cursor *c);

/* 乗算済みのアルファか（すべての画素で、色の成分 <= アルファ）。RGBA・BGRA・ARGB・ABGR のアルファの位置に従う */
int y2_cursor_premultiplied(const struct y2_cursor *c);

#endif
