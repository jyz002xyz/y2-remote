/* y2-capture: reads the PipeWire screen stream (Mutter ScreenCast, cursor-mode=metadata), passes the pixels to a
 * GStreamer pipeline through appsrc, and sends the cursor information to the parent (helper-linux) on a separate fd
 * (stage 1, 2026-12-15).
 *
 * Usage (started by the parent helper-linux; not meant to be run by hand):
 *   y2-capture --node <ID> [--pw-fd <FD>] [--cursor-fd <FD>] [--fps <N>] [--size <W>x<H>] [--keepalive-ms <N>] [--embed] [--framed] [--idr-ms <N>] -- <rest of pipeline>
 *   --embed: start with the cursor drawn into the video (can be switched while running with "embed 1" / "embed 0"
 *     on standard input; stage 4)
 *   --framed: write each access unit received from the final "appsink name=y2out" of the pipeline to standard output
 *     with a header (y2_au_header in frame.h: length and PTS) (2026-12-16, plan R; with fdsink's byte stream the
 *     parent cannot find the end of an access unit until the next one starts)
 *   Pipeline split between conversion and encoding (2026-12-16, plan R): if <rest of pipeline> contains
 *     "appsink name=y2mid" and "appsrc name=y2enc", y2-capture connects the two and paces the frames (instead of
 *     videorate). A converted frame is passed to the encoder immediately; if no new one arrives within one frame
 *     interval of --fps, the last converted frame is passed again (by reference, without converting it again).
 *     videorate holds the newest frame until the next input arrives, so when the screen stopped changing, the last
 *     change was delayed until the next resend. In this mode the source-side resend (keepalive-ms) is not done.
 *     After a new frame has been pushed on the source side and until its conversion finishes, the resend is held
 *     back (when a resend arrived a few ms before a new frame, the receiving Chrome sometimes did not show the new
 *     one, and the display was delayed until the next resend)
 *   --idr-ms <N> (with --framed): request a keyframe from the encoder when N ms have passed since the last keyframe
 *     (with paced frames this equals key-int-max; without pacing it is an upper bound so the interval does not grow
 *     too long)
 *   y2-capture --check      only checks that the required GStreamer elements exist and exits (the parent uses this
 *     to decide whether y2-capture can be used)
 *
 *   <rest of pipeline> is a list of elements written as for gst-launch-1.0 (linked after appsrc; it ends with
 *   "fdsink fd=1", or "appsink name=y2out" with --framed).
 *   It is an argument from the parent (a trusted path), not something that comes from outside.
 *
 * The only external communication: PipeWire (default connection or --pw-fd), standard input (commands from the
 * parent), standard output (the pipeline's fdsink, or --framed), --cursor-fd (cursor messages; cursor_track.h),
 * standard error (logs).
 *
 * Commands on standard input (one per line):
 *   resend   send the current format, shape and state again (when a new client connects)
 *   embed 1  draw the cursor into the video (the helper's "draw into video" mode; frames are copied and composited
 *            only while this is on)
 *   embed 0  do not draw it (default; the cursor is reported in messages and the client draws it)
 *   keyframe make the next frame a keyframe (a client's keyframe request; with --framed)
 *   Exits when standard input is closed (the parent is gone).
 *
 * Roles taken over from pipewiresrc:
 *   - format negotiation (BGRx, BGRA, RGBx, RGBA; size and max-framerate are decided by Mutter)
 *   - timestamps: appsrc do-timestamp (push time = capture time)
 *   - declaring live: appsrc is-live=true (answers downstream latency queries as live from the start; the identity
 *     element of fix plan A is not needed)
 *   - resend: no frames arrive while the screen does not change, so the last frame is resent every keepalive-ms
 *     (when the pipeline is split between conversion and encoding, the converted frame is resent every frame as
 *     described above; resending every frame on the source side redid the conversion each time and doubled the CPU
 *     use. 2026-12-16, plan R)
 *   - buffers without pixels (cursor-only updates) are not put into the pipeline
 *   - pixels are passed without copying (the fd of the MemFd shared memory is duplicated and wrapped in a
 *     GstFdMemory; since the mapping is y2-capture's own, reading stays safe even after PipeWire removes the buffer).
 *     A PipeWire buffer is returned when all references to that memory are gone.
 *     Pixels are copied only for the kind without an fd (MemPtr)
 *
 * Lock order: PipeWire thread callbacks are called with the PipeWire lock held, and take c->lock inside it
 * (PipeWire lock -> c->lock). Returning a PipeWire buffer (release_pwbuf) takes the PipeWire lock, so do not drop a
 * GstBuffer or push into appsrc while holding c->lock (on the PipeWire thread this is fine because the lock is
 * recursive)
 */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <getopt.h>
#include <inttypes.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include <gst/allocators/gstfdmemory.h>
#include <gst/app/gstappsink.h>
#include <gst/app/gstappsrc.h>
#include <gst/gst.h>
#include <gst/video/video.h>
#include <gst/video/video-event.h>
#include <sys/stat.h>
#include <glib-unix.h>
#include <pipewire/pipewire.h>
#include <spa/buffer/meta.h>
#include <spa/param/video/format-utils.h>
#include <spa/utils/result.h>

#include "cursor_meta.h"
#include "cursor_track.h"
#include "frame.h"
#include "sound.h"

#define MAX_PIPELINE_ARGS 256
#define MAX_ARG_LEN 4096
#define LOG_LIMIT 20 /* a warning of the same kind is logged only the first 20 times, then once every 1000 */

struct cap;

/* per-buffer information for PipeWire buffers (pw_buffer.user_data) */
struct pwbuf {
	struct cap *c;
	struct pw_buffer *pb;
	GstMemory *mem; /* GstFdMemory wrapping the whole fd (NULL if not MemFd: copy) */
	int in_flight;  /* handed to GStreamer and not yet returned */
	int removed;    /* removed by PipeWire (free it instead of returning it) */
};

struct cap {
	GMainLoop *main;
	GstAllocator *fdalloc;
	GQuark release_quark;
	GstElement *pipeline;
	GstAppSrc *src;
	GstElement *sink;        /* --framed appsink (sends the upstream event requesting a keyframe) */
	gint64 last_key_us;      /* time the last keyframe was written (monotonic clock; read/written with __atomic) */
	gint64 last_force_us;    /* time a keyframe was last requested (main thread only) */
	int idr_ms;              /* --idr-ms: upper bound of the keyframe interval (0: never request) */
	/* between conversion and encoding (y2mid -> y2enc); guarded by pace_lock (used from the appsink thread and the
	 * main thread) */
	GstAppSrc *enc_src;      /* y2enc; NULL if the pipeline is not split */
	GMutex pace_lock;
	GstBuffer *mid_last;     /* last converted frame */
	GstCaps *mid_caps;       /* caps set on y2enc */
	gint64 mid_push_us;      /* time of the last push into y2enc (monotonic clock) */
	uint64_t mid_new, mid_repeat;

