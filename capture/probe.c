/* y2-cursor-probe: reads the PipeWire screen stream and records video frames and cursor metadata (stage 0
 * prototype, 2026-12-15).
 *
 * Usage: y2-cursor-probe --node <PipeWire node ID> [--seconds N] [--dump-dir DIR]
 *   The parent (helper-linux/cmd/cursorprobe) creates the ScreenCast session and stream (D-Bus) and passes the node
 *   ID. Output goes only to standard output (one record per line) and standard error (logs). With --dump-dir, up to
 *   16 shape images are written as PAM (0600; existing files are not overwritten). No other external communication
 *   (only the default PipeWire connection).
 *
 * Output lines:
 *   S <elapsed ms> format <format> <w>x<h> stride <bytes> max-framerate <num>/<den>          format decided
 *   F <elapsed ms> seq <n> size <bytes> corrupted <0|1> pts_ms <ms>                         video buffer (with or
 *                                                                                           without pixels)
 *   C <elapsed ms> <kind> id <id> pos <x>,<y> [hot <x>,<y> img <w>x<h> stride <s> fmt <format> hash <hex> premul <0|1>]
 *   X <elapsed ms> <reason>                                                                 dropped by validation
 *   END frames ... totals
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
#include <time.h>
#include <unistd.h>

#include <pipewire/pipewire.h>
#include <spa/buffer/meta.h>
#include <spa/debug/types.h>
#include <spa/param/video/format-utils.h>
#include <spa/param/video/type-info.h>

#include "cursor_meta.h"

#define MAX_DUMPS 16
#define MAX_W 8192u
#define MAX_H 8192u

struct probe {
	struct pw_main_loop *loop;
	struct pw_stream *stream;
	struct spa_hook listener;
	struct spa_video_info_raw info;
	int have_format;
	uint64_t t0_ns;
	const char *dump_dir;
	uint64_t dumped[MAX_DUMPS];
	int ndumped;
	/* totals */
	uint64_t frames, corrupted, invalid_frames, cursor_meta, kinds[5], shapes, distinct;
	uint64_t hashes[256];
	int nhashes;
	int failed;
};

static uint64_t now_ns(void)
{
	struct timespec ts;
	clock_gettime(CLOCK_MONOTONIC, &ts);
	return (uint64_t)ts.tv_sec * 1000000000ull + (uint64_t)ts.tv_nsec;
}

static double elapsed_ms(struct probe *p)
{
	return (double)(now_ns() - p->t0_ns) / 1e6;
}

static const char *fmt_name(uint32_t f)
{
	const char *n = spa_debug_type_find_short_name(spa_type_video_format, f);
	return n ? n : "?";
}

/* writes a shape image as PAM (RGB_ALPHA; reordered to RGBA). Each hash only once */
static void dump_shape(struct probe *p, const struct y2_cursor *c, uint64_t hash)
{
	if (p->dump_dir == NULL || p->ndumped >= MAX_DUMPS)
		return;
	for (int i = 0; i < p->ndumped; i++)
		if (p->dumped[i] == hash)
			return;
	char path[512];
	int n = snprintf(path, sizeof(path), "%s/shape-%016" PRIx64 ".pam", p->dump_dir, hash);
	if (n < 0 || (size_t)n >= sizeof(path))
		return;
	int fd = open(path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0600);
	if (fd < 0) {
		fprintf(stderr, "cannot write image: %s: %s\n", path, strerror(errno));
		return;
	}
	FILE *f = fdopen(fd, "wb");
	if (f == NULL) {
		close(fd);
		return;
	}
	fprintf(f, "P7\nWIDTH %u\nHEIGHT %u\nDEPTH 4\nMAXVAL 255\nTUPLTYPE RGB_ALPHA\nENDHDR\n", c->width, c->height);
	for (uint32_t y = 0; y < c->height; y++) {
		const uint8_t *s = c->pixels + (size_t)y * c->stride;
		for (uint32_t x = 0; x < c->width; x++, s += 4) {
			uint8_t o[4];
			switch (c->format) {
			case SPA_VIDEO_FORMAT_BGRA: o[0] = s[2]; o[1] = s[1]; o[2] = s[0]; o[3] = s[3]; break;
			case SPA_VIDEO_FORMAT_ARGB: o[0] = s[1]; o[1] = s[2]; o[2] = s[3]; o[3] = s[0]; break;
			case SPA_VIDEO_FORMAT_ABGR: o[0] = s[3]; o[1] = s[2]; o[2] = s[1]; o[3] = s[0]; break;
			default: memcpy(o, s, 4); break;
			}
			fwrite(o, 1, 4, f);
		}
	}
	fclose(f);
	p->dumped[p->ndumped++] = hash;
}

