/* Feeds random inputs to the fuzz targets when clang (libFuzzer) is not available (built with gcc and sanitizers).
 * Each input is a well-formed cursor metadata or pixel region with some bytes then overwritten (structure-preserving
 * mutation). */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <spa/buffer/meta.h>
#include <spa/param/video/raw.h>

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size);

static uint32_t rnd_state = 2463534242u;
static uint32_t rnd(void)
{
	rnd_state ^= rnd_state << 13;
	rnd_state ^= rnd_state >> 17;
	rnd_state ^= rnd_state << 5;
	return rnd_state;
}

static void put32(uint8_t *p, uint32_t v)
{
	memcpy(p, &v, 4);
}

int main(int argc, char **argv)
{
	long iters = argc > 1 ? atol(argv[1]) : 300000;
	size_t cap = 1 + sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap) + 64 * 64 * 4 + 64;
	if (cap < 1 + 24 + 64 * 64 * 4 * 2)
		cap = 1 + 24 + 64 * 64 * 4 * 2;
	uint8_t *in = malloc(cap);
	for (long i = 0; i < iters; i++) {
		size_t n;
		memset(in, 0, cap);
		if (rnd() % 2 == 0) {
			in[0] = (uint8_t)(rnd() % 4 == 0 ? 2 : 0);
			struct spa_meta_cursor mc = {0};
			struct spa_meta_bitmap mb = {0};
			uint32_t w = 1 + rnd() % 64, h = 1 + rnd() % 64;
			mc.id = rnd() % 8 ? 1 : 0;
			mc.position.x = (int32_t)(rnd() % 2000);
			mc.position.y = (int32_t)(rnd() % 2000);
			mc.hotspot.x = (int32_t)(rnd() % (w + 1));
			mc.hotspot.y = (int32_t)(rnd() % (h + 1));
			mc.bitmap_offset = rnd() % 3 ? sizeof(mc) : 0;
			uint32_t fmts[] = {SPA_VIDEO_FORMAT_RGBA, SPA_VIDEO_FORMAT_BGRA, SPA_VIDEO_FORMAT_ARGB,
					   SPA_VIDEO_FORMAT_ABGR, 0};
			mb.format = fmts[rnd() % 5];
			mb.size.width = w;
			mb.size.height = h;
			mb.stride = (int32_t)(w * 4 + (rnd() % 3) * 4);
			mb.offset = rnd() % 5 ? sizeof(mb) : 0;
			memcpy(in + 1, &mc, sizeof(mc));
			memcpy(in + 1 + sizeof(mc), &mb, sizeof(mb));
			n = 1 + sizeof(mc) + sizeof(mb) + (size_t)mb.stride * h;
			for (size_t k = 1 + sizeof(mc) + sizeof(mb); k < n; k++)
				in[k] = (uint8_t)rnd();
			/* mutation: overwrite bytes of the structs and truncate the length */
			for (int k = rnd() % 4; k > 0; k--)
				in[1 + rnd() % (sizeof(mc) + sizeof(mb))] = (uint8_t)rnd();
			if (rnd() % 3 == 0)
				n = 1 + rnd() % n;
		} else {
			in[0] = (uint8_t)(rnd() % 2 ? 1 : 3); /* 3 composites in BGR order */
			uint32_t w = 1 + rnd() % 64, h = 1 + rnd() % 64;
			uint32_t stride = w * 4 + (rnd() % 2) * 16;
			uint32_t region = stride * h + rnd() % 64;
			put32(in + 1, rnd() % 4 ? 0 : rnd() % (region + 1));
			put32(in + 5, rnd() % 4 ? stride * h : rnd());
			put32(in + 9, rnd() % 5 ? stride : rnd());
			put32(in + 13, rnd() % 6 ? 0 : 1);
			/* the upper bits are used for the compositing position (width and height are taken modulo 512) */
			put32(in + 17, rnd() % 8 ? w | (uint32_t)rnd() << 9 : rnd());
			put32(in + 21, rnd() % 8 ? h | (uint32_t)rnd() << 9 : rnd());
			n = 1 + 24 + region;
			if (n > cap)
				n = cap;
			if (rnd() % 4 == 0)
				n = 1 + 24 + rnd() % (n - 24);
		}
		LLVMFuzzerTestOneInput(in, n);
	}
	free(in);
	printf("fuzz (gcc, %ld iterations): done\n", iters);
	return 0;
}
