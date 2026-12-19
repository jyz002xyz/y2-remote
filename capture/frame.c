/* Validation and copying of pixel regions (see frame.h). */
#include "frame.h"

#include <string.h>

enum y2_frame_kind y2_frame_check(const struct y2_frame_src *s, uint32_t w, uint32_t h, size_t *row_off,
				  const char **why)
{
	const char *dummy;
	if (why == NULL)
		why = &dummy;
	*why = NULL;
	if (s->size == 0 || (s->flags & 1u))
		return Y2_FRAME_EMPTY;
	if (w == 0 || h == 0 || w > Y2_FRAME_MAX_W || h > Y2_FRAME_MAX_H) {
		*why = "negotiated size out of range";
		return Y2_FRAME_INVALID;
	}
	if (s->data == NULL || s->maxsize == 0) {
		*why = "no pixel region";
		return Y2_FRAME_INVALID;
	}
	uint64_t row = (uint64_t)w * 4u;
	if (s->stride <= 0 || (uint64_t)s->stride < row || (uint64_t)s->stride > row * 2u + 4096u) {
		*why = "stride out of range";
		return Y2_FRAME_INVALID;
	}
	/* chunk.offset is taken modulo maxsize (as spa defines it); size must fit in maxsize */
	uint64_t off = s->offset % s->maxsize;
	uint64_t size = s->size;
	if (size > s->maxsize - off) {
		*why = "pixel region exceeds maxsize";
		return Y2_FRAME_INVALID;
	}
	uint64_t need = (uint64_t)s->stride * (h - 1u) + row;
	if (need > size) {
		*why = "pixel region too small for the size";
		return Y2_FRAME_INVALID;
	}
	*row_off = (size_t)off;
	return Y2_FRAME_OK;
}

void y2_frame_copy(const struct y2_frame_src *s, size_t row_off, uint32_t w, uint32_t h, uint8_t *dst)
{
	size_t row = (size_t)w * 4u;
	const uint8_t *src = s->data + row_off;
	if ((size_t)s->stride == row) {
		memcpy(dst, src, row * h);
		return;
	}
	for (uint32_t y = 0; y < h; y++)
		memcpy(dst + (size_t)y * row, src + (size_t)y * (size_t)s->stride, row);
}

void y2_frame_blend(uint8_t *frame, uint32_t w, uint32_t h, size_t stride, int bgr, const uint8_t *img, uint32_t iw,
		    uint32_t ih, int64_t x0, int64_t y0)
{
	if (frame == NULL || img == NULL || w == 0 || h == 0 || w > Y2_FRAME_MAX_W || h > Y2_FRAME_MAX_H ||
	    stride < (size_t)w * 4u || iw == 0 || ih == 0 || iw > Y2_FRAME_MAX_W || ih > Y2_FRAME_MAX_H)
		return;
	/* overlapping range (frame coordinates). x0 and y0 may be any value (computed in 64 bits, so no overflow) */
	int64_t fx0 = x0 < 0 ? 0 : x0, fy0 = y0 < 0 ? 0 : y0;
	int64_t fx1 = x0 + (int64_t)iw, fy1 = y0 + (int64_t)ih;
	if (fx1 > (int64_t)w)
		fx1 = w;
	if (fy1 > (int64_t)h)
		fy1 = h;
	if (fx0 >= fx1 || fy0 >= fy1)
		return;
	const int r = bgr ? 2 : 0, b = bgr ? 0 : 2;
	for (int64_t y = fy0; y < fy1; y++) {
		uint8_t *d = frame + (size_t)y * stride + (size_t)fx0 * 4u;
		const uint8_t *s = img + ((size_t)(y - y0) * iw + (size_t)(fx0 - x0)) * 4u;
		for (int64_t x = fx0; x < fx1; x++, d += 4, s += 4) {
			unsigned a = s[3];
			if (a == 0)
				continue;
			unsigned k = 255u - a;
			/* premultiplied: out = src + dst * (1 - alpha). Values invalid for premultiplied alpha
			 * (color > alpha) are still clamped to 255 */
			unsigned vr = s[0] + (d[r] * k + 127u) / 255u;
			unsigned vg = s[1] + (d[1] * k + 127u) / 255u;
			unsigned vb = s[2] + (d[b] * k + 127u) / 255u;
			d[r] = (uint8_t)(vr > 255u ? 255u : vr);
			d[1] = (uint8_t)(vg > 255u ? 255u : vg);
			d[b] = (uint8_t)(vb > 255u ? 255u : vb);
		}
	}
}

int y2_au_header(uint8_t out[Y2_AU_HEADER], size_t len, uint64_t pts_us)
{
	if (out == NULL || len == 0 || len > Y2_AU_MAX)
		return -1;
	out[0] = 'Y';
	out[1] = '2';
	out[2] = 'A';
	out[3] = 'U';
	for (int i = 0; i < 4; i++)
		out[4 + i] = (uint8_t)(len >> (24 - 8 * i));
	for (int i = 0; i < 8; i++)
		out[8 + i] = (uint8_t)(pts_us >> (56 - 8 * i));
	return 0;
}