static void handle_cursor(struct probe *p, struct spa_buffer *buf)
{
	struct spa_meta *m = spa_buffer_find_meta(buf, SPA_META_Cursor);
	if (m == NULL)
		return;
	p->cursor_meta++;
	struct y2_cursor c;
	const char *why = NULL;
	enum y2_cursor_kind k = y2_cursor_parse(m->data, m->size, &c, &why);
	static const char *names[] = {"invalid", "hidden", "position", "shape", "empty-shape"};
	p->kinds[k + 1]++;
	if (k == Y2_CURSOR_INVALID) {
		printf("X %.1f dropped cursor metadata (%s, meta size %u)\n", elapsed_ms(p), why ? why : "?", m->size);
		return;
	}
	printf("C %.1f %s id %u pos %d,%d", elapsed_ms(p), names[k + 1], c.id, c.x, c.y);
	if (k == Y2_CURSOR_SHAPE) {
		uint64_t h = y2_cursor_hash(&c);
		int seen = 0;
		for (int i = 0; i < p->nhashes; i++)
			seen |= p->hashes[i] == h;
		if (!seen && p->nhashes < 256)
			p->hashes[p->nhashes++] = h;
		p->shapes++;
		printf(" hot %d,%d img %ux%u stride %u fmt %s hash %016" PRIx64 " premul %d%s", c.hot_x, c.hot_y, c.width,
		       c.height, c.stride, fmt_name(c.format), h, y2_cursor_premultiplied(&c), seen ? " (seen)" : "");
		dump_shape(p, &c, h);
	}
	printf("\n");
}

static void on_process(void *data)
{
	struct probe *p = data;
	struct pw_buffer *b = pw_stream_dequeue_buffer(p->stream);
	if (b == NULL)
		return;
	struct spa_buffer *buf = b->buffer;
	if (buf == NULL || buf->n_datas < 1 || buf->datas == NULL) {
		printf("X %.1f dropped a buffer without data\n", elapsed_ms(p));
		p->invalid_frames++;
		goto done;
	}
	struct spa_data *d = &buf->datas[0];
	struct spa_meta_header *hdr = spa_buffer_find_meta_data(buf, SPA_META_Header, sizeof(*hdr));
	int corrupted = d->chunk != NULL && (d->chunk->flags & SPA_CHUNK_FLAG_CORRUPTED);
	uint32_t size = d->chunk ? d->chunk->size : 0;
	p->frames++;
	if (corrupted || size == 0) {
		p->corrupted++;
	} else if (!p->have_format) {
		printf("X %.1f dropped a buffer received before the format was decided\n", elapsed_ms(p));
		p->invalid_frames++;
	} else {
		/* validate the pixel region: offset and size fit in maxsize, data exists, and stride x height fits */
		uint64_t off = d->chunk->offset;
		int32_t stride = d->chunk->stride;
		uint64_t need = (uint64_t)p->info.size.width * 4u;
		if (d->data == NULL || d->maxsize == 0 || off > d->maxsize || (uint64_t)size > d->maxsize - off || stride <= 0 ||
		    (uint64_t)stride < need || (uint64_t)stride * p->info.size.height > size) {
			printf("X %.1f dropped a frame with an inconsistent pixel region (offset %" PRIu64 " size %u maxsize %u stride %d)\n",
			       elapsed_ms(p), off, size, d->maxsize, stride);
			p->invalid_frames++;
		}
	}
	printf("F %.1f seq %" PRIu64 " size %u corrupted %d pts_ms %.1f\n", elapsed_ms(p), hdr ? hdr->seq : 0, size,
	       corrupted, hdr ? (double)hdr->pts / 1e6 : -1.0);
	handle_cursor(p, buf);
done:
	pw_stream_queue_buffer(p->stream, b);
	fflush(stdout);
}

#define CURSOR_META_SIZE(w, h) (sizeof(struct spa_meta_cursor) + sizeof(struct spa_meta_bitmap) + (w) * (h) * 4)

