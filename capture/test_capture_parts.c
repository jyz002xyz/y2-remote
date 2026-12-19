/* Unit tests for cursor_track.c and frame.c (run in both the normal build and the sanitizer build). */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <spa/buffer/meta.h>
#include <spa/param/video/raw.h>

#include "cursor_meta.h"
#include "cursor_track.h"
#include "frame.h"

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

struct sink {
	int n;
	uint32_t types[16];
	uint8_t last_state[24];
	uint8_t last_shape[64];
	int fail;
};

static uint32_t rd32(const uint8_t *p)
{
	return (uint32_t)p[0] | (uint32_t)p[1] << 8 | (uint32_t)p[2] << 16 | (uint32_t)p[3] << 24;
}

static int sink_emit(void *ctx, const uint8_t *msg, size_t len)
{
	struct sink *s = ctx;
	if (s->fail)
		return -1;
	uint32_t type = rd32(msg), body = rd32(msg + 4);
	CHECK(body + 8 == len, "length field %u vs actual %zu", body, len);
	if (s->n < 16)
		s->types[s->n] = type;
	s->n++;
	if (type == Y2_MSG_STATE)
		memcpy(s->last_state, msg, 24);
	if (type == Y2_MSG_SHAPE)
		memcpy(s->last_shape, msg, 20);
	return 0;
}

/* makes a y2_cursor with a shape image */
static struct y2_cursor shape(uint8_t *px, uint32_t w, uint32_t h, uint8_t fill, int hx, int hy, int x, int y)
{
	for (uint32_t i = 0; i < w * h; i++) {
		px[i * 4 + 0] = fill;
		px[i * 4 + 1] = (uint8_t)(fill / 2);
		px[i * 4 + 2] = 0;
		px[i * 4 + 3] = 255;
	}
	struct y2_cursor c = {.id = 1, .x = x, .y = y, .hot_x = hx, .hot_y = hy, .format = SPA_VIDEO_FORMAT_BGRA,
			      .width = w, .height = h, .stride = w * 4, .pixels = px};
	return c;
}

static void test_track(void)
{
	static struct y2_track t;
	uint8_t *buf = malloc(Y2_MSG_MAX);
	uint8_t a[24 * 24 * 4], b[24 * 24 * 4];
	struct sink s = {0};
	y2_track_init(&t);

	struct y2_cursor ca = shape(a, 24, 24, 200, 4, 4, 10, 20);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ca, buf, sink_emit, &s) == 2, "first shape: SHAPE and STATE");
	CHECK(s.types[0] == Y2_MSG_SHAPE && s.types[1] == Y2_MSG_STATE, "order");
	uint32_t ida = rd32(s.last_shape + 8);
	CHECK(ida != 0 && rd32(s.last_state + 12) == ida && rd32(s.last_state + 8) == 1, "shape number and visibility in STATE");
	CHECK(s.last_shape[12] == 24 && s.last_shape[16] == 4, "size and hotspot in SHAPE");
	/* reordered from BGRA to RGBA */
	CHECK(t.img[0] == 0 && t.img[2] == 200 && t.img[3] == 255, "reordering to RGBA");

	/* same position only -> nothing sent */
	struct y2_cursor p = {.id = 1, .x = 10, .y = 20};
	CHECK(y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s) == 0, "same position is thinned out");
	/* the same shape comes again -> the image is not sent, and with the same position nothing is sent */
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ca, buf, sink_emit, &s) == 0, "same shape and position are thinned out");
	p.x = 11;
	CHECK(y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 16) == 11,
	      "a position change sends only STATE");

	/* another shape -> SHAPE and STATE. Back to the earlier shape -> STATE only (number) */
	struct y2_cursor cb = shape(b, 24, 24, 50, 11, 12, 11, 20);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &cb, buf, sink_emit, &s) == 2, "new shape");
	uint32_t idb = rd32(s.last_shape + 8);
	CHECK(idb != ida, "different number per shape");
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ca, buf, sink_emit, &s) == 1 && rd32(s.last_state + 12) == ida,
	      "returning to a sent shape sends only its number");
	/* only the hotspot differs -> a different number */
	struct y2_cursor ca2 = ca;
	ca2.hot_x = 5;
	CHECK(y2_shape_id(&ca2) != ida, "a different hotspot gives a different number");

	/* hidden -> STATE (visible 0). Hidden again -> thinned out. A position makes it visible again */
	CHECK(y2_track_update(&t, Y2_CURSOR_HIDDEN, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 8) == 0 &&
		      rd32(s.last_state + 12) == 0,
	      "hidden");
	CHECK(y2_track_update(&t, Y2_CURSOR_HIDDEN, &p, buf, sink_emit, &s) == 0, "repeated hidden is thinned out");
	CHECK(y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 8) == 1,
	      "a position makes it visible again");
	/* empty shape -> not drawn. A later position alone is not drawn either (no shape) */
	CHECK(y2_track_update(&t, Y2_CURSOR_EMPTY_SHAPE, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 8) == 0,
	      "an empty shape is not drawn");
	p.x = 30;
	y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s);
	CHECK(rd32(s.last_state + 8) == 0, "not drawn while there is no shape");
	/* INVALID does nothing */
	CHECK(y2_track_update(&t, Y2_CURSOR_INVALID, &p, buf, sink_emit, &s) == 0, "INVALID");

	/* resend: sends the current shape and state without thinning */
	y2_track_update(&t, Y2_CURSOR_SHAPE, &cb, buf, sink_emit, &s);
	int before = s.n;
	CHECK(y2_track_resend(&t, buf, sink_emit, &s) == 2 && s.n == before + 2, "resend sends SHAPE and STATE");
	/* destination failure */
	s.fail = 1;
	struct y2_cursor cc = shape(a, 8, 8, 7, 0, 0, 1, 1);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &cc, buf, sink_emit, &s) == -1, "destination failure returns -1");
	s.fail = 0;

	/* works even when the record of sent shapes overflows (old ones are forgotten and sent again) */
	y2_track_reset_sent(&t);
	for (int i = 0; i < Y2_SENT_SHAPES + 10; i++) {
		struct y2_cursor ci = shape(a, 4, 4, (uint8_t)i, 0, 0, i, i);
		CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ci, buf, sink_emit, &s) == 2, "many shapes %d", i);
	}
	struct y2_cursor c0 = shape(a, 4, 4, 0, 0, 0, 0, 0);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &c0, buf, sink_emit, &s) == 2, "a forgotten shape is sent again");
	free(buf);
}

