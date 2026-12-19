/* cursor_track.c と frame.c の単体テスト（通常のビルドとサニタイザのビルドの両方で動かす）。 */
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
			printf("✘ %s:%d: ", __FILE__, __LINE__);                                                       \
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
	CHECK(body + 8 == len, "長さの欄 %u と実際 %zu", body, len);
	if (s->n < 16)
		s->types[s->n] = type;
	s->n++;
	if (type == Y2_MSG_STATE)
		memcpy(s->last_state, msg, 24);
	if (type == Y2_MSG_SHAPE)
		memcpy(s->last_shape, msg, 20);
	return 0;
}

/* 形の画像を持つ y2_cursor を作る */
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
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ca, buf, sink_emit, &s) == 2, "最初の形：SHAPE と STATE");
	CHECK(s.types[0] == Y2_MSG_SHAPE && s.types[1] == Y2_MSG_STATE, "順番");
	uint32_t ida = rd32(s.last_shape + 8);
	CHECK(ida != 0 && rd32(s.last_state + 12) == ida && rd32(s.last_state + 8) == 1, "STATE の形の番号と表示");
	CHECK(s.last_shape[12] == 24 && s.last_shape[16] == 4, "SHAPE の大きさとホットスポット");
	/* BGRA → RGBA に並べ替えている */
	CHECK(t.img[0] == 0 && t.img[2] == 200 && t.img[3] == 255, "RGBA への並べ替え");

	/* 同じ位置だけ → 送らない */
	struct y2_cursor p = {.id = 1, .x = 10, .y = 20};
	CHECK(y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s) == 0, "同じ位置は間引く");
	/* 同じ形がもう一度付いて来た → 画像は送らず、位置も同じなら何も送らない */
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ca, buf, sink_emit, &s) == 0, "同じ形と位置は間引く");
	p.x = 11;
	CHECK(y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 16) == 11,
	      "位置の変化は STATE だけ");

	/* 別の形 → SHAPE と STATE。前の形に戻る → STATE だけ（番号） */
	struct y2_cursor cb = shape(b, 24, 24, 50, 11, 12, 11, 20);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &cb, buf, sink_emit, &s) == 2, "新しい形");
	uint32_t idb = rd32(s.last_shape + 8);
	CHECK(idb != ida, "形ごとに違う番号");
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ca, buf, sink_emit, &s) == 1 && rd32(s.last_state + 12) == ida,
	      "送った形に戻るときは番号だけ");
	/* ホットスポットだけ違う → 別の番号 */
	struct y2_cursor ca2 = ca;
	ca2.hot_x = 5;
	CHECK(y2_shape_id(&ca2) != ida, "ホットスポットが違えば別の番号");

	/* 非表示 → STATE（表示 0）。もう一度非表示 → 間引く。位置が来たら表示に戻る */
	CHECK(y2_track_update(&t, Y2_CURSOR_HIDDEN, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 8) == 0 &&
		      rd32(s.last_state + 12) == 0,
	      "非表示");
	CHECK(y2_track_update(&t, Y2_CURSOR_HIDDEN, &p, buf, sink_emit, &s) == 0, "非表示の繰り返しは間引く");
	CHECK(y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 8) == 1,
	      "位置で表示に戻る");
	/* 空の形 → 描かない。その後の位置だけでも描かない（形がない） */
	CHECK(y2_track_update(&t, Y2_CURSOR_EMPTY_SHAPE, &p, buf, sink_emit, &s) == 1 && rd32(s.last_state + 8) == 0,
	      "空の形は描かない");
	p.x = 30;
	y2_track_update(&t, Y2_CURSOR_POSITION, &p, buf, sink_emit, &s);
	CHECK(rd32(s.last_state + 8) == 0, "形がないうちは描かない");
	/* INVALID は何もしない */
	CHECK(y2_track_update(&t, Y2_CURSOR_INVALID, &p, buf, sink_emit, &s) == 0, "INVALID");

	/* resend：今の形と状態を間引かずに送る */
	y2_track_update(&t, Y2_CURSOR_SHAPE, &cb, buf, sink_emit, &s);
	int before = s.n;
	CHECK(y2_track_resend(&t, buf, sink_emit, &s) == 2 && s.n == before + 2, "resend は SHAPE と STATE");
	/* 送り先の失敗 */
	s.fail = 1;
	struct y2_cursor cc = shape(a, 8, 8, 7, 0, 0, 1, 1);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &cc, buf, sink_emit, &s) == -1, "送り先の失敗は -1");
	s.fail = 0;

	/* 送った形の記録が溢れても動く（古いものは忘れて送り直す） */
	y2_track_reset_sent(&t);
	for (int i = 0; i < Y2_SENT_SHAPES + 10; i++) {
		struct y2_cursor ci = shape(a, 4, 4, (uint8_t)i, 0, 0, i, i);
		CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &ci, buf, sink_emit, &s) == 2, "多くの形 %d", i);
	}
	struct y2_cursor c0 = shape(a, 4, 4, 0, 0, 0, 0, 0);
	CHECK(y2_track_update(&t, Y2_CURSOR_SHAPE, &c0, buf, sink_emit, &s) == 2, "忘れた形は送り直す");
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
	CHECK(y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK && off == 0, "詰めた行");
	y2_frame_copy(&s, off, w, h, dst);
	CHECK(memcmp(dst, mem, sizeof(dst)) == 0, "詰めた行の写し");
	s.stride = 80;
	s.size = 80 * 7 + 64;
	s.offset = 16;
	CHECK(y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK && off == 16, "行の詰め物とオフセット");
	y2_frame_copy(&s, off, w, h, dst);
	CHECK(memcmp(dst + 64, mem + 16 + 80, 64) == 0, "詰め物を除いた写し");
	/* offset は maxsize で割った余り */
	s.offset = (uint32_t)cap + 16;
	CHECK(y2_frame_check(&s, w, h, &off, &why) == Y2_FRAME_OK && off == 16, "offset の余り");

	struct y2_frame_src e = s;
	e.size = 0;
	CHECK(y2_frame_check(&e, w, h, &off, &why) == Y2_FRAME_EMPTY, "size 0 は画素なし");
	e = s;
	e.flags = 1;
	CHECK(y2_frame_check(&e, w, h, &off, &why) == Y2_FRAME_EMPTY, "CORRUPTED は画素なし");

	struct {
		const char *name;
		struct y2_frame_src v;
		uint32_t w, h;
	} bad[] = {
		{"data なし", {NULL, (uint32_t)cap, 0, 512, 64, 0}, 16, 8},
		{"maxsize 0", {mem, 0, 0, 512, 64, 0}, 16, 8},
		{"負のストライド", {mem, (uint32_t)cap, 0, 512, -64, 0}, 16, 8},
		{"短いストライド", {mem, (uint32_t)cap, 0, 512, 63, 0}, 16, 8},
		{"巨大なストライド", {mem, (uint32_t)cap, 0, 512, 1 << 20, 0}, 16, 8},
		{"size が maxsize を超える", {mem, 600, 100, 512, 64, 0}, 16, 8},
		{"size が足りない", {mem, (uint32_t)cap, 0, 511, 64, 0}, 16, 8},
		{"大きさ 0", {mem, (uint32_t)cap, 0, 512, 64, 0}, 0, 8},
		{"大きすぎる", {mem, (uint32_t)cap, 0, 512, 64, 0}, 9000, 8},
	};
	for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++)
		CHECK(y2_frame_check(&bad[i].v, bad[i].w, bad[i].h, &off, &why) == Y2_FRAME_INVALID && why != NULL, "%s",
		      bad[i].name);
	free(mem);
}