	struct pw_thread_loop *loop;
	struct pw_context *context;
	struct pw_core *core;
	struct pw_stream *stream;
	struct spa_hook stream_listener;
	struct spa_hook core_listener;
	uint32_t node;
	int pw_fd;
	int fps;
	int keepalive_ms;
	uint32_t want_w, want_h; /* --size: the only size to ask for (0: any). A virtual monitor without fixed modes takes it */
	int framed;       /* --framed */
	int out_broken;   /* writing to standard output failed */
	uint64_t written; /* number of access units written */

	GMutex lock; /* the fields below are guarded by lock (PipeWire thread and main thread) */
	uint32_t w, h, format;
	int have_format;
	GstBuffer *last;     /* last pushed frame (used for resends; with the cursor composited when embedding) */
	GstBuffer *raw;      /* last frame (before compositing the cursor; used to composite again) */
	gsize raw_stride;    /* bytes per row of raw */
	int embed;           /* draw the cursor into the video ("embed 1" / "embed 0" on standard input, or --embed) */
	gint64 last_push_us; /* time of the last push (g_get_monotonic_time) */
	struct y2_track track;
	uint8_t *msgbuf; /* Y2_MSG_MAX */
	int cursor_fd;   /* -1: do not send */
	int cursor_broken;

	/* counters (for the log) */
	uint64_t frames, empty, invalid_frames, invalid_cursor, keepalives, pushed, copied, composed;
	int exit_code;
	volatile int stopping; /* we are stopping on purpose (an "unconnected" state then is not an error) */
};

static int should_log(uint64_t n)
{
	return n <= LOG_LIMIT || n % 1000 == 0;
}

static void log_msg(const char *fmt, ...) G_GNUC_PRINTF(1, 2);
static void log_msg(const char *fmt, ...)
{
	va_list ap;
	va_start(ap, fmt);
	fputs("y2-capture: ", stderr);
	vfprintf(stderr, fmt, ap);
	fputc('\n', stderr);
	va_end(ap);
}

/* writes everything to fd; returns -1 on failure (e.g. the parent is gone) */
static int write_all(int fd, const uint8_t *p, size_t len)
{
	while (len > 0) {
		ssize_t n = write(fd, p, len);
		if (n < 0) {
			if (errno == EINTR)
				continue;
			return -1;
		}
		p += n;
		len -= (size_t)n;
	}
	return 0;
}

static int emit_cursor(void *ctx, const uint8_t *msg, size_t len)
{
	struct cap *c = ctx;
	if (c->cursor_fd < 0 || c->cursor_broken)
		return 0;
	if (write_all(c->cursor_fd, msg, len) != 0) {
		log_msg("cannot send cursor information (%s); not sending it any more", strerror(errno));
		c->cursor_broken = 1;
	}
	return 0;
}

/* makes a copy of the last frame (a GstBuffer sharing the same pixels; call with lock held); NULL if there is none */
static GstBuffer *copy_last_locked(struct cap *c)
{
	if (c->last == NULL)
		return NULL;
	GstBuffer *b = gst_buffer_copy(c->last);
	GST_BUFFER_PTS(b) = GST_CLOCK_TIME_NONE; /* let do-timestamp set the push time */
	GST_BUFFER_DTS(b) = GST_CLOCK_TIME_NONE;
	GST_BUFFER_DURATION(b) = GST_CLOCK_TIME_NONE;
	c->last_push_us = g_get_monotonic_time();
	c->pushed++;
	return b;
}

/* --framed: writes the appsink's access unit to standard output with a header (appsink thread; only this thread
 * writes) */
static GstFlowReturn on_new_sample(GstAppSink *sink, gpointer data)
{
	struct cap *c = data;
	GstSample *s = gst_app_sink_pull_sample(sink);
	if (s == NULL)
		return GST_FLOW_EOS;
	GstBuffer *b = gst_sample_get_buffer(s);
	GstMapInfo mi;
	GstFlowReturn ret = GST_FLOW_OK;
	if (b != NULL && gst_buffer_map(b, &mi, GST_MAP_READ)) {
		uint8_t hdr[Y2_AU_HEADER];
		uint64_t pts = GST_BUFFER_PTS_IS_VALID(b) ? GST_BUFFER_PTS(b) / 1000u : Y2_AU_PTS_NONE;
		if (!GST_BUFFER_FLAG_IS_SET(b, GST_BUFFER_FLAG_DELTA_UNIT))
			__atomic_store_n(&c->last_key_us, g_get_monotonic_time(), __ATOMIC_RELAXED);
		if (y2_au_header(hdr, mi.size, pts) == 0) {
			if (write_all(1, hdr, sizeof hdr) < 0 || write_all(1, mi.data, mi.size) < 0) {
				if (!c->out_broken)
					log_msg("cannot write to standard output (%s); exiting", strerror(errno));
				c->out_broken = 1;
				g_main_loop_quit(c->main);
				ret = GST_FLOW_ERROR;
			} else {
				c->written++;
			}
		} else {
			log_msg("invalid access unit size (%zu bytes); dropping it", (size_t)mi.size);
		}
		gst_buffer_unmap(b, &mi);
	}
	gst_sample_unref(s);
	return ret;
}

/* makes a copy (by reference) of a converted frame, with the timestamps cleared so they are set again */
static GstBuffer *mid_copy(GstBuffer *b)
{
	GstBuffer *o = gst_buffer_copy(b);
	GST_BUFFER_PTS(o) = GST_CLOCK_TIME_NONE; /* let y2enc's do-timestamp set the push time */
	GST_BUFFER_DTS(o) = GST_CLOCK_TIME_NONE;
	GST_BUFFER_DURATION(o) = GST_CLOCK_TIME_NONE;
	return o;
}

/* y2mid: when a converted frame arrives, pass it to y2enc immediately and remember it as the last frame (appsink
 * thread) */
static GstFlowReturn on_mid_sample(GstAppSink *sink, gpointer data)
{
	struct cap *c = data;
	GstSample *s = gst_app_sink_pull_sample(sink);
	if (s == NULL)
		return GST_FLOW_EOS;
	GstBuffer *b = gst_sample_get_buffer(s);
	GstCaps *caps = gst_sample_get_caps(s);
	if (b == NULL || caps == NULL) {
		gst_sample_unref(s);
		return GST_FLOW_OK;
	}
	GstBuffer *old = NULL, *out = mid_copy(b);
	GstCaps *setcaps = NULL;
	g_mutex_lock(&c->pace_lock);
	if (c->mid_caps == NULL || !gst_caps_is_equal(c->mid_caps, caps)) {
		gst_caps_replace(&c->mid_caps, caps);
		setcaps = gst_caps_ref(caps);
	}
	old = c->mid_last;
	c->mid_last = gst_buffer_ref(b);
	c->mid_push_us = g_get_monotonic_time();
	c->mid_new++;
	g_mutex_unlock(&c->pace_lock);
	if (setcaps) {
		gst_app_src_set_caps(c->enc_src, setcaps);
		gst_caps_unref(setcaps);
	}
	if (old)
		gst_buffer_unref(old);
	gst_sample_unref(s);
	GstFlowReturn r = gst_app_src_push_buffer(c->enc_src, out);
	return r == GST_FLOW_FLUSHING ? GST_FLOW_FLUSHING : GST_FLOW_OK;
}

