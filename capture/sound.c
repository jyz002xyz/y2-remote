/* y2-capture --sound: records what the host plays (the monitor of the default sound output) and writes it as Opus
 * packets to standard output, each with the header of --framed (frame.h). 2026-12-27.
 *
 * Started by the parent (helper-linux) only while a device asked for the sound. It ends when standard input is closed,
 * so nothing is recorded after the parent is gone.
 *
 *   - stream.capture.sink: PipeWire links the stream to the output that is the default, and links it again when the
 *     default changes. It is never a microphone: without any output there is WirePlumber's "Dummy Output"
 *   - the programs keep playing on that output. Its volume and mute do not change what is recorded (they do for
 *     "Dummy Output"), so the host can be muted while a device listens
 *   - constant bit rate, no DTX: with a variable one, the sizes of the encrypted packets say something about the
 *     sound (RFC 6562)
 *   - PipeWire is read here and not with pipewiresrc, which was not linked again after its output had disappeared
 *     (measured with GStreamer 1.28 and PipeWire 1.6)
 */
#include <errno.h>
#include <signal.h>
#include <string.h>
#include <unistd.h>

#include <glib-unix.h>
#include <gst/app/gstappsink.h>
#include <gst/app/gstappsrc.h>
#include <gst/gst.h>

#include <pipewire/pipewire.h>
#include <spa/param/audio/format-utils.h>

#include "frame.h"
#include "sound.h"

#define RATE 48000
#define FRAME_BYTES 4u /* S16LE, two channels */
/* a pause longer than this is a pause in the timestamps too; anything shorter is only jitter */
#define GAP_NS (100 * GST_MSECOND)

/* 64 kbit/s in 20 ms packets: 160 bytes each. At most 200 ms wait for the encoder; the oldest is dropped then */
#define SOUND_PIPELINE                                                                                                 \
	"appsrc name=y2snd is-live=true format=time block=false max-time=200000000 max-bytes=0 leaky-type=downstream " \
	"caps=audio/x-raw,format=S16LE,rate=48000,channels=2,layout=interleaved ! "                                    \
	"opusenc bitrate=64000 bitrate-type=cbr frame-size=20 dtx=false complexity=5 ! "                               \
	"appsink name=y2out sync=false async=false max-buffers=10 drop=true"

struct sound {
	GMainLoop *main;
	int code;

	/* PipeWire thread only */
	struct pw_stream *stream;
	GstAppSrc *src;
	GstClockTime next; /* timestamp of the next sample (GST_CLOCK_TIME_NONE: none yet) */
};

static int write_all(const uint8_t *p, size_t n)
{
	while (n > 0) {
		ssize_t k = write(1, p, n);
		if (k < 0 && errno == EINTR)
			continue;
		if (k <= 0)
			return -1;
		p += k;
		n -= (size_t)k;
	}
	return 0;
}

static void fail(struct sound *s, const char *what, const char *why)
{
	g_printerr("y2-capture: sound: %s: %s\n", what, why ? why : "?");
	s->code = 1;
	g_main_loop_quit(s->main);
}

/* PipeWire has a buffer with sound (PipeWire thread) */
static void on_process(void *data)
{
	struct sound *s = data;
	struct pw_buffer *pb = pw_stream_dequeue_buffer(s->stream);
	if (pb == NULL)
		return;
	const struct spa_data *d = pb->buffer->n_datas > 0 ? &pb->buffer->datas[0] : NULL;
	if (d != NULL && d->data != NULL && d->chunk != NULL && !(d->chunk->flags & SPA_CHUNK_FLAG_CORRUPTED)) {
		/* the values come from PipeWire: limit them to the mapped region */
		uint32_t off = SPA_MIN(d->chunk->offset, d->maxsize);
		uint32_t size = SPA_MIN(d->chunk->size, d->maxsize - off);
		size -= size % FRAME_BYTES;
		if (size > 0) {
			GstBuffer *b = gst_buffer_new_memdup(SPA_PTROFF(d->data, off, void), size);
			GstClockTime len = gst_util_uint64_scale(size / FRAME_BYTES, GST_SECOND, RATE);
			GstClockTime now = (GstClockTime)g_get_monotonic_time() * 1000u;
			if (!GST_CLOCK_TIME_IS_VALID(s->next) || now > s->next + GAP_NS || s->next > now + GAP_NS) {
				s->next = now;
				GST_BUFFER_FLAG_SET(b, GST_BUFFER_FLAG_DISCONT);
			}
			GST_BUFFER_PTS(b) = s->next;
			GST_BUFFER_DURATION(b) = len;
			s->next += len;
			(void)gst_app_src_push_buffer(s->src, b);
		}
	}
	pw_stream_queue_buffer(s->stream, pb);
}

