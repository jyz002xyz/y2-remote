/* PipeWire のバッファの画素の領域を検証して、詰めた行に写す（y2-capture 段階 1。2026-12-15）。
 * PipeWire から受け取る値（offset・size・maxsize・stride）は信頼せず、上限と整合性を確かめてから使う。 */
#ifndef Y2_FRAME_H
#define Y2_FRAME_H

#include <stddef.h>
#include <stdint.h>

#define Y2_FRAME_MAX_W 8192u
#define Y2_FRAME_MAX_H 8192u

enum y2_frame_kind {
	Y2_FRAME_INVALID = -1, /* 不整合（捨てる） */
	Y2_FRAME_EMPTY = 0,    /* 画素なし（size 0 か CORRUPTED。カーソルだけの更新） */
	Y2_FRAME_OK = 1,       /* 画素あり */
};

struct y2_frame_src {
	const uint8_t *data; /* 写像した領域の先頭（spa_data.data） */
	uint32_t maxsize;    /* 領域の大きさ（spa_data.maxsize） */
	uint32_t offset;     /* chunk.offset */
	uint32_t size;       /* chunk.size */
	int32_t stride;      /* chunk.stride */
	uint32_t flags;      /* chunk.flags（1＝CORRUPTED） */
};

/* 検証する。w・h は取り決めた大きさ（1 画素 4 バイト）。OK なら *row_off に最初の行の位置（data からのバイト数）を入れる */
enum y2_frame_kind y2_frame_check(const struct y2_frame_src *s, uint32_t w, uint32_t h, size_t *row_off,
				  const char **why);

/* 検証済みの領域を dst（w*4*h バイト）に詰めた行で写す */
void y2_frame_copy(const struct y2_frame_src *s, size_t row_off, uint32_t w, uint32_t h, uint8_t *dst);

/* カーソルの合成（段階 4。2026-12-15）：frame（w×h、1 行 stride バイト、1 画素 4 バイト）に、RGBA 乗算済みの画像
 * img（iw×ih、詰めた行）を、左上 (x0, y0) に重ねる（src-over。はみ出した部分は切る）。
 * bgr が 0 以外なら frame は B,G,R,x の並び（BGRx・BGRA）、0 なら R,G,B,x。frame の 4 バイト目は変えない。
 * stride < w*4、大きさが上限を超える、などの不正な引数では何もしない */
/* 1 アクセスユニットの出力の頭（--framed。2026-12-16 案 R）：16 バイト。
 *   "Y2AU"（4 バイト）、長さ（u32、ビッグエンディアン）、PTS（u64、マイクロ秒、ビッグエンディアン。不明なら全ビット 1）
 * 親（helper-linux）は、頭の長さだけ読めば 1 つのアクセスユニットが確定する（次のアクセスユニットを待たない） */
#define Y2_AU_HEADER 16
#define Y2_AU_MAX (4u << 20) /* helper-linux の h264.MaxAU と同じ */
#define Y2_AU_PTS_NONE UINT64_MAX
/* 頭を out に書く。len が 0 か Y2_AU_MAX を超えるなら -1（書かない） */
int y2_au_header(uint8_t out[Y2_AU_HEADER], size_t len, uint64_t pts_us);

void y2_frame_blend(uint8_t *frame, uint32_t w, uint32_t h, size_t stride, int bgr, const uint8_t *img, uint32_t iw,
		    uint32_t ih, int64_t x0, int64_t y0);

#endif
