/* libFuzzer の対象（PipeWire から受け取るデータを扱う部分）。2026-12-15 の決定の安全対策。
 *   LLVMFuzzerTestOneInput の入力の先頭 1 バイトで対象を選ぶ：
 *     0：カーソルのメタデータ（y2_cursor_parse → y2_track_update。残りのバイトが meta の中身）
 *     1：画素の領域（y2_frame_check → y2_frame_copy。残りの先頭 24 バイトが offset・size・stride・flags・幅・高さ、
 *        その後ろが写像した領域）。写せたら、その時点の追跡の形（前の入力のカーソルで決まる）を、追跡の位置と、
 *        入力から作った位置に合成する（y2_frame_blend。段階 4）
 *   入力は、毎回ちょうどの長さで確保し直した領域に写してから渡す（はみ出しを AddressSanitizer が見つけられるように）。
 * clang の -fsanitize=fuzzer で作る（make fuzz）。clang がないときは fuzz_driver.c と gcc で、乱数の入力を流す（make fuzz-gcc）。 */
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#include "cursor_meta.h"
#include "cursor_track.h"
#include "frame.h"

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size);

static int null_emit(void *ctx, const uint8_t *msg, size_t len)
{
	size_t *total = ctx;
	/* 送るメッセージの全体を読む（範囲外を読めば AddressSanitizer が見つける） */
	for (size_t i = 0; i < len; i++)
		*total += msg[i];
	return 0;
}

static uint32_t rd32(const uint8_t *p)
{
	return (uint32_t)p[0] | (uint32_t)p[1] << 8 | (uint32_t)p[2] << 16 | (uint32_t)p[3] << 24;
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size)
{
	static struct y2_track t;
	static uint8_t *msgbuf;
	static int inited;
	if (!inited) {
		y2_track_init(&t);
		msgbuf = malloc(Y2_MSG_MAX);
		inited = 1;
	}
	if (size < 1)
		return 0;
	uint8_t which = data[0];
	data++;
	size--;
	if (which % 2 == 0) {
		if (size > Y2_CURSOR_META_MAX)
			return 0;
		uint8_t *m = malloc(size ? size : 1);
		memcpy(m, data, size);
		struct y2_cursor c;
		const char *why;
		enum y2_cursor_kind k = y2_cursor_parse(m, (uint32_t)size, &c, &why);
		size_t total = 0;
		y2_track_update(&t, k, &c, msgbuf, null_emit, &total);
		if (k == Y2_CURSOR_SHAPE)
			(void)y2_cursor_premultiplied(&c);
		if (which == 2)
			y2_track_resend(&t, msgbuf, null_emit, &total);
		free(m);
	} else {
		if (size < 24)
			return 0;
		struct y2_frame_src s = {.offset = rd32(data), .size = rd32(data + 4), .stride = (int32_t)rd32(data + 8),
					 .flags = rd32(data + 12) & 1u};
		uint32_t w = rd32(data + 16) % 512u, h = rd32(data + 20) % 512u;
		size_t n = size - 24;
		uint8_t *mem = malloc(n ? n : 1);
		memcpy(mem, data + 24, n);
		s.data = n ? mem : NULL;
		s.maxsize = (uint32_t)n;
		size_t off;
		const char *why;
		if (y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK) {
			uint8_t *dst = malloc((size_t)w * h * 4u);
			y2_frame_copy(&s, off, w, h, dst);
			if (t.img_w > 0 && t.img_h > 0) {
				int bgr = (which & 2) != 0;
				y2_frame_blend(dst, w, h, (size_t)w * 4u, bgr, t.img, t.img_w, t.img_h,
					       (int64_t)t.x - t.hot_x, (int64_t)t.y - t.hot_y);
				/* 重なる位置も試す（フレームの外側に形の大きさ分まで） */
				int64_t x0 = (int64_t)(rd32(data + 16) >> 9) % ((int64_t)w + 2 * t.img_w) - t.img_w;
				int64_t y0 = (int64_t)(rd32(data + 20) >> 9) % ((int64_t)h + 2 * t.img_h) - t.img_h;
				y2_frame_blend(dst, w, h, (size_t)w * 4u, bgr, t.img, t.img_w, t.img_h, x0, y0);
			}
			free(dst);
		}
		free(mem);
	}
	return 0;
}
