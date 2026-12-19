/* Validates the pixel region of a PipeWire buffer and copies it into packed rows (y2-capture stage 1, 2026-12-15).
 * Values received from PipeWire (offset, size, maxsize, stride) are not trusted: limits and consistency are checked
 * before they are used. */
#ifndef Y2_FRAME_H
#define Y2_FRAME_H

#include <stddef.h>
#include <stdint.h>

#define Y2_FRAME_MAX_W 8192u
#define Y2_FRAME_MAX_H 8192u

enum y2_frame_kind {
	Y2_FRAME_INVALID = -1, /* inconsistent (drop it) */
	Y2_FRAME_EMPTY = 0,    /* no pixels (size 0 or CORRUPTED; a cursor-only update) */
	Y2_FRAME_OK = 1,       /* has pixels */
};

struct y2_frame_src {
	const uint8_t *data; /* start of the mapped region (spa_data.data) */
	uint32_t maxsize;    /* size of the region (spa_data.maxsize) */
	uint32_t offset;     /* chunk.offset */
	uint32_t size;       /* chunk.size */
	int32_t stride;      /* chunk.stride */
	uint32_t flags;      /* chunk.flags (1 = CORRUPTED) */
};

/* validates s. w and h are the negotiated size (4 bytes per pixel). On OK, *row_off is set to the position of the
 * first row (bytes from data) */
enum y2_frame_kind y2_frame_check(const struct y2_frame_src *s, uint32_t w, uint32_t h, size_t *row_off,
				  const char **why);

/* copies a validated region into dst (w*4*h bytes) as packed rows */
void y2_frame_copy(const struct y2_frame_src *s, size_t row_off, uint32_t w, uint32_t h, uint8_t *dst);

/* header of one access unit in the output (--framed; 2026-12-16, plan R): 16 bytes.
 *   "Y2AU" (4 bytes), length (u32, big-endian), PTS (u64, microseconds, big-endian; all bits 1 if unknown)
 * The parent (helper-linux) knows one access unit is complete after reading just the length from the header (it
 * does not wait for the next access unit) */
#define Y2_AU_HEADER 16
#define Y2_AU_MAX (4u << 20) /* same as h264.MaxAU in helper-linux */
#define Y2_AU_PTS_NONE UINT64_MAX
/* writes the header to out. Returns -1 (writes nothing) if len is 0 or exceeds Y2_AU_MAX */
int y2_au_header(uint8_t out[Y2_AU_HEADER], size_t len, uint64_t pts_us);

/* cursor compositing (stage 4, 2026-12-15): draws the premultiplied RGBA image img (iw x ih, packed rows) onto frame
 * (w x h, stride bytes per row, 4 bytes per pixel) with its top-left corner at (x0, y0) (src-over; parts outside are
 * clipped).
 * If bgr is non-zero, frame is in B,G,R,x order (BGRx, BGRA); if 0, R,G,B,x. The 4th byte of frame is not changed.
 * Invalid arguments, such as stride < w*4 or sizes above the limits, do nothing */
void y2_frame_blend(uint8_t *frame, uint32_t w, uint32_t h, size_t stride, int bgr, const uint8_t *img, uint32_t iw,
		    uint32_t ih, int64_t x0, int64_t y0);

#endif
