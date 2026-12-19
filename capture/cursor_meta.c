/* Validation of PipeWire cursor metadata (see cursor_meta.h). */
#include "cursor_meta.h"

#include <string.h>

#include <spa/buffer/meta.h>
#include <spa/param/video/raw.h>

/* whether format is a 4-byte pixel format. Returns the position of the alpha byte (0-3), or -1 if unsupported */
static int alpha_index(uint32_t format)
{
	switch (format) {
	case SPA_VIDEO_FORMAT_RGBA:
	case SPA_VIDEO_FORMAT_BGRA:
		return 3;
	case SPA_VIDEO_FORMAT_ARGB:
	case SPA_VIDEO_FORMAT_ABGR:
		return 0;
	default:
		return -1;
	}
}

static int pos_ok(int32_t v)
{
	return v > -Y2_CURSOR_POS_MAX && v < Y2_CURSOR_POS_MAX;
}

enum y2_cursor_kind y2_cursor_parse(const void *meta_data, uint32_t meta_size, struct y2_cursor *out, const char **why)
{
	struct spa_meta_cursor mc;
	struct spa_meta_bitmap mb;
	const char *dummy;

	if (why == NULL)
		why = &dummy;
	*why = NULL;
	memset(out, 0, sizeof(*out));
	if (meta_data == NULL) {
		*why = "no metadata region";
		return Y2_CURSOR_INVALID;
	}
	if (meta_size < sizeof(mc) || meta_size > Y2_CURSOR_META_MAX) {
		*why = "metadata length out of range";
		return Y2_CURSOR_INVALID;
	}
	/* do not assume alignment (copy with memcpy before reading) */
	memcpy(&mc, meta_data, sizeof(mc));
	out->id = mc.id;
	if (mc.id == 0)
		return Y2_CURSOR_HIDDEN;
	if (!pos_ok(mc.position.x) || !pos_ok(mc.position.y)) {
		*why = "position out of range";
		return Y2_CURSOR_INVALID;
	}
	out->x = mc.position.x;
	out->y = mc.position.y;
	if (mc.bitmap_offset == 0)
		return Y2_CURSOR_POSITION;
	if (mc.bitmap_offset < sizeof(mc) || mc.bitmap_offset > meta_size - sizeof(mb)) {
		*why = "bitmap_offset out of range";
		return Y2_CURSOR_INVALID;
	}
	memcpy(&mb, (const uint8_t *)meta_data + mc.bitmap_offset, sizeof(mb));
	if (mb.format == 0)
		return Y2_CURSOR_POSITION; /* 0 means "no new shape information" */
	if (mb.offset == 0)
		return Y2_CURSOR_EMPTY_SHAPE; /* no image (invisible cursor) */
	int ai = alpha_index(mb.format);
	if (ai < 0) {
		*why = "unsupported image format";
		return Y2_CURSOR_INVALID;
	}
	if (mb.size.width == 0 || mb.size.height == 0 || mb.size.width > Y2_CURSOR_MAX_W || mb.size.height > Y2_CURSOR_MAX_H) {
		*why = "image size out of range";
		return Y2_CURSOR_INVALID;
	}
	uint64_t row = (uint64_t)mb.size.width * 4u;
	if (mb.stride < 0 || (uint64_t)mb.stride < row || (uint64_t)mb.stride > (uint64_t)Y2_CURSOR_MAX_W * 4u * 2u) {
		*why = "stride out of range";
		return Y2_CURSOR_INVALID;
	}
	if (mb.offset < sizeof(mb)) {
		*why = "image offset out of range";
		return Y2_CURSOR_INVALID;
	}
	/* end of the image: bitmap_offset + offset + (height - 1) * stride + width * 4 <= meta_size (computed in 64 bits) */
	uint64_t start = (uint64_t)mc.bitmap_offset + mb.offset;
	uint64_t end = start + (uint64_t)(mb.size.height - 1u) * (uint64_t)mb.stride + row;
	if (end > meta_size) {
		*why = "image extends beyond the metadata";
		return Y2_CURSOR_INVALID;
	}
	if (mc.hotspot.x < 0 || mc.hotspot.y < 0 || (uint32_t)mc.hotspot.x > mb.size.width ||
	    (uint32_t)mc.hotspot.y > mb.size.height) {
		*why = "hotspot outside the image";
		return Y2_CURSOR_INVALID;
	}
	out->hot_x = mc.hotspot.x;
	out->hot_y = mc.hotspot.y;
	out->format = mb.format;
	out->width = mb.size.width;
	out->height = mb.size.height;
	out->stride = (uint32_t)mb.stride;
	out->pixels = (const uint8_t *)meta_data + start;
	return Y2_CURSOR_SHAPE;
}

uint64_t y2_cursor_hash(const struct y2_cursor *c)
{
	uint64_t h = 1469598103934665603ull;
	if (c->pixels == NULL)
		return 0;
	for (uint32_t y = 0; y < c->height; y++) {
		const uint8_t *p = c->pixels + (size_t)y * c->stride;
		for (uint32_t i = 0; i < c->width * 4u; i++) {
			h ^= p[i];
			h *= 1099511628211ull;
		}
	}
	return h;
}

int y2_cursor_premultiplied(const struct y2_cursor *c)
{
	int ai = alpha_index(c->format);
	if (ai < 0 || c->pixels == NULL)
		return 0;
	for (uint32_t y = 0; y < c->height; y++) {
		const uint8_t *p = c->pixels + (size_t)y * c->stride;
		for (uint32_t x = 0; x < c->width; x++, p += 4) {
			for (int k = 0; k < 4; k++)
				if (k != ai && p[k] > p[ai])
					return 0;
		}
	}
	return 1;
}