static void test_blend(void)
{
	/* 4×3 の BGRx に、2×2 の形（乗算済み RGBA）を重ねる */
	uint8_t f[4 * 3 * 4], img[2 * 2 * 4] = {
		255, 0, 0, 255,  /* 不透明の赤 */
		0, 128, 0, 128,  /* 半透明の緑（乗算済み） */
		0, 0, 0, 0,      /* 透明 */
		10, 20, 30, 255, /* 不透明 */
	};
	memset(f, 100, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, 1, 1);
	const uint8_t *p = f + 1 * 16 + 1 * 4; /* (1,1) */
	CHECK(p[2] == 255 && p[1] == 0 && p[0] == 0 && p[3] == 100, "不透明の赤（BGR の並び、4 バイト目はそのまま）: %u,%u,%u,%u", p[0], p[1], p[2], p[3]);
	p = f + 1 * 16 + 2 * 4;
	CHECK(p[1] == 128 + 50 && p[0] == 50 && p[2] == 50, "半透明の緑: %u,%u,%u", p[0], p[1], p[2]);
	p = f + 2 * 16 + 1 * 4;
	CHECK(p[0] == 100 && p[1] == 100 && p[2] == 100, "透明は変えない");
	p = f + 2 * 16 + 2 * 4;
	CHECK(p[2] == 10 && p[1] == 20 && p[0] == 30, "不透明（BGR）");
	CHECK(f[0] == 100 && f[sizeof f - 1] == 100, "範囲の外は変えない");
	/* RGB の並び */
	memset(f, 0, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 0, img, 2, 2, 0, 0);
	CHECK(f[0] == 255 && f[2] == 0, "RGB の並びの赤");
	/* はみ出し：左上・右下で切る（範囲外は書かない。AddressSanitizer のビルドでも確かめる） */
	memset(f, 0, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, -1, -1);
	CHECK(f[0] == 30 && f[2] == 10, "左上にはみ出すと、形の右下だけが (0,0) に重なる");
	memset(f, 0, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, 3, 2);
	p = f + 2 * 16 + 3 * 4;
	CHECK(p[2] == 255, "右下にはみ出すと、形の左上だけが重なる");
	uint8_t g[sizeof f];
	memcpy(g, f, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, 4, 0);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, -2, 0);
	y2_frame_blend(f, 4, 3, 16, 1, img, 2, 2, INT64_MIN / 2, INT64_MAX / 2);
	y2_frame_blend(f, 4, 3, 15, 1, img, 2, 2, 0, 0);  /* stride が足りない */
	y2_frame_blend(f, 4, 3, 16, 1, img, 0, 2, 0, 0);  /* 形の幅 0 */
	y2_frame_blend(NULL, 4, 3, 16, 1, img, 2, 2, 0, 0);
	CHECK(memcmp(f, g, sizeof f) == 0, "重ならない・不正な引数では何もしない");
	/* 乗算済みとして不正な値（色 > α）でも 255 に収める */
	uint8_t bad[4] = {255, 255, 255, 1};
	memset(f, 255, sizeof f);
	y2_frame_blend(f, 4, 3, 16, 1, bad, 1, 1, 0, 0);
	CHECK(f[0] == 255 && f[1] == 255 && f[2] == 255, "あふれない");
}

static void test_au_header(void)
{
	uint8_t h[Y2_AU_HEADER];
	CHECK(y2_au_header(h, 0x010203, 0x1122334455667788ull) == 0, "頭を書ける");
	const uint8_t want[Y2_AU_HEADER] = {'Y', '2', 'A', 'U', 0, 1, 2, 3, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88};
	CHECK(memcmp(h, want, sizeof h) == 0, "頭の並び（ビッグエンディアン）");
	CHECK(y2_au_header(h, 0, 0) < 0, "長さ 0 は不正");
	CHECK(y2_au_header(h, Y2_AU_MAX + 1u, 0) < 0, "上限を超える長さは不正");
	CHECK(y2_au_header(h, Y2_AU_MAX, Y2_AU_PTS_NONE) == 0 && h[8] == 0xff && h[15] == 0xff, "上限ちょうどと、PTS 不明");
}

int main(void)
{
	test_au_header();
	test_track();
	test_frame();
	test_blend();
	if (failed) {
		printf("結果：失敗（%d 件）\n", failed);
		return 1;
	}
	printf("結果：成功\n");
	return 0;
}
