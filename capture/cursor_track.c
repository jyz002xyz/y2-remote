/* Cursor state tracking and message building (see cursor_track.h). */
#include "cursor_track.h"

#include <string.h>

#include <spa/param/video/raw.h>

static void put_u16(uint8_t *p, uint16_t v)
{
	p[0] = (uint8_t)v;
	p[1] = (uint8_t)(v >> 8);
}

static void put_u32(uint8_t *p, uint32_t v)
{
	p[0] = (uint8_t)v;
	p[1] = (uint8_t)(v >> 8);
	p[2] = (uint8_t)(v >> 16);
	p[3] = (uint8_t)(v >> 24);
}

void y2_track_init(struct y2_track *t)
{
	memset(t, 0, sizeof(*t));
}

void y2_track_reset_sent(struct y2_track *t)
{
	t->nsent = 0;
	t->next = 0;
	t->state_sent = 0;
}

uint32_t y2_shape_id(const struct y2_cursor *c)
{
	uint64_t h = y2_cursor_hash(c);
	uint32_t meta[4] = {c->width, c->height, (uint32_t)c->hot_x, (uint32_t)c->hot_y};
	for (int i = 0; i < 4; i++) {
		h ^= meta[i];
		h *= 1099511628211ull;
	}
	uint32_t id = (uint32_t)(h ^ (h >> 32));
	return id ? id : 1u;
}

size_t y2_msg_format(uint8_t *buf, uint32_t w, uint32_t h)
{
	put_u32(buf, Y2_MSG_FORMAT);
	put_u32(buf + 4, 8);
	put_u32(buf + 8, w);
	put_u32(buf + 12, h);
	return 16;
}

static int was_sent(const struct y2_track *t, uint32_t id)
{
	for (unsigned i = 0; i < t->nsent; i++)
		if (t->sent[i] == id)
			return 1;
	return 0;
}

static void mark_sent(struct y2_track *t, uint32_t id)
{
	t->sent[t->next] = id;
	t->next = (t->next + 1) % Y2_SENT_SHAPES;
	if (t->nsent < Y2_SENT_SHAPES)
		t->nsent++;
}

/* copies the current shape image into t->img as packed rows (c is already validated; reordered to RGBA) */
static void store_image(struct y2_track *t, const struct y2_cursor *c)
{
	t->img_w = c->width;
	t->img_h = c->height;
	t->hot_x = c->hot_x;
	t->hot_y = c->hot_y;
	for (uint32_t y = 0; y < c->height; y++) {
		const uint8_t *s = c->pixels + (size_t)y * c->stride;
		uint8_t *d = t->img + (size_t)y * c->width * 4u;
		for (uint32_t x = 0; x < c->width; x++, s += 4, d += 4) {
			switch (c->format) {
			case SPA_VIDEO_FORMAT_BGRA: d[0] = s[2]; d[1] = s[1]; d[2] = s[0]; d[3] = s[3]; break;
			case SPA_VIDEO_FORMAT_ARGB: d[0] = s[1]; d[1] = s[2]; d[2] = s[3]; d[3] = s[0]; break;
			case SPA_VIDEO_FORMAT_ABGR: d[0] = s[3]; d[1] = s[2]; d[2] = s[1]; d[3] = s[0]; break;
			default: memcpy(d, s, 4); break;
			}
		}
	}
}

/* sends the shape in t->img as SHAPE */
static int emit_shape(struct y2_track *t, uint8_t *buf, y2_emit_fn emit, void *ctx)
{
	size_t px = (size_t)t->img_w * t->img_h * 4u;
	size_t len = Y2_MSG_HEADER + Y2_SHAPE_HEADER + px;
	put_u32(buf, Y2_MSG_SHAPE);
	put_u32(buf + 4, (uint32_t)(len - Y2_MSG_HEADER));
	put_u32(buf + 8, t->shape_id);
	put_u16(buf + 12, (uint16_t)t->img_w);
	put_u16(buf + 14, (uint16_t)t->img_h);
	put_u16(buf + 16, (uint16_t)t->hot_x);
	put_u16(buf + 18, (uint16_t)t->hot_y);
	memcpy(buf + 20, t->img, px);
	if (emit(ctx, buf, len) != 0)
		return -1;
	if (!was_sent(t, t->shape_id))
		mark_sent(t, t->shape_id);
	return 0;
}

static int emit_state(struct y2_track *t, uint8_t *buf, y2_emit_fn emit, void *ctx, int visible, int32_t x, int32_t y)
{
	put_u32(buf, Y2_MSG_STATE);
	put_u32(buf + 4, 16);
	put_u32(buf + 8, (uint32_t)visible);
	put_u32(buf + 12, visible ? t->shape_id : 0);
	put_u32(buf + 16, (uint32_t)x);
	put_u32(buf + 20, (uint32_t)y);
	if (emit(ctx, buf, 24) != 0)
		return -1;
	t->visible = visible;
	t->x = x;
	t->y = y;
	t->last_state_shape = visible ? t->shape_id : 0;
	t->state_sent = 1;
	return 0;
}

int y2_track_resend(struct y2_track *t, uint8_t *buf, y2_emit_fn emit, void *ctx)
{
	int n = 0;
	if (t->shape_id != 0 && t->img_w != 0) {
		if (emit_shape(t, buf, emit, ctx) != 0)
			return -1;
		n++;
	}
	if (!t->state_sent)
		return n;
	if (emit_state(t, buf, emit, ctx, t->visible, t->x, t->y) != 0)
		return -1;
	return n + 1;
}

int y2_track_update(struct y2_track *t, enum y2_cursor_kind kind, const struct y2_cursor *c, uint8_t *buf,
		    y2_emit_fn emit, void *ctx)
{
	int n = 0;
	int visible = t->visible;
	int32_t x = t->x, y = t->y;
	switch (kind) {
	case Y2_CURSOR_INVALID:
		return 0;
	case Y2_CURSOR_HIDDEN:
		visible = 0; /* keep the previous position (the position with id 0 is meaningless) */
		break;
	case Y2_CURSOR_POSITION:
		x = c->x;
		y = c->y;
		visible = t->shape_id != 0 && t->img_w != 0; /* cannot draw without knowing the shape */
		break;
	case Y2_CURSOR_EMPTY_SHAPE:
		x = c->x;
		y = c->y;
		visible = 0;
		t->shape_id = 0;
		t->img_w = t->img_h = 0;
		break;
	case Y2_CURSOR_SHAPE: {
		x = c->x;
		y = c->y;
		visible = 1;
		uint32_t id = y2_shape_id(c);
		if (id != t->shape_id || t->img_w == 0)
			store_image(t, c);
		t->shape_id = id;
		if (!was_sent(t, id)) {
			if (emit_shape(t, buf, emit, ctx) != 0)
				return -1;
			n++;
		}
		break;
	}
	}
	if (t->state_sent && visible == t->visible && x == t->x && y == t->y &&
	    (!visible || t->shape_id == t->last_state_shape))
		return n;
	if (emit_state(t, buf, emit, ctx, visible, x, y) != 0)
		return -1;
	return n + 1;
}
