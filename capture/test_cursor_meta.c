/* cursor_meta.c の単体テスト（通常のビルドと、AddressSanitizer・UndefinedBehaviorSanitizer のビルドの両方で動かす）。 */
#include "cursor_meta.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <spa/buffer/meta.h>
#include <spa/param/video/raw.h>

static int failed;

#define CHECK(cond, ...)                                                                                               \
	do {                                                                                                           \
		if (!(cond)) {                                                                                         \
			failed++;                                                                                      \
			printf("✘ %s:%d: ", __FILE__, __LINE__);                                                       \
			printf(__VA_ARGS__);                                                                           \
			printf("\n");                                                                                  \
		}                                                                                                      \
	} while (0)

/* meta の領域を組み立てる（カーソル → 画像の構造体 → 画素）。戻り値は全体の長さ */
static uint32_t build(uint8_t *buf, size_t cap, uint32_t id, int32_t x, int32_t y, int32_t hx, int32_t hy,
		      uint32_t format, uint32_t w, uint32_t h, int32_t stride, int with_bitmap, int with_pixels)
{
	struct spa_meta_cursor mc = {0};
	struct spa_meta_bitmap mb = {0};
	uint32_t total = sizeof(mc);
	memset(buf, 0, cap);
	mc.id = id;
	mc.position.x = x;
	mc.position.y = y;
	mc.hotspot.x = hx;
	mc.hotspot.y = hy;
	if (with_bitmap) {
		mc.bitmap_offset = sizeof(mc);
		mb.format = format;
		mb.size.width = w;
		mb.size.height = h;
		mb.stride = stride;
		mb.offset = with_pixels ? sizeof(mb) : 0;
		memcpy(buf + sizeof(mc), &mb, sizeof(mb));
		total += sizeof(mb);
		if (with_pixels && stride > 0)
			total += (uint32_t)stride * h;
	}
	memcpy(buf, &mc, sizeof(mc));
	return total;
}