static void on_state(void *data, enum pw_stream_state old, enum pw_stream_state state, const char *error)
{
	(void)old;
	if (state == PW_STREAM_STATE_ERROR)
		fail(data, "PipeWire", error);
}

static const struct pw_stream_events stream_events = {
	PW_VERSION_STREAM_EVENTS,
	.state_changed = on_state,
	.process = on_process,
};

static void on_core_error(void *data, uint32_t id, int seq, int res, const char *message)
{
	(void)seq;
	if (id == PW_ID_CORE && res == -EPIPE)
		fail(data, "PipeWire", message);
}

static const struct pw_core_events core_events = {
	PW_VERSION_CORE_EVENTS,
	.error = on_core_error,
};

static GstFlowReturn on_packet(GstAppSink *sink, gpointer data)
{
	struct sound *s = data;
	GstSample *smp = gst_app_sink_pull_sample(sink);
	if (smp == NULL)
		return GST_FLOW_EOS;
	GstFlowReturn ret = GST_FLOW_OK;
	GstBuffer *b = gst_sample_get_buffer(smp);
	GstMapInfo mi;
	if (b != NULL && gst_buffer_map(b, &mi, GST_MAP_READ)) {
		uint8_t hdr[Y2_AU_HEADER];
		uint64_t pts = GST_BUFFER_PTS_IS_VALID(b) ? GST_BUFFER_PTS(b) / 1000u : Y2_AU_PTS_NONE;
		if (y2_au_header(hdr, mi.size, pts) == 0 &&
		    (write_all(hdr, sizeof hdr) < 0 || write_all(mi.data, mi.size) < 0)) {
			g_main_loop_quit(s->main); /* the parent is gone */
			ret = GST_FLOW_ERROR;
		}
		gst_buffer_unmap(b, &mi);
	}
	gst_sample_unref(smp);
	return ret;
}

static gboolean on_message(GstBus *bus, GstMessage *m, gpointer data)
{
	(void)bus;
	if (GST_MESSAGE_TYPE(m) == GST_MESSAGE_ERROR) {
		GError *e = NULL;
		gst_message_parse_error(m, &e, NULL);
		fail(data, GST_OBJECT_NAME(m->src), e ? e->message : NULL);
		g_clear_error(&e);
	}
	return G_SOURCE_CONTINUE;
}

static gboolean on_parent(gint fd, GIOCondition cond, gpointer data)
{
	struct sound *s = data;
	char buf[64];
	(void)cond;
	ssize_t k = read(fd, buf, sizeof buf); /* no commands: only the end matters */
	if (k > 0 || (k < 0 && errno == EINTR))
		return G_SOURCE_CONTINUE;
	g_main_loop_quit(s->main);
	return G_SOURCE_REMOVE;
}

static gboolean on_quit(gpointer data)
{
	g_main_loop_quit(((struct sound *)data)->main);
	return G_SOURCE_CONTINUE;
}

static int check_elements(void)
{
	const char *need[] = {"appsrc", "opusenc", "appsink"};
	for (size_t i = 0; i < G_N_ELEMENTS(need); i++) {
		GstElementFactory *f = gst_element_factory_find(need[i]);
		if (f == NULL) {
			g_printerr("y2-capture: sound: GStreamer element %s is missing\n", need[i]);
			return 1;
		}
		gst_object_unref(f);
	}
	return 0;
}