static void on_param_changed(void *data, uint32_t id, const struct spa_pod *param)
{
	struct probe *p = data;
	if (param == NULL || id != SPA_PARAM_Format)
		return;
	struct spa_video_info_raw info;
	if (spa_format_video_raw_parse(param, &info) < 0 || info.size.width == 0 || info.size.height == 0 ||
	    info.size.width > MAX_W || info.size.height > MAX_H) {
		fprintf(stderr, "cannot parse the format, or size out of range\n");
		p->failed = 1;
		pw_main_loop_quit(p->loop);
		return;
	}
	p->info = info;
	p->have_format = 1;
	uint32_t stride = info.size.width * 4u;
	printf("S %.1f format %s %ux%u stride %u max-framerate %u/%u\n", elapsed_ms(p), fmt_name(info.format),
	       info.size.width, info.size.height, stride, info.max_framerate.num, info.max_framerate.denom);

	uint8_t buffer[1024];
	struct spa_pod_builder bld = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
	const struct spa_pod *params[3];
	params[0] = spa_pod_builder_add_object(&bld, SPA_TYPE_OBJECT_ParamBuffers, SPA_PARAM_Buffers,
		SPA_PARAM_BUFFERS_buffers, SPA_POD_CHOICE_RANGE_Int(8, 2, 16),
		SPA_PARAM_BUFFERS_blocks, SPA_POD_Int(1),
		SPA_PARAM_BUFFERS_size, SPA_POD_Int((int)(stride * info.size.height)),
		SPA_PARAM_BUFFERS_stride, SPA_POD_Int((int)stride),
		SPA_PARAM_BUFFERS_dataType, SPA_POD_CHOICE_FLAGS_Int((1 << SPA_DATA_MemFd) | (1 << SPA_DATA_MemPtr)));
	params[1] = spa_pod_builder_add_object(&bld, SPA_TYPE_OBJECT_ParamMeta, SPA_PARAM_Meta,
		SPA_PARAM_META_type, SPA_POD_Id(SPA_META_Header),
		SPA_PARAM_META_size, SPA_POD_Int(sizeof(struct spa_meta_header)));
	params[2] = spa_pod_builder_add_object(&bld, SPA_TYPE_OBJECT_ParamMeta, SPA_PARAM_Meta,
		SPA_PARAM_META_type, SPA_POD_Id(SPA_META_Cursor),
		SPA_PARAM_META_size, SPA_POD_CHOICE_RANGE_Int((int)CURSOR_META_SIZE(384, 384),
			(int)sizeof(struct spa_meta_cursor), (int)CURSOR_META_SIZE(384, 384)));
	pw_stream_update_params(p->stream, params, 3);
}

static void on_state_changed(void *data, enum pw_stream_state old, enum pw_stream_state state, const char *error)
{
	struct probe *p = data;
	(void)old;
	fprintf(stderr, "state: %s%s%s\n", pw_stream_state_as_string(state), error ? " " : "", error ? error : "");
	if (state == PW_STREAM_STATE_ERROR || state == PW_STREAM_STATE_UNCONNECTED) {
		if (state == PW_STREAM_STATE_ERROR)
			p->failed = 1;
		pw_main_loop_quit(p->loop);
	}
}

static const struct pw_stream_events stream_events = {
	PW_VERSION_STREAM_EVENTS,
	.state_changed = on_state_changed,
	.param_changed = on_param_changed,
	.process = on_process,
};

static void on_timeout(void *data, uint64_t expirations)
{
	struct probe *p = data;
	(void)expirations;
	pw_main_loop_quit(p->loop);
}

static void on_signal(void *data, int sig)
{
	struct probe *p = data;
	(void)sig;
	pw_main_loop_quit(p->loop);
}

static int parse_u32(const char *s, uint32_t max, uint32_t *out)
{
	char *end;
	errno = 0;
	unsigned long v = strtoul(s, &end, 10);
	if (errno != 0 || end == s || *end != '\0' || v > max)
		return -1;
	*out = (uint32_t)v;
	return 0;
}