/* paces the frames (main thread; a one-shot timeout re-armed for the next scheduled time) */
static gboolean on_pace(gpointer data)
{
	struct cap *c = data;
	gint64 frame_us = 1000000 / c->fps, now = g_get_monotonic_time();
	GstBuffer *out = NULL;
	/* while a new frame has been pushed on the source side but not converted yet, hold the resend back (when a resend
	 * arrived a few ms before a new frame, the receiver (Chrome) sometimes did not show the new one, and the display
	 * was delayed until the next resend) */
	g_mutex_lock(&c->lock);
	gint64 src_push = c->last_push_us;
	g_mutex_unlock(&c->lock);
	g_mutex_lock(&c->pace_lock);
	if (src_push > c->mid_push_us && now - src_push < 30000) {
		g_mutex_unlock(&c->pace_lock);
		if (!c->stopping)
			g_timeout_add(2, on_pace, c);
		return G_SOURCE_REMOVE;
	}
	gint64 el = now - c->mid_push_us;
	if (c->mid_last != NULL && el >= frame_us - 500) {
		out = mid_copy(c->mid_last);
		c->mid_push_us = now;
		c->mid_repeat++;
		el = 0;
	}
	gint64 wait_us = CLAMP(frame_us - el, 1000, frame_us);
	g_mutex_unlock(&c->pace_lock);
	if (out != NULL)
		gst_app_src_push_buffer(c->enc_src, out);
	if (!c->stopping)
		g_timeout_add((guint)((wait_us + 999) / 1000), on_pace, c);
	return G_SOURCE_REMOVE;
}

/* requests a keyframe (main thread): sent upstream from the appsink, so the encoder makes its next input a keyframe */
static void force_key(struct cap *c)
{
	if (c->sink == NULL)
		return;
	c->last_force_us = g_get_monotonic_time();
	gst_element_send_event(c->sink, gst_video_event_new_upstream_force_key_unit(GST_CLOCK_TIME_NONE, TRUE, 0));
}

/* pushes b (ownership is transferred). Call without c->lock held (returning a buffer dropped from the queue takes the
 * PipeWire lock) */
static void push(struct cap *c, GstBuffer *b)
{
	if (b == NULL)
		return;
	GstFlowReturn r = gst_app_src_push_buffer(c->src, b);
	if (r != GST_FLOW_OK && r != GST_FLOW_FLUSHING)
		log_msg("cannot push frame (%s)", gst_flow_get_name(r));
}

/* returns the PipeWire buffer when GStreamer releases the pixel memory (may be called from any thread) */
static void release_pwbuf(gpointer data)
{
	struct pwbuf *p = data;
	struct cap *c = p->c;
	pw_thread_loop_lock(c->loop);
	p->in_flight = 0;
	if (p->removed)
		g_free(p);
	else
		pw_stream_queue_buffer(c->stream, p->pb);
	pw_thread_loop_unlock(c->loop);
}

static void on_add_buffer(void *data, struct pw_buffer *pb)
{
	struct cap *c = data;
	struct pwbuf *p = g_new0(struct pwbuf, 1);
	p->c = c;
	p->pb = pb;
	pb->user_data = p;
	struct spa_buffer *b = pb->buffer;
	if (b == NULL || b->n_datas < 1 || b->datas == NULL)
		return;
	struct spa_data *d = &b->datas[0];
	if (d->type != SPA_DATA_MemFd || d->fd < 0 || d->maxsize == 0)
		return; /* copy */
	uint64_t need = (uint64_t)d->mapoffset + d->maxsize;
	int fd = fcntl((int)d->fd, F_DUPFD_CLOEXEC, 3);
	struct stat st;
	if (fd < 0 || fstat(fd, &st) != 0 || st.st_size < 0 || (uint64_t)st.st_size < need) {
		if (fd >= 0)
			close(fd);
		log_msg("cannot wrap shared memory (copying instead)");
		return;
	}
	/* the GstFdMemory owns fd and closes it when the memory is freed */
	p->mem = gst_fd_allocator_alloc(c->fdalloc, fd, (gsize)need, GST_FD_MEMORY_FLAG_NONE);
	if (p->mem == NULL)
		close(fd);
}

static void on_remove_buffer(void *data, struct pw_buffer *pb)
{
	(void)data;
	struct pwbuf *p = pb->user_data;
	if (p == NULL)
		return;
	pb->user_data = NULL;
	if (p->mem)
		gst_memory_unref(p->mem); /* each piece handed to GStreamer holds its own reference */
	p->mem = NULL;
	if (p->in_flight)
		p->removed = 1; /* free it when it comes back */
	else
		g_free(p);
}

static const char *gst_format_name(uint32_t f)
{
	switch (f) {
	case SPA_VIDEO_FORMAT_BGRx: return "BGRx";
	case SPA_VIDEO_FORMAT_BGRA: return "BGRA";
	case SPA_VIDEO_FORMAT_RGBx: return "RGBx";
	case SPA_VIDEO_FORMAT_RGBA: return "RGBA";
	default: return NULL;
	}
}

static int is_bgr(uint32_t f) { return f == SPA_VIDEO_FORMAT_BGRx || f == SPA_VIDEO_FORMAT_BGRA; }

/* makes a new frame with the cursor composited onto raw (call with lock held; NULL if it cannot be made).
 * raw is only read (it may be shared memory passed without copying, so never write to it) */
