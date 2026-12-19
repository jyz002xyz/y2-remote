/* Tracks the cursor state and builds the messages sent to the parent (helper) (y2-capture stage 1, 2026-12-15).
 *
 * Given the y2_cursor_parse result for each PipeWire buffer, it builds messages only when something changed since
 * last time (identical content is thinned out):
 *   - shape (SHAPE): the image is sent only when the shape has not been sent before. After that only its number
 *     (a 32-bit identifier derived from the content) is sent
 *   - state (STATE): when visibility, shape number or position changes
 * Message layout (all little-endian; see helper-linux/internal/cursor):
 *   header, 8 bytes: u32 type, u32 body length
 *   FORMAT (1): u32 width, u32 height (stream pixels)
 *   SHAPE (2): u32 number, u16 width, u16 height, u16 hotspot x, u16 hotspot y, width*height*4 bytes of RGBA
 *     (premultiplied, packed rows)
 *   STATE (3): u32 visible (0 = do not draw, 1 = draw), u32 shape number (0 = no shape yet), i32 x, i32 y
 */
#ifndef Y2_CURSOR_TRACK_H
#define Y2_CURSOR_TRACK_H

#include <stddef.h>
#include <stdint.h>

#include "cursor_meta.h"

#define Y2_MSG_FORMAT 1u
#define Y2_MSG_SHAPE 2u
#define Y2_MSG_STATE 3u
#define Y2_MSG_HEADER 8u
#define Y2_SHAPE_HEADER 12u
/* maximum length of one message (SHAPE of 384x384) */
#define Y2_MSG_MAX (Y2_MSG_HEADER + Y2_SHAPE_HEADER + Y2_CURSOR_MAX_W * Y2_CURSOR_MAX_H * 4u)
/* number of sent shapes remembered (beyond that the oldest are forgotten and sent again when they reappear) */
#define Y2_SENT_SHAPES 64

struct y2_track {
	int visible;          /* visibility last sent */
	uint32_t shape_id;    /* current shape number (0 = none yet) */
	int32_t x, y;         /* position last sent */
	int state_sent;       /* STATE has been sent at least once */
	uint32_t last_state_shape; /* shape number in the last STATE sent */
	uint32_t sent[Y2_SENT_SHAPES];
	unsigned nsent, next; /* number of entries in sent, and the next position to overwrite */
	/* current shape image (for compositing; packed rows, premultiplied RGBA) */
	uint8_t img[Y2_CURSOR_MAX_W * Y2_CURSOR_MAX_H * 4];
	uint32_t img_w, img_h;
	int32_t hot_x, hot_y;
};

/* destination. msg is the whole message of len bytes (including the header). A non-zero return means failure */
typedef int (*y2_emit_fn)(void *ctx, const uint8_t *msg, size_t len);

void y2_track_init(struct y2_track *t);

/* shape number (derived from the image, size and hotspot; never 0) */
uint32_t y2_shape_id(const struct y2_cursor *c);

/* advances the state with kind and c (the y2_cursor_parse result) and sends the needed messages through emit.
 * buf is a work area of at least Y2_MSG_MAX bytes. Returns the number of messages sent (-1 on failure). INVALID
 * does nothing */
int y2_track_update(struct y2_track *t, enum y2_cursor_kind kind, const struct y2_cursor *c, uint8_t *buf,
		    y2_emit_fn emit, void *ctx);

/* makes the next update send the current shape and state again (also clears the record of sent shapes) */
void y2_track_reset_sent(struct y2_track *t);

/* sends the current shape (if any) and state again without thinning (when a new client connects). Returns the
 * number sent (-1 on failure) */
int y2_track_resend(struct y2_track *t, uint8_t *buf, y2_emit_fn emit, void *ctx);

/* builds a FORMAT message in buf. Returns its length */
size_t y2_msg_format(uint8_t *buf, uint32_t w, uint32_t h);

#endif