static void test_frame(void)
{
	uint32_t w = 16, h = 8;
	size_t cap = 16 * 4 * 8 * 2 + 64;
	uint8_t *mem = malloc(cap);
	for (size_t i = 0; i < cap; i++)
		mem[i] = (uint8_t)i;
	uint8_t dst[16 * 4 * 8];
	size_t off;
	const char *why;
	struct y2_frame_src s = {.data = mem, .maxsize = (uint32_t)cap, .offset = 0, .size = 16 * 4 * 8, .stride = 64};
	CHECK(y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK && off == 0, "packed rows");
	y2_frame_copy(&s, off, w, h, dst);
	CHECK(memcmp(dst, mem, sizeof(dst)) == 0, "copy of packed rows");
	s.stride = 80;
	s.size = 80 * 7 + 64;
	s.offset = 16;
	CHECK(y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK && off == 16, "row padding and offset");
	y2_frame_copy(&s, off, w, h, dst);
	CHECK(memcmp(dst + 64, mem + 16 + 80, 64) == 0, "copy without the padding");
	/* offset is taken modulo maxsize */
	s.offset = (uint32_t)cap + 16;
	CHECK(y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK && off == 16, "offset modulo maxsize");

	struct y2_frame_src e = s;
	e.size = 0;
	CHECK(y2_frame_check(&e, w, h, &off, &why) == Y2_FRAME_EMPTY, "size 0 means no pixels");
	e = s;
	e.flags = 1;
	CHECK(y2_frame_check(&e, w, h, &off, &why) == Y2_FRAME_EMPTY, "CORRUPTED means no pixels");

	struct {
		const char *name;
		struct y2_frame_src v;
		uint32_t w, h;
	} bad[] = {
		{"no data", {NULL, (uint32_t)cap, 0, 512, 64, 0}, 16, 8},
		{"maxsize 0", {mem, 0, 0, 512, 64, 0}, 16, 8},
		{"negative stride", {mem, (uint32_t)cap, 0, 512, -64, 0}, 16, 8},
		{"short stride", {mem, (uint32_t)cap, 0, 512, 63, 0}, 16, 8},
		{"huge stride", {mem, (uint32_t)cap, 0, 512, 1 << 20, 0}, 16, 8},
		{"size exceeds maxsize", {mem, 600, 100, 512, 64, 0}, 16, 8},
		{"size too small", {mem, (uint32_t)cap, 0, 511, 64, 0}, 16, 8},
		{"zero size", {mem, (uint32_t)cap, 0, 512, 64, 0}, 0, 8},
		{"too large", {mem, (uint32_t)cap, 0, 512, 64, 0}, 9000, 8},
	};
	for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++)
		CHECK(y2_frame_check(&bad[i].v, bad[i].w, bad[i].h, &off, &why) == Y2_FRAME_INVALID && why != NULL, "%s",
		      bad[i].name);
	free(mem);
}