static GstBuffer *compose_locked(struct cap *c)
{
	if (c->raw == NULL || !c->have_format)
		return NULL;
	GstBuffer *out = gst_buffer_new_allocate(NULL, (gsize)c->w * c->h * 4u, NULL);
	if (out == NULL)
		return NULL;
	GstMapInfo src, dst;
	if (!gst_buffer_map(c->raw, &src, GST_MAP_READ)) {
		gst_buffer_unref(out);
		return NULL;
	}
	if (!gst_buffer_map(out, &dst, GST_MAP_WRITE)) {
		gst_buffer_unmap(c->raw, &src);
		gst_buffer_unref(out);
		return NULL;
	}
	gsize row = (gsize)c->w * 4u;
	if (c->raw_stride < row || src.size < c->raw_stride * (c->h - 1u) + row) {
		gst_buffer_unmap(out, &dst);
		gst_buffer_unmap(c->raw, &src);
		gst_buffer_unref(out);
		return NULL;
	}
	for (uint32_t y = 0; y < c->h; y++)
		memcpy(dst.data + (gsize)y * row, src.data + (gsize)y * c->raw_stride, row);
	gst_buffer_unmap(c->raw, &src);
	const struct y2_track *t = &c->track;
	if (t->visible && t->shape_id != 0 && t->img_w > 0 && t->img_h > 0)
		y2_frame_blend(dst.data, c->w, c->h, row, is_bgr(c->format), t->img, t->img_w, t->img_h,
			       (int64_t)t->x - t->hot_x, (int64_t)t->y - t->hot_y);
	gst_buffer_unmap(out, &dst);
	c->composed++;
	return out;
}

/* when embedding, composites again from raw into last, and returns a copy to push (call with lock held); *old is set
 * to the previous last, to be released */
static GstBuffer *recompose_locked(struct cap *c, GstBuffer **old)
{
	*old = NULL;
	GstBuffer *nb = c->embed ? compose_locked(c) : (c->raw ? gst_buffer_ref(c->raw) : NULL);
	if (nb == NULL)
		return NULL;
	*old = c->last;
	c->last = nb;
	return copy_last_locked(c);
}

static void on_process(void *data)
{
	struct cap *c = data;
	struct pw_buffer *pb = pw_stream_dequeue_buffer(c->stream);
	if (pb == NULL)
		return;
	struct spa_buffer *buf = pb->buffer;
	struct pwbuf *pbi = pb->user_data;
	GstBuffer *gb = NULL, *topush = NULL, *old = NULL, *old_raw = NULL;
	int requeue = 1;

	int cursor_moved = 0;
	g_mutex_lock(&c->lock);
	c->frames++;
	if (buf == NULL || buf->n_datas < 1 || buf->datas == NULL || buf->datas[0].chunk == NULL) {
		if (should_log(++c->invalid_frames))
			log_msg("dropped a buffer without data");
		goto done;
	}
	/* cursor (may be attached to any buffer) */
	struct spa_meta *m = spa_buffer_find_meta(buf, SPA_META_Cursor);
	if (m != NULL) {
		struct y2_cursor cur;
		const char *why = NULL;
		enum y2_cursor_kind k = y2_cursor_parse(m->data, m->size, &cur, &why);
		if (k == Y2_CURSOR_INVALID) {
			if (should_log(++c->invalid_cursor))
				log_msg("dropped cursor metadata (%s; meta size %u)", why ? why : "?", m->size);
		} else {
			struct y2_track before = {.visible = c->track.visible, .shape_id = c->track.shape_id,
						  .x = c->track.x, .y = c->track.y};
			y2_track_update(&c->track, k, &cur, c->msgbuf, emit_cursor, c);
			cursor_moved = before.visible != c->track.visible || before.shape_id != c->track.shape_id ||
				       before.x != c->track.x || before.y != c->track.y;
		}
	}
	/* pixels */
	struct spa_data *d = &buf->datas[0];
	struct y2_frame_src fs = {
		.data = d->data,
		.maxsize = d->maxsize,
		.offset = d->chunk->offset,
		.size = d->chunk->size,
		.stride = d->chunk->stride,
		.flags = d->chunk->flags & SPA_CHUNK_FLAG_CORRUPTED ? 1u : 0u,
	};
	size_t row_off = 0;
	const char *why = NULL;
	enum y2_frame_kind fk = c->have_format ? y2_frame_check(&fs, c->w, c->h, &row_off, &why) : Y2_FRAME_EMPTY;
	if (fk == Y2_FRAME_EMPTY) {
		c->empty++;
		/* cursor-only update: when embedding, composite it onto the last frame again and send that */
		if (c->embed && cursor_moved)
			topush = recompose_locked(c, &old);
		goto done;
	}
	if (fk == Y2_FRAME_INVALID) {
		if (should_log(++c->invalid_frames))
			log_msg("dropped a frame with an inconsistent pixel region (%s; offset %u size %u maxsize %u stride %d)", why,
				fs.offset, fs.size, fs.maxsize, fs.stride);
		goto done;
	}
	if (pbi != NULL && pbi->mem != NULL && !pbi->in_flight) {
		/* pass without copying: the position in the fd is mapoffset + row_off (y2_frame_check verified that it fits in
		 * maxsize) */
		gsize region = (gsize)fs.stride * (c->h - 1u) + (gsize)c->w * 4u;
		GstMemory *gm = gst_memory_share(pbi->mem, (gssize)(d->mapoffset + row_off), (gssize)region);
		GST_MINI_OBJECT_FLAG_SET(gm, GST_MEMORY_FLAG_READONLY);
		gst_mini_object_set_qdata(GST_MINI_OBJECT_CAST(gm), c->release_quark, pbi, release_pwbuf);
		pbi->in_flight = 1;
		requeue = 0;
		gb = gst_buffer_new();
		gst_buffer_append_memory(gb, gm);
		gsize offs[GST_VIDEO_MAX_PLANES] = {0};
		gint strides[GST_VIDEO_MAX_PLANES] = {fs.stride};
		gst_buffer_add_video_meta_full(gb, GST_VIDEO_FRAME_FLAG_NONE,
					       gst_video_format_from_string(gst_format_name(c->format)), c->w, c->h, 1,
					       offs, strides);
		c->raw_stride = (gsize)fs.stride;
	} else {
		gb = gst_buffer_new_allocate(NULL, (gsize)c->w * c->h * 4u, NULL);
		if (gb == NULL) {
			log_msg("cannot allocate a frame buffer");
			goto done;
		}
		GstMapInfo mi;
		if (!gst_buffer_map(gb, &mi, GST_MAP_WRITE)) {
			gst_buffer_unref(gb);
			gb = NULL;
			goto done;
		}
		y2_frame_copy(&fs, row_off, c->w, c->h, mi.data);
		gst_buffer_unmap(gb, &mi);
		c->copied++;
		c->raw_stride = (gsize)c->w * 4u;
	}
	old_raw = c->raw;
	c->raw = gb; /* ownership moves to raw */
	topush = recompose_locked(c, &old);
done:
	g_mutex_unlock(&c->lock);
	/* this is the PipeWire thread (holding the PipeWire lock; it is recursive, so returning a buffer may take it
	 * again) */
	if (old)
		gst_buffer_unref(old);
	if (old_raw)
		gst_buffer_unref(old_raw);
	push(c, topush);
	if (requeue)
		pw_stream_queue_buffer(c->stream, pb);
}

