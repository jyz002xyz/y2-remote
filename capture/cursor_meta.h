/* Validates and reads PipeWire cursor metadata (SPA_META_Cursor) (y2-capture stage 0, 2026-12-15).
 *
 * Metadata received from PipeWire (Mutter) is not trusted: length, offsets, size and stride are checked against
 * limits and for consistency before use. If anything is out of range, Y2_CURSOR_INVALID is returned, and the caller
 * drops the cursor information of that frame and logs it.
 * This part does not depend on PipeWire (it only uses the struct definitions), so it is covered by unit tests and
 * fuzzing. */
#ifndef Y2_CURSOR_META_H
#define Y2_CURSOR_META_H

#include <stddef.h>
#include <stdint.h>

/* upper bound of the cursor image (Mutter asks for up to 384x384; CURSOR_META_SIZE(384, 384)) */
#define Y2_CURSOR_MAX_W 384u
#define Y2_CURSOR_MAX_H 384u
/* upper bound of the whole metadata length (cursor struct + bitmap struct + image; 1 MiB to leave headroom) */
#define Y2_CURSOR_META_MAX (1u << 20)
/* upper bound of the absolute position (stream coordinates; large values far off screen are treated as invalid) */
#define Y2_CURSOR_POS_MAX 65536

enum y2_cursor_kind {
	Y2_CURSOR_INVALID = -1, /* out of range or inconsistent (drop it) */
	Y2_CURSOR_HIDDEN = 0,   /* id 0: the cursor is off screen or hidden (no new information) */
	Y2_CURSOR_POSITION,     /* position only (shape unchanged) */
	Y2_CURSOR_SHAPE,        /* position and a new shape image */
	Y2_CURSOR_EMPTY_SHAPE,  /* position and an empty shape (no image = invisible cursor) */
};

struct y2_cursor {
	uint32_t id;
	int32_t x, y;           /* stream pixel coordinates */
	int32_t hot_x, hot_y;   /* hotspot inside the shape image (meaningful only for SHAPE) */
	uint32_t format;        /* enum spa_video_format (for SHAPE) */
	uint32_t width, height; /* image size (for SHAPE) */
	uint32_t stride;        /* bytes per row (for SHAPE; at least width * 4) */
	const uint8_t *pixels;  /* start of the image (for SHAPE; points into meta; height rows x stride) */
};

/* validates meta_data and meta_size (spa_meta's data and size) and fills out. why is set to the reason for INVALID
 * (a static string). */
enum y2_cursor_kind y2_cursor_parse(const void *meta_data, uint32_t meta_size, struct y2_cursor *out, const char **why);

/* hash of the image content (FNV-1a 64-bit; width * 4 bytes per row; row padding is not included) */
uint64_t y2_cursor_hash(const struct y2_cursor *c);

/* whether alpha is premultiplied (color components <= alpha for every pixel); follows the alpha position of RGBA,
 * BGRA, ARGB or ABGR */
int y2_cursor_premultiplied(const struct y2_cursor *c);

#endif