static void test_blend(void)
{
	/* composite a 2x2 shape (premultiplied RGBA) onto a 4x3 BGRx frame */
	uint8_t f[4 * 3 * 4], img[2 * 2 * 4] = {
		255, 0, 0, 255,  /* opaque red */
		0, 128, 0, 128,  /* semi-transparent green (premultiplied) */
		0, 0, 0, 0,      /* transparent */
		10, 20, 30, 255, /* opaque */
	};
	memset(f, 100, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, 1, 1);
	const uint8_t *p = f + 1 * 16 + 1 * 4; /* (1,1) */
	CHECK(p[2] == 255 && p[1] == 0 && p[0] == 0 && p[3] == 100, "opaque red (BGR order, 4th byte unchanged): %u,%u,%u,%u", p[0], p[1], p[2], p[3]);
	p = f + 1 * 16 + 2 * 4;
	CHECK(p[1] == 128 + 50 && p[0] == 50 && p[2] == 50, "semi-transparent green: %u,%u,%u", p[0], p[1], p[2]);
	p = f + 2 * 16 + 1 * 4;
	CHECK(p[0] == 100 && p[1] == 100 && p[2] == 100, "transparent leaves it unchanged");
	p = f + 2 * 16 + 2 * 4;
	CHECK(p[2] == 10 && p[1] == 20 && p[0] == 30, "opaque (BGR)");
	CHECK(f[0] == 100 && f[sizeof f - 1] == 100, "outside the range is unchanged");
	/* RGB order */
	memset(f, 0, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 0, img, 2, 2, 0, 0);
	CHECK(f[0] == 255 && f[2] == 0, "red in RGB order");
	/* overhang: clipped at top-left and bottom-right (nothing written outside; also checked in the AddressSanitizer
	 * build) */
	memset(f, 0, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, -1, -1);
	CHECK(f[0] == 30 && f[2] == 10, "overhanging top-left, only the bottom-right of the shape lands on (0,0)");
	memset(f, 0, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, 3, 2);
	p = f + 2 * 16 + 3 * 4;
	CHECK(p[2] == 255, "overhanging bottom-right, only the top-left of the shape lands");
	uint8_t g[sizeof f];
	memcpy(g, f, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, 4, 0);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, -2, 0);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, INT64_MIN / 2, INT64_MAX / 2);
	y2_frame_blend(f, 4, 3, 15, 1, img, 2, 2, 0, 0);  /* stride too small */
	y2_frame_blend(f, 4, 3, 16, 1, img, 0, 2, 0, 0);  /* shape width 0 */
	y2_frame_blend(NULL, 4, 3, 16, 1, img, 2, 2, 0, 0);
	CHECK(memcmp(f, g, sizeof f) == 0, "no overlap or invalid arguments do nothing");
	/* values invalid for premultiplied alpha (color > alpha) are still clamped to 255 */
	uint8_t bad[4] = {255, 255, 255, 1};
	memset(f, 255, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, bad, 1, 1, 0, 0);
	CHECK(f[0] == 255 && f[1] == 255 && f[2] == 255, "no overflow");
}

static void test_au_header(void)
{
	uint8_t h[Y2_AU_HEADER];
	CHECK(y2_au_header(h, 0x010203, 0x1122334455667788ull) == 0, "header can be written");
	const uint8_t want[Y2_AU_HEADER] = {'Y', '2', 'A', 'U', 0, 1, 2, 3, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88};
	CHECK(memcmp(h, want, sizeof h) == 0, "header layout (big-endian)");
	CHECK(y2_au_header(h, 0, 0) < 0, "length 0 is invalid");
	CHECK(y2_au_header(h, Y2_AU_MAX + 1u, 0) < 0, "a length above the limit is invalid");
	CHECK(y2_au_header(h, Y2_AU_MAX, Y2_AU_PTS_NONE) == 0 && h[8] == 0xff && h[15] == 0xff, "exactly the limit, and unknown PTS");
}

int main(void)
{
	test_au_header();
	test_track();
	test_frame();
	test_blend();
	if (failed) {
		printf("result: FAILED (%d)\n", failed);
		return 1;
	}
	printf("result: OK\n");
	return 0;
}
