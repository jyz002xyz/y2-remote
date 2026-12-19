/* Unit tests for cursor_meta.c (run in both the normal build and the AddressSanitizer / UndefinedBehaviorSanitizer
 * build). */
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
			printf("FAIL %s:%d: ", __FILE__, __LINE__);                                                    \
			printf(__VA_ARGS__);                                                                           \
			printf("\n");                                                                                  \
		}                                                                                                      \
	} while (0)

/* builds a meta region (cursor -> bitmap struct -> pixels). Returns the total length */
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

	/* valid: 2x2 RGBA (premultiplied), hotspot (1,1) */
	n = build(buf, cap, 1, 100, 200, 1, 1, SPA_VIDEO_FORMAT_RGBA, 2, 2, 8, 1, 1);
	uint8_t px[16] = {10, 20, 30, 40, 0, 0, 0, 0, 255, 255, 255, 255, 1, 2, 3, 4};
	memcpy(buf + sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap), px, sizeof(px));
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE, "valid shape %s", why ? why : "");
	CHECK(c.x == 100 && c.y == 200 && c.hot_x == 1 && c.hot_y == 1 && c.width == 2 && c.height == 2 && c.stride == 8,
	      "values of a valid shape");
	CHECK(y2_cursor_premultiplied(&c) == 1, "premultiplied");
	uint64_t h1 = y2_cursor_hash(&c);
	CHECK(h1 != 0 && h1 == y2_cursor_hash(&c), "hash");
	/* row padding (stride > width*4) is not part of the hash */
	n = build(buf, cap, 1, 100, 200, 1, 1, SPA_VIDEO_FORMAT_RGBA, 2, 2, 12, 1, 1);
	uint8_t *p = buf + sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap);
	memcpy(p, px, 8);
	memset(p + 8, 0xee, 4);
	memcpy(p + 12, px + 8, 8);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE && y2_cursor_hash(&c) == h1, "same hash with padding");
	/* not premultiplied (color > alpha) */
	p[0] = 200;
	p[3] = 100;
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE && y2_cursor_premultiplied(&c) == 0, "not premultiplied");

	/* kinds */
	n = build(buf, cap, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_HIDDEN, "id 0 is HIDDEN");
	n = build(buf, cap, 1, 5, 6, 0, 0, 0, 0, 0, 0, 0, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_POSITION && c.x == 5 && c.y == 6, "position only");
	n = build(buf, cap, 1, 5, 6, 0, 0, 0, 8, 8, 32, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_POSITION, "format 0 is position only");
	n = build(buf, cap, 1, 5, 6, 0, 0, SPA_VIDEO_FORMAT_RGBA, 8, 8, 32, 1, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_EMPTY_SHAPE, "no image is an empty shape");

	/* everything out of range or inconsistent is INVALID */
	CHECK(y2_cursor_parse(NULL, 100, &c, &why) == Y2_CURSOR_INVALID, "NULL");
	CHECK(y2_cursor_parse(buf, sizeof(struct spa_meta_cursor) - 1, &c, &why) == Y2_CURSOR_INVALID, "too short");
	CHECK(y2_cursor_parse(buf, Y2_CURSOR_META_MAX + 1, &c, &why) == Y2_CURSOR_INVALID, "too long");
	n = build(buf, cap, 1, 70000, 0, 0, 0, 0, 0, 0, 0, 0, 0);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "position out of range");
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
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "format without alpha");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 385, 2, 385 * 4, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "width above the limit");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 0, 8, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "height 0");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, 7, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "stride shorter than one row");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, -8, 1, 1);
	CHECK(y2_cursor_parse(buf, n + 16, &c, &why) == Y2_CURSOR_INVALID, "negative stride");
	n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 64, 64, 256, 1, 1);
	CHECK(y2_cursor_parse(buf, n - 1, &c, &why) == Y2_CURSOR_INVALID, "image overruns by 1 byte");
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_SHAPE, "fits exactly");
	n = build(buf, cap, 1, 1, 1, 65, 0, SPA_VIDEO_FORMAT_RGBA, 64, 64, 256, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "hotspot outside the image");
	n = build(buf, cap, 1, 1, 1, -1, 0, SPA_VIDEO_FORMAT_RGBA, 64, 64, 256, 1, 1);
	CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "negative hotspot");
	{
		/* image offset smaller than the struct, or huge */
		n = build(buf, cap, 1, 1, 1, 0, 0, SPA_VIDEO_FORMAT_RGBA, 2, 2, 8, 1, 1);
		struct spa_meta_bitmap mb;
		uint8_t *bp = buf + sizeof(struct spa_meta_cursor);
		uint32_t bad[] = {1, (uint32_t)sizeof(mb) - 1, UINT32_MAX, UINT32_MAX - 4};
		for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++) {
			memcpy(&mb, bp, sizeof(mb));
			mb.offset = bad[i];
			memcpy(bp, &mb, sizeof(mb));
			CHECK(y2_cursor_parse(buf, n, &c, &why) == Y2_CURSOR_INVALID, "image offset %u", bad[i]);
		}
	}

	/* simple fuzz: overwrite bytes of a well-formed region with random values and check that nothing out of range is
	 * read (meaningful in the sanitizer build). The parser gets a buffer allocated with exactly the length each time
	 * (so that AddressSanitizer can detect overruns) */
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
	printf("fuzz (200000 iterations): INVALID %d, HIDDEN %d, POSITION %d, SHAPE %d, EMPTY %d\n", kinds[0], kinds[1],
	       kinds[2], kinds[3], kinds[4]);
	free(buf);
	if (failed) {
		printf("result: FAILED (%d)\n", failed);
		return 1;
	}
	printf("result: OK\n");
	return 0;
}