#define CURSOR_META_SIZE(w, h) (sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap) + (w) * (h) * 4)

static void on_param_changed(void *data, uint32_t id, const struct spa_pod *param)
{
	struct cap *c = data;
	if (param == NULL || id != SPA_PARAM_Format)
		return;
	struct spa_video_info_raw info;
	if (spa_format_video_raw_parse(param, &info) < 0 || gst_format_name(info.format) == NULL ||
	    info.size.width == 0 || info.size.height == 0 || info.size.width > Y2_FRAME_MAX_W ||
	    info.size.height > Y2_FRAME_MAX_H) {
		log_msg("the negotiated format cannot be used");
		pw_stream_set_error(c->stream, -EINVAL, "unsupported format");
		return;
	}
	g_mutex_lock(&c->lock);
	c->w = info.size.width;
	c->h = info.size.height;
	c->format = info.format;
	c->have_format = 1;
	GstBuffer *old = c->last, *old_raw = c->raw;
	c->last = NULL;
	c->raw = NULL;
	size_t n = y2_msg_format(c->msgbuf, c->w, c->h);
	emit_cursor(c, c->msgbuf, n);
	g_mutex_unlock(&c->lock);
	if (old)
		gst_buffer_unref(old); /* PipeWire thread (the lock is recursive) */
	if (old_raw)
		gst_buffer_unref(old_raw);

	GstCaps *caps = gst_caps_new_simple("video/x-raw", "format", G_TYPE_STRING, gst_format_name(info.format), "width",
					    G_TYPE_INT, (int)info.size.width, "height", G_TYPE_INT, (int)info.size.height,
					    "framerate", GST_TYPE_FRACTION, 0, 1, NULL);
	gst_app_src_set_caps(c->src, caps);
	gst_caps_unref(caps);
	log_msg("format %s %ux%u (max-framerate %u/%u)", gst_format_name(info.format), info.size.width, info.size.height,
		info.max_framerate.num, info.max_framerate.denom);

	uint32_t stride = info.size.width * 4u;
	uint8_t pod[1024];
	struct spa_pod_builder b = SPA_POD_BUILDER_INIT(pod, sizeof(pod));
	const struct spa_pod *params[3];
	params[0] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_ParamBuffers, SPA_PARAM_Buffers,
		SPA_PARAM_BUFFERS_buffers, SPA_POD_CHOICE_RANGE_Int(8, 2, 16),
		SPA_PARAM_BUFFERS_blocks, SPA_POD_Int(1),
		SPA_PARAM_BUFFERS_size, SPA_POD_Int((int)(stride * info.size.height)),
		SPA_PARAM_BUFFERS_stride, SPA_POD_Int((int)stride),
		SPA_PARAM_BUFFERS_dataType, SPA_POD_CHOICE_FLAGS_Int((1 << SPA_DATA_MemFd) | (1 << SPA_DATA_MemPtr)));
	params[1] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_ParamMeta, SPA_PARAM_Meta,
		SPA_PARAM_META_type, SPA_POD_Id(SPA_META_Header),
		SPA_PARAM_META_size, SPA_POD_Int(sizeof(struct spa_meta_header)));
	params[2] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_ParamMeta, SPA_PARAM_Meta,
		SPA_PARAM_META_type, SPA_POD_Id(SPA_META_Cursor),
		SPA_PARAM_META_size, SPA_POD_CHOICE_RANGE_Int((int)CURSOR_META_SIZE(384, 384),
			(int)sizeof(struct spa_meta_cursor), (int)CURSOR_META_SIZE(384, 384)));
	pw_stream_update_params(c->stream, params, 3);
}

static gboolean quit_idle(gpointer data)
{
	struct cap *c = data;
	g_main_loop_quit(c->main);
	return G_SOURCE_REMOVE;
}

static void on_state_changed(void *data, enum pw_stream_state old, enum pw_stream_state state, const char *error)
{
	struct cap *c = data;
	(void)old;
	log_msg("PipeWire stream: %s%s%s", pw_stream_state_as_string(state), error ? " " : "", error ? error : "");
	if (state == PW_STREAM_STATE_ERROR || (state == PW_STREAM_STATE_UNCONNECTED && !c->stopping)) {
		c->exit_code = 1;
		g_idle_add(quit_idle, c);
	}
}

static const struct pw_stream_events stream_events = {
	PW_VERSION_STREAM_EVENTS,
	.state_changed = on_state_changed,
	.param_changed = on_param_changed,
	.add_buffer = on_add_buffer,
	.remove_buffer = on_remove_buffer,
	.process = on_process,
};

static void on_core_error(void *data, uint32_t id, int seq, int res, const char *message)
{
	struct cap *c = data;
	(void)seq;
	log_msg("PipeWire error (id %u): %s (%s)", id, message ? message : "", spa_strerror(res));
	if (id == PW_ID_CORE) {
		c->exit_code = 1;
		g_idle_add(quit_idle, c);
	}
}

static const struct pw_core_events core_events = {
	PW_VERSION_CORE_EVENTS,
	.error = on_core_error,
};

/* resend: when keepalive-ms has passed since the last push, push the last frame again */
static gboolean on_keepalive(gpointer data)
{
	struct cap *c = data;
	GstBuffer *b = NULL;
	g_mutex_lock(&c->lock);
	/* when split between conversion and encoding, pacing is done by on_pace (without converting again) */
	if (c->enc_src == NULL && c->last && g_get_monotonic_time() - c->last_push_us >= (gint64)c->keepalive_ms * 1000) {
		c->keepalives++;
		b = copy_last_locked(c);
	}
	g_mutex_unlock(&c->lock);
	push(c, b);
	/* upper bound of the keyframe interval (do not request again while a request is still on its way) */
	if (c->sink != NULL && c->idr_ms > 0) {
		gint64 now = g_get_monotonic_time(), lim = (gint64)c->idr_ms * 1000;
		gint64 key = __atomic_load_n(&c->last_key_us, __ATOMIC_RELAXED);
		if (key != 0 && now - key >= lim && now - c->last_force_us >= lim / 2)
			force_key(c);
	}
	return G_SOURCE_CONTINUE;
}

/* 2 seconds after start, logs the result of the same latency query the encoder sends upstream (to the peer of the
 * encoder's sink pad). The VA-API encoders hold their output back by 4 frames unless this answers live
 * (investigated 2026-12-15) */