int main(void)
{
	size_t cap = Y2_CURSOR_META_MAX;
	uint8_t *buf = calloc(1, cap);
	struct y2_cursor c;
	const char *why;
	uint32_t n;

	/* 正常：2×2 の RGBA（乗算済み）、ホットスポット (1,1) */
	n = build(buf, cap, 1, 100, 200, 1, 1, SPA_VIDEO_FORMAT_RGBA, 2, 2, 8, 1, 1);
	uint8_t px[16] = {10, 20, 30, 40, 0, 0, 0, 0, 255, 255, 255, 255, 1, 2, 3, 4};
	memcpy(buf + sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap), px, sizeof(px));
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE, "正常な形 %s", why ? why : "");
	CHECK(c.x == 100 && c.y == 200 && c.hot_x == 1 && c.hot_y == 1 && c.width == 2 && c.height == 2 && c.stride == 8,
	      "正常な形の値");
	CHECK(y2_cursor_premultiplied(&c) == 1, "乗算済み");
	uint64_t h1 = y2_cursor_hash(&c);
	CHECK(h1 != 0 && h1 == y2_cursor_hash(&c), "ハッシュ");
	/* 行の詰め物（stride > width*4）はハッシュに含めない */
	n = build(buf, cap, 1, 100, 200, 1, 1, SPA_VIDEO_FORMAT_RGBA, 2, 2, 12, 1, 1);
	uint8_t *p = buf + sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap);
	memcpy(p, px, 8);
	memset(p + 8, 0xee, 4);
	memcpy(p + 12, px + 8, 8);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE && y2_cursor_hash(&c) == h1, "詰め物ありでも同じハッシュ");
	/* 乗算済みでない（色 > アルファ） */
	p[0] = 200;
	p[3] = 100;
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE && y2_cursor_premultiplied(&c) == 0, "乗算済みでない");

	/* 種類 */
	n = build(buf, cap, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_HIDDEN, "id 0 は HIDDEN");
	n = build(buf, cap, 1, 5, 6, 0, 0, 0, 0, 0, 0, 0, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_POSITION && c.x == 5 && c.y == 6, "位置だけ");
	n = build(buf, cap, 1, 5, 6, 0, 0, 0, 8, 8, 32, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_POSITION, "format 0 は位置だけ");
	n = build(buf, cap, 1, 5, 6, 0, 0, SPA_VIDEO_FORMAT_RGBA, 8, 8, 32, 1, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_EMPTY_SHAPE, "画像なしは空の形");

	/* 範囲外・不整合はすべて INVALID */
	CHECK(y2_cursor_parse(NULL, 100, &c, &why) == Y2_CURSOR_INVALID, "NULL");
	CHECK(y2_cursor_parse(buf, sizeof(struct spa_meta_cursor) - 1, &c, &why) == Y2_CURSOR_INVALID, "短すぎる");
	CHECK(y2_cursor_parse(buf, Y2_CURSOR_META_MAX + 1, &c, &why) == Y2_CURSOR_INVALID, "長すぎる");
	n = build(buf, cap, 1, 70000, 0, 0, 0, 0, 0, 0, 0, 0, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "位置が範囲外");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, 8, 1, 1);
	{
		struct spa_meta_cursor mc;
		uint32_t bad[] = {1, (uint32_t)sizeof(mc) - 1, n, n - (uint32_t)sizeof(struct spa_meta_bitmap) + 1, UINT32_MAX};
		for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++) {
			memcpy(&mc, buf, sizeof(mc));
			mc.bitmap_offset = bad[i];
			memcpy(buf, &mc, sizeof(mc));
			CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "bitmap_offset %u", bad[i]);
		}
	}
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBx, 2, 2, 8, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "アルファのない形式");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 385, 2, 385 * 4, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "幅が上限を超える");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 0, 8, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "高さ 0");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, 7, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "ストライドが 1 行より短い");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, -8, 1, 1);
	CHECK(y2_cursor_parse(buf, n + 16, &c, &why) == Y2_CURSOR_INVALID, "負のストライド");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 64, 64, 256, 1, 1);
	CHECK(y2_cursor_parse(buf, n - 1, &c, &why) == Y2_CURSOR_INVALID, "画像が 1 バイトはみ出す");
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE, "ちょうど収まる");
	n = build(buf, cap, 1, 1, 1, 65, 0, SPA_VIDEO_FORMAT_RGBA, 64, 64, 256, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "ホットスポットが画像の外");
	n = build(buf, cap, 1, 1, 1, -1, 0, SPA_VIDEO_FORMAT_RGBA, 64, 64, 256, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "負のホットスポット");
	{
		/* 画像のオフセットが構造体より小さい・巨大 */
		n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, 8, 1, 1);
		struct spa_meta_bitmap mb;
		uint8_t *bp = buf + sizeof(struct spa_meta_cursor);
		uint32_t bad[] = {1, (uint32_t)sizeof(mb) - 1, UINT32_MAX, UINT32_MAX - 4};
		for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++) {
			memcpy(&mb, bp, sizeof(mb));
			mb.offset = bad[i];
			memcpy(bp, &mb, sizeof(mb));
			CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "画像のオフセット %u", bad[i]);
		}
	}

	/* 簡易の fuzz：正しい形の領域のバイトを乱数で書き換え、範囲外を読まないこと（サニタイザのビルドで意味を持つ）。
	 * 解析の対象は、毎回ちょうどの長さで確保した領域（はみ出しを AddressSanitizer が見つけられるように） */
	uint32_t seed = 12345;
	int kinds[5] = {0};
	for (int iter = 0; iter < 200000; iter++) {
		uint32_t w = 1 + (seed % 64), hh = 1 + ((seed >> 8) % 64);
		n = build(buf, cap, 1, 10, 10, 0, 0, SPA_VIDEO_FORMAT_BGRA, w, hh, (int32_t)(w * 4), 1, 1);
		for (int k = 0; k < 3; k++) {
			seed = seed * 1103515245u + 12345u;
			uint32_t pos = (seed >> 4) % (uint32_t)(sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap));
			seed = seed * 1103515245u + 12345u;
			buf[pos] = (uint8_t)(seed >> 16);
		}
		seed = seed * 1103515245u + 12345u;
		uint32_t len = n - (seed % 3 == 0 ? (seed >> 8) % (n + 1) : 0);
		uint8_t *exact = malloc(len ? len : 1);
		memcpy(exact, buf, len);
		enum y2_cursor_kind k = y2_cursor_parse(exact, len, &c, &why);
		if (k == Y2_CURSOR_SHAPE) {
			(void)y2_cursor_hash(&c);
			(void)y2_cursor_premultiplied(&c);
		}
		kinds[k + 1]++;
		free(exact);
	}
	printf("fuzz（200000 回）：INVALID %d、HIDDEN %d、POSITION %d、SHAPE %d、EMPTY %d\n", kinds[0], kinds[1], kinds[2],
	       kinds[3], kinds[4]);
	free(buf);
	if (failed) {
		printf("結果：失敗（%d 件）\n", failed);
		return 1;
	}
	printf("結果：成功\n");
	return 0;
}