int main(int argc, char **argv)
{
	struct probe p = {0};
	uint32_t node = 0, seconds = 20;
	int have_node = 0;
	static const struct option opts[] = {
		{"node", required_argument, NULL, 'n'},
		{"seconds", required_argument, NULL, 's'},
		{"dump-dir", required_argument, NULL, 'd'},
		{NULL, 0, NULL, 0},
	};
	int o;
	while ((o = getopt_long(argc, argv, "", opts, NULL)) != -1) {
		switch (o) {
		case 'n':
			if (parse_u32(optarg, UINT32_MAX - 1, &node) < 0)
				goto usage;
			have_node = 1;
			break;
		case 's':
			if (parse_u32(optarg, 3600, &seconds) < 0 || seconds == 0)
				goto usage;
			break;
		case 'd':
			p.dump_dir = optarg;
			break;
		default:
			goto usage;
		}
	}
	if (!have_node || optind != argc)
		goto usage;

	pw_init(&argc, &argv);
	p.t0_ns = now_ns();
	p.loop = pw_main_loop_new(NULL);
	if (p.loop == NULL) {
		fprintf(stderr, "cannot create PipeWire loop\n");
		return 1;
	}
	struct pw_loop *l = pw_main_loop_get_loop(p.loop);
	pw_loop_add_signal(l, SIGINT, on_signal, &p);
	pw_loop_add_signal(l, SIGTERM, on_signal, &p);
	struct spa_source *timer = pw_loop_add_timer(l, on_timeout, &p);
	struct timespec ts = {.tv_sec = seconds};
	pw_loop_update_timer(l, timer, &ts, NULL, false);

	/* pass the node ID as pw_stream_connect's target_id (a number in PW_KEY_TARGET_OBJECT is interpreted as
	 * object.serial, which differs from the node ID, so the node would not be found; same as pipewiresrc's path=) */
	p.stream = pw_stream_new_simple(l, "y2-cursor-probe",
		pw_properties_new(PW_KEY_MEDIA_TYPE, "Video", PW_KEY_MEDIA_CATEGORY, "Capture", PW_KEY_MEDIA_ROLE, "Screen",
				  NULL),
		&stream_events, &p);
	if (p.stream == NULL) {
		fprintf(stderr, "cannot create PipeWire stream\n");
		return 1;
	}

	uint8_t buffer[1024];
	struct spa_pod_builder bld = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
	const struct spa_pod *params[1];
	params[0] = spa_pod_builder_add_object(&bld, SPA_TYPE_OBJECT_Format, SPA_PARAM_EnumFormat,
		SPA_FORMAT_mediaType, SPA_POD_Id(SPA_MEDIA_TYPE_video),
		SPA_FORMAT_mediaSubtype, SPA_POD_Id(SPA_MEDIA_SUBTYPE_raw),
		SPA_FORMAT_VIDEO_format, SPA_POD_CHOICE_ENUM_Id(5, SPA_VIDEO_FORMAT_BGRx, SPA_VIDEO_FORMAT_BGRx,
			SPA_VIDEO_FORMAT_BGRA, SPA_VIDEO_FORMAT_RGBx, SPA_VIDEO_FORMAT_RGBA),
		SPA_FORMAT_VIDEO_size, SPA_POD_CHOICE_RANGE_Rectangle(&SPA_RECTANGLE(1280, 720), &SPA_RECTANGLE(1, 1),
			&SPA_RECTANGLE(MAX_W, MAX_H)),
		SPA_FORMAT_VIDEO_framerate, SPA_POD_Fraction(&SPA_FRACTION(0, 1)),
		SPA_FORMAT_VIDEO_maxFramerate, SPA_POD_CHOICE_RANGE_Fraction(&SPA_FRACTION(30, 1), &SPA_FRACTION(1, 1),
			&SPA_FRACTION(60, 1)));
	if (pw_stream_connect(p.stream, PW_DIRECTION_INPUT, node,
			      PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS, params, 1) < 0) {
		fprintf(stderr, "cannot connect PipeWire stream\n");
		return 1;
	}
	pw_main_loop_run(p.loop);

	double secs = elapsed_ms(&p) / 1000.0;
	printf("END frames %" PRIu64 " corrupted(no-pixels) %" PRIu64 " invalid %" PRIu64 " cursor_meta %" PRIu64
	       " invalid_cursor %" PRIu64 " hidden %" PRIu64 " position %" PRIu64 " shape %" PRIu64 " empty_shape %" PRIu64
	       " distinct_shapes %d seconds %.1f\n",
	       p.frames, p.corrupted, p.invalid_frames, p.cursor_meta, p.kinds[0], p.kinds[1], p.kinds[2], p.kinds[3],
	       p.kinds[4], p.nhashes, secs);
	pw_stream_destroy(p.stream);
	pw_loop_destroy_source(l, timer);
	pw_main_loop_destroy(p.loop);
	pw_deinit();
	return p.failed ? 1 : 0;

usage:
	fprintf(stderr, "usage: %s --node <ID> [--seconds N] [--dump-dir DIR]\n", argv[0]);
	return 2;
}