static gboolean log_latency(gpointer data)
{
	struct cap *c = data;
	GstIterator *it = gst_bin_iterate_recurse(GST_BIN(c->pipeline));
	GValue v = G_VALUE_INIT;
	int done = 0;
	while (!done && gst_iterator_next(it, &v) == GST_ITERATOR_OK) {
		GstElement *e = g_value_get_object(&v);
		GstElementFactory *f = gst_element_get_factory(e);
		const gchar *klass = f ? gst_element_factory_get_metadata(f, GST_ELEMENT_METADATA_KLASS) : NULL;
		if (klass && strstr(klass, "Encoder")) {
			GstPad *pad = gst_element_get_static_pad(e, "sink");
			GstQuery *q = gst_query_new_latency();
			if (pad && gst_pad_peer_query(pad, q)) {
				gboolean live;
				GstClockTime min, max;
				gst_query_parse_latency(q, &live, &min, &max);
				log_msg("upstream latency of encoder %s: live %d, min %.1f ms", GST_OBJECT_NAME(e), live,
					GST_CLOCK_TIME_IS_VALID(min) ? (double)min / 1e6 : -1.0);
			}
			gst_query_unref(q);
			if (pad)
				gst_object_unref(pad);
			done = 1;
		}
		g_value_reset(&v);
	}
	g_value_unset(&v);
	gst_iterator_free(it);
	return G_SOURCE_REMOVE;
}

static gboolean on_stdin(GIOChannel *ch, GIOCondition cond, gpointer data)
{
	struct cap *c = data;
	(void)cond;
	gchar *line = NULL;
	gsize len = 0;
	GIOStatus st = g_io_channel_read_line(ch, &line, &len, NULL, NULL);
	if (st == G_IO_STATUS_EOF || st == G_IO_STATUS_ERROR) {
		log_msg("standard input closed (parent is gone); exiting");
		g_main_loop_quit(c->main);
		return G_SOURCE_REMOVE;
	}
	if (st == G_IO_STATUS_NORMAL && line != NULL) {
		g_strchomp(line);
		if (strcmp(line, "resend") == 0) {
			g_mutex_lock(&c->lock);
			if (c->have_format) {
				size_t n = y2_msg_format(c->msgbuf, c->w, c->h);
				emit_cursor(c, c->msgbuf, n);
			}
			y2_track_resend(&c->track, c->msgbuf, emit_cursor, c);
			g_mutex_unlock(&c->lock);
		} else if (strcmp(line, "keyframe") == 0) {
			force_key(c);
		} else if (strcmp(line, "embed 1") == 0 || strcmp(line, "embed 0") == 0) {
			/* switch drawing the cursor into the video; rebuild from the current frame and send it right away */
			GstBuffer *old = NULL, *b = NULL;
			g_mutex_lock(&c->lock);
			int want = line[6] == '1';
			if (want != c->embed) {
				c->embed = want;
				b = recompose_locked(c, &old);
			}
			g_mutex_unlock(&c->lock);
			if (old)
				gst_buffer_unref(old);
			push(c, b);
			log_msg("cursor embedding %s", want ? "on" : "off");
		} else if (len > 0) {
			log_msg("ignored an unknown command");
		}
	}
	g_free(line);
	return G_SOURCE_CONTINUE;
}

static gboolean on_bus(GstBus *bus, GstMessage *msg, gpointer data)
{
	struct cap *c = data;
	(void)bus;
	switch (GST_MESSAGE_TYPE(msg)) {
	case GST_MESSAGE_ERROR: {
		GError *err = NULL;
		gchar *dbg = NULL;
		gst_message_parse_error(msg, &err, &dbg);
		log_msg("GStreamer error (%s): %s", GST_OBJECT_NAME(msg->src), err ? err->message : "?");
		g_clear_error(&err);
		g_free(dbg);
		c->exit_code = 1;
		g_main_loop_quit(c->main);
		break;
	}
	case GST_MESSAGE_EOS:
		g_main_loop_quit(c->main);
		break;
	default:
		break;
	}
	return G_SOURCE_CONTINUE;
}

static gboolean on_signal(gpointer data)
{
	struct cap *c = data;
	g_main_loop_quit(c->main);
	return G_SOURCE_CONTINUE;
}

static int parse_int(const char *s, long lo, long hi, long *out)
{
	char *end;
	errno = 0;
	long v = strtol(s, &end, 10);
	if (errno != 0 || end == s || *end != '\0' || v < lo || v > hi)
		return -1;
	*out = v;
	return 0;
}

/* parse_size reads "WIDTHxHEIGHT" (the same digits only: no spaces, signs or leading zeros) */
static int parse_size(const char *s, uint32_t *w, uint32_t *h)
{
	unsigned int a, b;
	char back[32];
	if (sscanf(s, "%5ux%5u", &a, &b) != 2)
		return -1;
	(void)snprintf(back, sizeof(back), "%ux%u", a, b);
	if (strcmp(s, back) != 0 || a < 16 || b < 16 || a > Y2_FRAME_MAX_W || b > Y2_FRAME_MAX_H)
		return -1;
	*w = a;
	*h = b;
	return 0;
}

static int check_elements(void)
{
	const char *need[] = {"appsrc", "appsink", "fdsink", "videoconvert", NULL};
	int ok = 1;
	for (int i = 0; need[i]; i++) {
		GstElementFactory *f = gst_element_factory_find(need[i]);
		if (f == NULL) {
			log_msg("GStreamer element %s is missing", need[i]);
			ok = 0;
		} else {
			gst_object_unref(f);
		}
	}
	return ok ? 0 : 1;
}

static int usage(const char *argv0)
{
	fprintf(stderr,
		"usage: %s --node <ID> [--pw-fd <FD>] [--cursor-fd <FD>] [--fps <N>] [--size <W>x<H>] [--keepalive-ms <N>] [--embed] [--framed] [--idr-ms <N>] -- <rest of pipeline>\n"
		"        %s --check\n"
		"        %s --sound | --check-sound   (sound.c)\n",
		argv0, argv0, argv0);
	return 2;
}