/* connects the stream (with the PipeWire lock held) */
static int connect_stream(struct sound *s, struct pw_core *core)
{
	/* node.dont-move, state.restore-target: a program that sets the devices of streams must not turn this one into a
	 * recording of the microphone, neither now nor from what was remembered */
	s->stream = pw_stream_new(
		core, "y2-remote (sound for a device)",
		pw_properties_new(PW_KEY_MEDIA_TYPE, "Audio", PW_KEY_MEDIA_CATEGORY, "Capture", PW_KEY_MEDIA_ROLE, "Screen",
				  PW_KEY_NODE_NAME, "y2-remote-sound", PW_KEY_NODE_DESCRIPTION, "y2-remote (sound for a device)",
				  PW_KEY_STREAM_CAPTURE_SINK, "true", PW_KEY_NODE_LATENCY, "960/48000", "node.dont-move", "true",
				  "state.restore-target", "false", "state.restore-props", "false", NULL));
	if (s->stream == NULL)
		return -1;
	static struct spa_hook listener;
	pw_stream_add_listener(s->stream, &listener, &stream_events, s);
	uint8_t pod[1024];
	struct spa_pod_builder b = SPA_POD_BUILDER_INIT(pod, sizeof pod);
	const struct spa_pod *params[1];
	params[0] = spa_format_audio_raw_build(
		&b, SPA_PARAM_EnumFormat,
		&SPA_AUDIO_INFO_RAW_INIT(.format = SPA_AUDIO_FORMAT_S16_LE, .rate = RATE, .channels = 2,
					 .position = {SPA_AUDIO_CHANNEL_FL, SPA_AUDIO_CHANNEL_FR}));
	return pw_stream_connect(s->stream, PW_DIRECTION_INPUT, PW_ID_ANY,
				 PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS, params, 1);
}

int y2_sound_main(int check)
{
	struct sound s = {.next = GST_CLOCK_TIME_NONE};
	GError *err = NULL;
	gst_init(NULL, NULL);
	if (check)
		return check_elements();
	signal(SIGPIPE, SIG_IGN);
	GstElement *p = gst_parse_launch(SOUND_PIPELINE, &err);
	if (p == NULL || err != NULL) {
		g_printerr("y2-capture: sound: %s\n", err ? err->message : "?");
		g_clear_error(&err);
		return 1;
	}
	s.main = g_main_loop_new(NULL, FALSE);
	s.src = GST_APP_SRC(gst_bin_get_by_name(GST_BIN(p), "y2snd"));
	GstElement *out = gst_bin_get_by_name(GST_BIN(p), "y2out");
	GstAppSinkCallbacks cb = {.new_sample = on_packet};
	gst_app_sink_set_callbacks(GST_APP_SINK(out), &cb, &s, NULL);
	gst_object_unref(out);
	GstBus *bus = gst_element_get_bus(p);
	gst_bus_add_watch(bus, on_message, &s);
	gst_object_unref(bus);
	g_unix_fd_add(0, G_IO_IN | G_IO_HUP | G_IO_ERR, on_parent, &s);
	g_unix_signal_add(SIGINT, on_quit, &s);
	g_unix_signal_add(SIGTERM, on_quit, &s);
	if (gst_element_set_state(p, GST_STATE_PLAYING) == GST_STATE_CHANGE_FAILURE) {
		g_printerr("y2-capture: sound: cannot start the encoder\n");
		return 1;
	}

	pw_init(NULL, NULL);
	struct pw_thread_loop *loop = pw_thread_loop_new("y2-sound", NULL);
	struct pw_context *ctx = loop ? pw_context_new(pw_thread_loop_get_loop(loop), NULL, 0) : NULL;
	if (ctx == NULL || pw_thread_loop_start(loop) < 0) {
		g_printerr("y2-capture: sound: cannot initialize PipeWire\n");
		return 1;
	}
	struct spa_hook core_listener;
	pw_thread_loop_lock(loop);
	struct pw_core *core = pw_context_connect(ctx, NULL, 0);
	if (core != NULL) {
		spa_zero(core_listener);
		pw_core_add_listener(core, &core_listener, &core_events, &s);
	}
	int rc = core != NULL ? connect_stream(&s, core) : -1;
	pw_thread_loop_unlock(loop);
	if (rc < 0) {
		g_printerr("y2-capture: sound: cannot connect to PipeWire\n");
		return 1; /* the end of the process closes everything */
	}

	g_main_loop_run(s.main);

	/* first no more recording, then the rest */
	pw_thread_loop_lock(loop);
	pw_stream_destroy(s.stream);
	pw_core_disconnect(core);
	pw_thread_loop_unlock(loop);
	pw_thread_loop_stop(loop);
	pw_context_destroy(ctx);
	pw_thread_loop_destroy(loop);
	pw_deinit();
	gst_element_set_state(p, GST_STATE_NULL);
	gst_object_unref(s.src);
	gst_object_unref(p);
	g_main_loop_unref(s.main);
	return s.code;
}