int main(int argc, char **argv)
{
	if (argc == 2 && (strcmp(argv[1], "--sound") == 0 || strcmp(argv[1], "--check-sound") == 0))
		return y2_sound_main(argv[1][2] == 'c');
	struct cap c = {.pw_fd = -1, .cursor_fd = -1, .fps = 30, .keepalive_ms = 100};
	long v;
	int have_node = 0, check = 0;
	static const struct option opts[] = {
		{"node", required_argument, NULL, 'n'},
		{"pw-fd", required_argument, NULL, 'p'},
		{"cursor-fd", required_argument, NULL, 'c'},
		{"fps", required_argument, NULL, 'f'},
		{"keepalive-ms", required_argument, NULL, 'k'},
		{"check", no_argument, NULL, 'C'},
		{"embed", no_argument, NULL, 'E'},
		{"framed", no_argument, NULL, 'O'},
		{"idr-ms", required_argument, NULL, 'I'},
		{"size", required_argument, NULL, 'S'},
		{NULL, 0, NULL, 0},
	};
	int o;
	while ((o = getopt_long(argc, argv, "+", opts, NULL)) != -1) {
		switch (o) {
		case 'n':
			if (parse_int(optarg, 0, (long)UINT32_MAX - 1, &v) < 0)
				return usage(argv[0]);
			c.node = (uint32_t)v;
			have_node = 1;
			break;
		case 'p':
			if (parse_int(optarg, 3, 1023, &v) < 0)
				return usage(argv[0]);
			c.pw_fd = (int)v;
			break;
		case 'c':
			if (parse_int(optarg, 3, 1023, &v) < 0)
				return usage(argv[0]);
			c.cursor_fd = (int)v;
			break;
		case 'f':
			if (parse_int(optarg, 1, 60, &v) < 0)
				return usage(argv[0]);
			c.fps = (int)v;
			break;
		case 'k':
			if (parse_int(optarg, 10, 10000, &v) < 0)
				return usage(argv[0]);
			c.keepalive_ms = (int)v;
			break;
		case 'C':
			check = 1;
			break;
		case 'E':
			c.embed = 1;
			break;
		case 'O':
			c.framed = 1;
			break;
		case 'I':
			if (parse_int(optarg, 0, 60000, &v) < 0)
				return usage(argv[0]);
			c.idr_ms = (int)v;
			break;
		case 'S':
			if (parse_size(optarg, &c.want_w, &c.want_h) < 0)
				return usage(argv[0]);
			break;
		default:
			return usage(argv[0]);
		}
	}
	gst_init(NULL, NULL);
	if (check)
		return check_elements();
	if (!have_node || optind >= argc)
		return usage(argv[0]);
	int nrest = argc - optind;
	if (nrest > MAX_PIPELINE_ARGS)
		return usage(argv[0]);
	for (int i = optind; i < argc; i++)
		if (strlen(argv[i]) > MAX_ARG_LEN)
			return usage(argv[0]);
	if (c.cursor_fd >= 0) {
		if (fcntl(c.cursor_fd, F_GETFD) < 0) {
			log_msg("--cursor-fd %d is not open", c.cursor_fd);
			return 2;
		}
		(void)fcntl(c.cursor_fd, F_SETFD, FD_CLOEXEC);
	}
	signal(SIGPIPE, SIG_IGN);

	/* pipeline: appsrc name=y2src ! <rest> */
	gchar **pargv = g_new0(gchar *, (gsize)nrest + 4);
	pargv[0] = g_strdup("appsrc");
	pargv[1] = g_strdup("name=y2src");
	pargv[2] = g_strdup("!");
	for (int i = 0; i < nrest; i++)
		pargv[3 + i] = g_strdup(argv[optind + i]);
	GError *perr = NULL;
	c.pipeline = gst_parse_launchv((const gchar **)pargv, &perr);
	g_strfreev(pargv);
	if (c.pipeline == NULL || perr != NULL) {
		log_msg("cannot create pipeline: %s", perr ? perr->message : "?");
		g_clear_error(&perr);
		return 1;
	}
	GstElement *srcel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2src");
	if (srcel == NULL || !GST_IS_APP_SRC(srcel)) {
		log_msg("appsrc not found");
		return 1;
	}
	c.src = GST_APP_SRC(srcel);
	/* live, timestamps are the push time, queue of up to 3 buffers (older ones are dropped beyond that) */
	g_object_set(srcel, "is-live", TRUE, "format", GST_FORMAT_TIME, "do-timestamp", TRUE, "max-buffers", (guint64)3,
		     "leaky-type", 2 /* GST_APP_LEAKY_TYPE_DOWNSTREAM */, "block", FALSE, NULL);

	if (c.framed) {
		GstElement *sinkel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2out");
		if (sinkel == NULL || !GST_IS_APP_SINK(sinkel)) {
			log_msg("--framed requires \"appsink name=y2out\" at the end of the pipeline");
			return 1;
		}
		/* no clock sync: write as soon as a sample arrives */
		g_object_set(sinkel, "sync", FALSE, "async", FALSE, "max-buffers", 0u, "drop", FALSE, NULL);
		GstAppSinkCallbacks cb = {.new_sample = on_new_sample};
		gst_app_sink_set_callbacks(GST_APP_SINK(sinkel), &cb, &c, NULL);
		c.sink = sinkel; /* kept until the end */
		signal(SIGPIPE, SIG_IGN); /* write returns EPIPE when the parent is gone */
	}

	GstElement *midel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2mid");
	GstElement *encel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2enc");
	if ((midel != NULL) != (encel != NULL) || (midel != NULL && (!GST_IS_APP_SINK(midel) || !GST_IS_APP_SRC(encel)))) {
		log_msg("\"appsink name=y2mid\" and \"appsrc name=y2enc\" must be used together");
		return 1;
	}
	g_mutex_init(&c.pace_lock);
	if (midel != NULL) {
		c.enc_src = GST_APP_SRC(encel);
		/* async=false: in a pipeline with two flows, this sink must not hold the first buffer and wait forever for
		 * the transition to PLAYING */
		g_object_set(midel, "sync", FALSE, "async", FALSE, "max-buffers", 2u, "drop", FALSE, NULL);
		g_object_set(encel, "is-live", TRUE, "format", GST_FORMAT_TIME, "do-timestamp", TRUE, "max-buffers", (guint64)3,
			     "leaky-type", 2 /* GST_APP_LEAKY_TYPE_DOWNSTREAM */, "block", FALSE, NULL);
		GstAppSinkCallbacks mcb = {.new_sample = on_mid_sample};
		gst_app_sink_set_callbacks(GST_APP_SINK(midel), &mcb, &c, NULL);
		gst_object_unref(midel);
	}

	g_mutex_init(&c.lock);
	c.fdalloc = gst_fd_allocator_new();
	c.release_quark = g_quark_from_static_string("y2-capture-pwbuf");
	y2_track_init(&c.track);
	c.msgbuf = g_malloc(Y2_MSG_MAX);
	c.main = g_main_loop_new(NULL, FALSE);
	GstBus *bus = gst_element_get_bus(c.pipeline);
	gst_bus_add_watch(bus, on_bus, &c);
	gst_object_unref(bus);
	g_unix_signal_add(SIGINT, on_signal, &c);
	g_unix_signal_add(SIGTERM, on_signal, &c);
	GIOChannel *in = g_io_channel_unix_new(0);
	g_io_add_watch(in, G_IO_IN | G_IO_HUP | G_IO_ERR, on_stdin, &c);
	guint ka = g_timeout_add(c.keepalive_ms / 4 > 5 ? (guint)c.keepalive_ms / 4 : 5u, on_keepalive, &c);
	if (c.enc_src != NULL)
		g_timeout_add((guint)(1000 / c.fps), on_pace, &c);

	if (gst_element_set_state(c.pipeline, GST_STATE_PLAYING) == GST_STATE_CHANGE_FAILURE) {
		log_msg("cannot start pipeline");
		return 1;
	}

	pw_init(NULL, NULL);
	c.loop = pw_thread_loop_new("y2-capture", NULL);
	c.context = pw_context_new(pw_thread_loop_get_loop(c.loop), NULL, 0);
	if (c.loop == NULL || c.context == NULL) {
		log_msg("cannot initialize PipeWire");
		return 1;
	}
	if (pw_thread_loop_start(c.loop) < 0) {
		log_msg("cannot start PipeWire thread");
		return 1;
	}
	pw_thread_loop_lock(c.loop);
	c.core = c.pw_fd >= 0 ? pw_context_connect_fd(c.context, fcntl(c.pw_fd, F_DUPFD_CLOEXEC, 3), NULL, 0)
			      : pw_context_connect(c.context, NULL, 0);
	if (c.core == NULL) {
		pw_thread_loop_unlock(c.loop);
		log_msg("cannot connect to PipeWire");
		return 1;
	}
	pw_core_add_listener(c.core, &c.core_listener, &core_events, &c);
	c.stream = pw_stream_new(c.core, "y2-capture",
				 pw_properties_new(PW_KEY_MEDIA_TYPE, "Video", PW_KEY_MEDIA_CATEGORY, "Capture",
						   PW_KEY_MEDIA_ROLE, "Screen", NULL));
	if (c.stream == NULL) {
		pw_thread_loop_unlock(c.loop);
		log_msg("cannot create PipeWire stream");
		return 1;
	}
	pw_stream_add_listener(c.stream, &c.stream_listener, &stream_events, &c);
	uint8_t pod[1024];
	struct spa_pod_builder b = SPA_POD_BUILDER_INIT(pod, sizeof(pod));
	const struct spa_pod *params[1];
	struct spa_rectangle size = SPA_RECTANGLE(1280, 720), least = SPA_RECTANGLE(1, 1),
			     most = SPA_RECTANGLE(Y2_FRAME_MAX_W, Y2_FRAME_MAX_H);
	if (c.want_w != 0)
		size = least = most = SPA_RECTANGLE(c.want_w, c.want_h);
	params[0] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_Format, SPA_PARAM_EnumFormat,
		SPA_FORMAT_mediaType, SPA_POD_Id(SPA_MEDIA_TYPE_video),
		SPA_FORMAT_mediaSubtype, SPA_POD_Id(SPA_MEDIA_SUBTYPE_raw),
		SPA_FORMAT_VIDEO_format, SPA_POD_CHOICE_ENUM_Id(5, SPA_VIDEO_FORMAT_BGRx, SPA_VIDEO_FORMAT_BGRx,
			SPA_VIDEO_FORMAT_BGRA, SPA_VIDEO_FORMAT_RGBx, SPA_VIDEO_FORMAT_RGBA),
		SPA_FORMAT_VIDEO_size, SPA_POD_CHOICE_RANGE_Rectangle(&size, &least, &most),
		/* Mutter uses 0/1 (variable). Use a range so it also negotiates with producers of a fixed rate (such as
		 * pipewiresink in tests) */
		SPA_FORMAT_VIDEO_framerate, SPA_POD_CHOICE_RANGE_Fraction(&SPA_FRACTION(0, 1), &SPA_FRACTION(0, 1),
			&SPA_FRACTION(1000, 1)),
		SPA_FORMAT_VIDEO_maxFramerate, SPA_POD_CHOICE_RANGE_Fraction(&SPA_FRACTION((uint32_t)c.fps, 1),
			&SPA_FRACTION(1, 1), &SPA_FRACTION((uint32_t)c.fps, 1)));
	/* pass the node ID as target_id (a number in PW_KEY_TARGET_OBJECT is interpreted as object.serial; recorded in
	 * stage 0) */
	if (pw_stream_connect(c.stream, PW_DIRECTION_INPUT, c.node, PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS,
			      params, 1) < 0) {
		pw_thread_loop_unlock(c.loop);
		log_msg("cannot connect PipeWire stream");
		return 1;
	}
	pw_thread_loop_unlock(c.loop);
	g_timeout_add_seconds(2, log_latency, &c);
	log_msg("started (node %u, fps %d, keepalive %d ms)", c.node, c.fps, c.keepalive_ms);

	g_main_loop_run(c.main);

	c.stopping = 1;
	g_source_remove(ka);
	/* first stop PipeWire (no new buffers), then stop the pipeline so GStreamer releases the pixels it holds (the
	 * PipeWire buffers are returned), release the last frame too, and only then destroy the stream */
	pw_thread_loop_lock(c.loop);
	pw_stream_set_active(c.stream, false);
	pw_thread_loop_unlock(c.loop);
	gst_app_src_end_of_stream(c.src);
	gst_element_set_state(c.pipeline, GST_STATE_NULL);
	g_mutex_lock(&c.lock);
	GstBuffer *last = c.last, *raw = c.raw;
	c.last = NULL;
	c.raw = NULL;
	g_mutex_unlock(&c.lock);
	if (last)
		gst_buffer_unref(last);
	if (raw)
		gst_buffer_unref(raw);
	pw_thread_loop_lock(c.loop);
	pw_stream_destroy(c.stream);
	pw_core_disconnect(c.core);
	pw_thread_loop_unlock(c.loop);
	pw_thread_loop_stop(c.loop);
	pw_context_destroy(c.context);
	pw_thread_loop_destroy(c.loop);
	pw_deinit();
	log_msg("exited (buffers %" PRIu64 ", no pixels %" PRIu64 ", pushed %" PRIu64 ", resent %" PRIu64 ", copied %" PRIu64
		", composited %" PRIu64 ", dropped frames %" PRIu64 ", dropped cursors %" PRIu64 ", access units written %" PRIu64
		", converted frames %" PRIu64 ", converted resent %" PRIu64 ")",
		c.frames, c.empty, c.pushed, c.keepalives, c.copied, c.composed, c.invalid_frames, c.invalid_cursor, c.written,
		c.mid_new, c.mid_repeat);
	gst_object_unref(c.fdalloc);
	if (c.sink)
		gst_object_unref(c.sink);
	g_mutex_lock(&c.pace_lock);
	GstBuffer *ml = c.mid_last;
	c.mid_last = NULL;
	g_mutex_unlock(&c.pace_lock);
	if (ml)
		gst_buffer_unref(ml);
	if (c.mid_caps)
		gst_caps_unref(c.mid_caps);
	if (c.enc_src)
		gst_object_unref(c.enc_src);
	gst_object_unref(c.src);
	gst_object_unref(c.pipeline);
	g_io_channel_unref(in);
	g_main_loop_unref(c.main);
	g_free(c.msgbuf);
	g_mutex_clear(&c.lock);
	return c.exit_code;
}
