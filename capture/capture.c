/* y2-capture：PipeWire の画面のストリーム（Mutter の ScreenCast、cursor-mode=metadata）を読み、
 * 画素は appsrc で GStreamer のパイプラインへ、カーソルの情報は別の fd で親（helper-linux）へ渡す（段階 1。2026-12-15）。
 *
 * 使い方（親の helper-linux が起動する。人が直接使うことは想定しない）:
 *   y2-capture --node <ID> [--pw-fd <FD>] [--cursor-fd <FD>] [--fps <N>] [--keepalive-ms <N>] [--embed] [--framed] [--idr-ms <N>] -- <パイプラインの残り>
 *   --embed：カーソルを映像に重ねて始める（標準入力の embed 1 / embed 0 で、動いている間に切り替えられる。段階 4）
 *   --framed：パイプラインの最後の appsink name=y2out から受けたアクセスユニットを、頭（frame.h の y2_au_header。長さと PTS）
 *     を付けて標準出力に書く（2026-12-16 案 R。fdsink のバイト列では、親は次のアクセスユニットの始まりまで区切りが分からない）
 *   変換とエンコードの間で分けたパイプライン（2026-12-16 案 R）：<パイプラインの残り> に appsink name=y2mid と
 *     appsrc name=y2enc があれば、y2-capture がその間をつなぎ、フレームの間隔をそろえる（videorate の代わり）。
 *     変換の済んだフレームはすぐにエンコーダへ渡し、--fps の 1 フレームの間に次が来なければ、変換の済んだ最後のフレームを
 *     （参照のまま。変換をやり直さない）もう一度渡す。videorate は次の入力が来るまで最新のフレームを持っておくので、
 *     画面が止まると最後の変化が次の送り直しまで遅れた。このとき、元の側の送り直し（keepalive-ms）はしない。
 *     元の側に新しいフレームを押し込んでから変換が済むまでは、送り直しを待たせる（送り直しが新しいフレームの数 ms 前に
 *     届くと、受け手の Chrome が新しい方を表示せず、表示が次の送り直しまで遅れることがあった）
 *   --idr-ms <N>（--framed のとき）：最後のキーフレームから N ms たったら、エンコーダにキーフレームを求める（フレームの
 *     間隔をそろえていれば key-int-max と同じになる。そろえない使い方で、間隔が長くなりすぎないための上限）
 *   y2-capture --check      必要な GStreamer の要素があるかだけを確かめて終わる（親が使えるかの判断に使う）
 *
 *   <パイプラインの残り> は gst-launch-1.0 と同じ書き方の要素の並び（appsrc の後ろにつなぐ。最後は fdsink fd=1、
 *   または --framed のときの appsink name=y2out）。
 *   これは親からの引数（信頼できる経路）で、外部から来るものではない。
 *
 * 外部との通信は次だけ：PipeWire（既定の接続か --pw-fd）、標準入力（親からの指示）、標準出力（パイプラインの fdsink か --framed）、
 * --cursor-fd（カーソルのメッセージ。cursor_track.h）、標準エラー（ログ）。
 *
 * 標準入力の指示（1 行 1 件）：
 *   resend   今の形式・形・状態をもう一度送る（新しいクライアントの接続のとき）
 *   embed 1  カーソルを映像に重ねる（helper の「映像に描き込む」方式。重ねるときだけフレームを写して合成する）
 *   embed 0  重ねない（既定。カーソルはメッセージで知らせ、クライアントが描く）
 *   keyframe 次のフレームをキーフレームにさせる（クライアントのキーフレームの要求。--framed のとき）
 *   標準入力が閉じたら（親がいなくなったら）終わる。
 *
 * pipewiresrc の代わりに持つ役目：
 *   - 形式の取り決め（BGRx・BGRA・RGBx・RGBA。大きさと max-framerate は Mutter が決める）
 *   - 時刻：appsrc の do-timestamp（押し込んだ時刻＝取得の時刻）
 *   - ライブの宣言：appsrc is-live=true（下流の latency の問い合わせに、最初からライブと答える。修正案 A の identity は要らない）
 *   - 送り直し：画面が変わらないとフレームが来ないので、最後のフレームを keepalive-ms ごとに送り直す（変換とエンコードの間で
 *     分けたときは、上のとおり変換の済んだフレームを 1 フレームごとに送り直す。元の側で 1 フレームごとに送り直すと、
 *     そのたびに変換をやり直し、CPU が倍になった。2026-12-16 案 R）
 *   - 画素のないバッファ（カーソルだけの更新）はパイプラインに入れない
 *   - 画素は写さずに渡す（共有メモリ MemFd の fd を複製して GstFdMemory で包む。y2-capture 自身の写像なので、PipeWire が
 *     バッファを外しても読み出しは安全）。PipeWire のバッファは、そのメモリの参照がすべてなくなったときに返す。
 *     fd のない種類（MemPtr）のときだけ写す
 *
 * ロックの順序：PipeWire のスレッドのコールバックは PipeWire のロックを持って呼ばれ、その中で c->lock を取る
 * （PipeWire のロック → c->lock）。PipeWire のバッファを返すとき（release_pwbuf）は PipeWire のロックを取るので、
 * c->lock を持ったまま GstBuffer を手放したり appsrc に押し込んだりしない（PipeWire のスレッドでは、ロックは再帰的なので構わない）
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

#define MAX_PIPELINE_ARGS 256
#define MAX_ARG_LEN 4096
#define LOG_LIMIT 20 /* 同じ種類の警告は、最初の 20 回と、以後 1000 回ごとだけ出す */

struct cap;

/* PipeWire のバッファごとの情報（pw_buffer.user_data） */
struct pwbuf {
	struct cap *c;
	struct pw_buffer *pb;
	GstMemory *mem; /* fd 全体を包む GstFdMemory（MemFd でなければ NULL：写す） */
	int in_flight;  /* GStreamer に渡していて、まだ返っていない */
	int removed;    /* PipeWire が外した（返さずに解放する） */
};

struct cap {
	GMainLoop *main;
	GstAllocator *fdalloc;
	GQuark release_quark;
	GstElement *pipeline;
	GstAppSrc *src;
	GstElement *sink;        /* --framed の appsink（キーフレームを求める上流のイベントを送る） */
	gint64 last_key_us;      /* 最後にキーフレームを書いた時刻（単調時計。__atomic で読み書き） */
	gint64 last_force_us;    /* 最後にキーフレームを求めた時刻（メインのスレッドだけ） */
	int idr_ms;              /* --idr-ms：キーフレームの間隔の上限（0 なら求めない） */
	/* 変換とエンコードの間（y2mid → y2enc）。pace_lock で守る（appsink のスレッドとメインのスレッドから触る） */
	GstAppSrc *enc_src;      /* y2enc。NULL なら分けていない */
	GMutex pace_lock;
	GstBuffer *mid_last;     /* 変換の済んだ最後のフレーム */
	GstCaps *mid_caps;       /* y2enc に付けた caps */
	gint64 mid_push_us;      /* 最後に y2enc へ渡した時刻（単調時計） */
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
	int framed;       /* --framed */
	int out_broken;   /* 標準出力に書けなかった */
	uint64_t written; /* 書いたアクセスユニットの数 */

	GMutex lock; /* 以下は lock で守る（PipeWire のスレッドと主のスレッド） */
	uint32_t w, h, format;
	int have_format;
	GstBuffer *last;     /* 最後に押し込んだフレーム（送り直しに使う。重ねるときはカーソルを合成したもの） */
	GstBuffer *raw;      /* 最後のフレーム（カーソルを合成する前。重ね直しに使う） */
	gsize raw_stride;    /* raw の 1 行のバイト数 */
	int embed;           /* カーソルを映像に重ねる（標準入力の embed 1 / embed 0、または --embed） */
	gint64 last_push_us; /* 最後に押し込んだ時刻（g_get_monotonic_time） */
	struct y2_track track;
	uint8_t *msgbuf; /* Y2_MSG_MAX */
	int cursor_fd;   /* -1 なら送らない */
	int cursor_broken;

	/* 集計（ログ用） */
	uint64_t frames, empty, invalid_frames, invalid_cursor, keepalives, pushed, copied, composed;
	int exit_code;
	volatile int stopping; /* 自分で止めている（このときの unconnected は異常ではない） */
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

/* fd へ全部書く。失敗（親がいない等）は -1 */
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
		log_msg("カーソルの情報を送れません（%s）。以後は送りません", strerror(errno));
		c->cursor_broken = 1;
	}
	return 0;
}

/* 最後のフレームの写し（同じ画素を共有する GstBuffer）を作る（lock を持って呼ぶ）。なければ NULL */
static GstBuffer *copy_last_locked(struct cap *c)
{
	if (c->last == NULL)
		return NULL;
	GstBuffer *b = gst_buffer_copy(c->last);
	GST_BUFFER_PTS(b) = GST_CLOCK_TIME_NONE; /* do-timestamp で押し込んだ時刻を付けさせる */
	GST_BUFFER_DTS(b) = GST_CLOCK_TIME_NONE;
	GST_BUFFER_DURATION(b) = GST_CLOCK_TIME_NONE;
	c->last_push_us = g_get_monotonic_time();
	c->pushed++;
	return b;
}

/* --framed：appsink のアクセスユニットを、頭を付けて標準出力に書く（appsink のスレッド。書くのはこのスレッドだけ） */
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
					log_msg("標準出力に書けません（%s）。終了します", strerror(errno));
				c->out_broken = 1;
				g_main_loop_quit(c->main);
				ret = GST_FLOW_ERROR;
			} else {
				c->written++;
			}
		} else {
			log_msg("アクセスユニットの大きさが不正です（%zu バイト）。捨てます", (size_t)mi.size);
		}
		gst_buffer_unmap(b, &mi);
	}
	gst_sample_unref(s);
	return ret;
}

/* b を押し込む（所有は移る）。c->lock を持たずに呼ぶ（待ち行列から捨てられたバッファの返却で PipeWire のロックを取るため） */
/* 変換の済んだフレームの写し（参照）を、時刻を付け直させる形で作る */
static GstBuffer *mid_copy(GstBuffer *b)
{
	GstBuffer *o = gst_buffer_copy(b);
	GST_BUFFER_PTS(o) = GST_CLOCK_TIME_NONE; /* y2enc の do-timestamp で、渡した時刻を付けさせる */
	GST_BUFFER_DTS(o) = GST_CLOCK_TIME_NONE;
	GST_BUFFER_DURATION(o) = GST_CLOCK_TIME_NONE;
	return o;
}

/* y2mid：変換の済んだフレームを受けたら、すぐに y2enc へ渡し、最後のフレームとして覚える（appsink のスレッド） */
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

/* フレームの間隔をそろえる（メインのスレッド。1 回だけの時間切れを、次の予定に合わせて付け直す） */
static gboolean on_pace(gpointer data)
{
	struct cap *c = data;
	gint64 frame_us = 1000000 / c->fps, now = g_get_monotonic_time();
	GstBuffer *out = NULL;
	/* 新しいフレームを元の側に押し込んでから、まだ変換が済んでいない間は、送り直しを待たせる（送り直しが新しいフレームの
	 * 数 ms 前に届くと、受け手（Chrome）は新しい方を表示しないことがあり、表示が次の送り直しまで遅れた） */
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

/* キーフレームを求める（メインのスレッド）。appsink から上流へ送り、エンコーダが次の入力をキーフレームにする */
static void force_key(struct cap *c)
{
	if (c->sink == NULL)
		return;
	c->last_force_us = g_get_monotonic_time();
	gst_element_send_event(c->sink, gst_video_event_new_upstream_force_key_unit(GST_CLOCK_TIME_NONE, TRUE, 0));
}

static void push(struct cap *c, GstBuffer *b)
{
	if (b == NULL)
		return;
	GstFlowReturn r = gst_app_src_push_buffer(c->src, b);
	if (r != GST_FLOW_OK && r != GST_FLOW_FLUSHING)
		log_msg("フレームを押し込めません（%s）", gst_flow_get_name(r));
}

/* GStreamer が画素のメモリを手放したら、PipeWire のバッファを返す（どのスレッドからも呼ばれる） */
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
		return; /* 写す */
	uint64_t need = (uint64_t)d->mapoffset + d->maxsize;
	int fd = fcntl((int)d->fd, F_DUPFD_CLOEXEC, 3);
	struct stat st;
	if (fd < 0 || fstat(fd, &st) != 0 || st.st_size < 0 || (uint64_t)st.st_size < need) {
		if (fd >= 0)
			close(fd);
		log_msg("共有メモリを包めません（写して渡します）");
		return;
	}
	/* fd は GstFdMemory が持ち、メモリが解放されたときに閉じる */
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
		gst_memory_unref(p->mem); /* GStreamer に渡した分は、それぞれが参照を持つ */
	p->mem = NULL;
	if (p->in_flight)
		p->removed = 1; /* 返ってきたときに解放する */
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

/* raw にカーソルを合成した新しいフレームを作る（lock を持って呼ぶ。作れなければ NULL）。
 * raw は読むだけ（写さずに渡した共有メモリかもしれないので、書き込まない） */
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

/* 重ねるときは raw から合成し直して last にし、押し込む写しを返す（lock を持って呼ぶ）。*old に手放す last を入れる */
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
			log_msg("データのないバッファを捨てました");
		goto done;
	}
	/* カーソル（どのバッファにも付きうる） */
	struct spa_meta *m = spa_buffer_find_meta(buf, SPA_META_Cursor);
	if (m != NULL) {
		struct y2_cursor cur;
		const char *why = NULL;
		enum y2_cursor_kind k = y2_cursor_parse(m->data, m->size, &cur, &why);
		if (k == Y2_CURSOR_INVALID) {
			if (should_log(++c->invalid_cursor))
				log_msg("カーソルのメタデータを捨てました（%s。meta の長さ %u）", why ? why : "?", m->size);
		} else {
			struct y2_track before = {.visible = c->track.visible, .shape_id = c->track.shape_id,
						  .x = c->track.x, .y = c->track.y};
			y2_track_update(&c->track, k, &cur, c->msgbuf, emit_cursor, c);
			cursor_moved = before.visible != c->track.visible || before.shape_id != c->track.shape_id ||
				       before.x != c->track.x || before.y != c->track.y;
		}
	}
	/* 画素 */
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
		/* カーソルだけの更新：重ねるときは、最後のフレームに合成し直して送る */
		if (c->embed && cursor_moved)
			topush = recompose_locked(c, &old);
		goto done;
	}
	if (fk == Y2_FRAME_INVALID) {
		if (should_log(++c->invalid_frames))
			log_msg("画素の領域が不整合なので捨てました（%s。offset %u size %u maxsize %u stride %d）", why,
				fs.offset, fs.size, fs.maxsize, fs.stride);
		goto done;
	}
	if (pbi != NULL && pbi->mem != NULL && !pbi->in_flight) {
		/* 写さずに渡す：fd の中の位置は mapoffset + row_off（y2_frame_check で maxsize に収まることを確かめた） */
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
			log_msg("フレームの領域を確保できません");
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
	c->raw = gb; /* 所有は raw へ */
	topush = recompose_locked(c, &old);
done:
	g_mutex_unlock(&c->lock);
	/* ここは PipeWire のスレッド（PipeWire のロックを持っている。再帰的なので返却の中で取り直してよい） */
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
		log_msg("取り決めた形式が使えません");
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
		gst_buffer_unref(old); /* PipeWire のスレッド（ロックは再帰的） */
	if (old_raw)
		gst_buffer_unref(old_raw);

	GstCaps *caps = gst_caps_new_simple("video/x-raw", "format", G_TYPE_STRING, gst_format_name(info.format), "width",
					    G_TYPE_INT, (int)info.size.width, "height", G_TYPE_INT, (int)info.size.height,
					    "framerate", GST_TYPE_FRACTION, 0, 1, NULL);
	gst_app_src_set_caps(c->src, caps);
	gst_caps_unref(caps);
	log_msg("形式 %s %ux%u（max-framerate %u/%u）", gst_format_name(info.format), info.size.width, info.size.height,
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
	log_msg("PipeWire のストリーム: %s%s%s", pw_stream_state_as_string(state), error ? " " : "", error ? error : "");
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
	log_msg("PipeWire のエラー（id %u）: %s（%s）", id, message ? message : "", spa_strerror(res));
	if (id == PW_ID_CORE) {
		c->exit_code = 1;
		g_idle_add(quit_idle, c);
	}
}

static const struct pw_core_events core_events = {
	PW_VERSION_CORE_EVENTS,
	.error = on_core_error,
};

/* 送り直し：最後に押し込んでから keepalive-ms たったら、最後のフレームをもう一度押し込む */
static gboolean on_keepalive(gpointer data)
{
	struct cap *c = data;
	GstBuffer *b = NULL;
	g_mutex_lock(&c->lock);
	/* 変換とエンコードの間で分けたときは、そろえるのは on_pace（変換をやり直さない） */
	if (c->enc_src == NULL && c->last && g_get_monotonic_time() - c->last_push_us >= (gint64)c->keepalive_ms * 1000) {
		c->keepalives++;
		b = copy_last_locked(c);
	}
	g_mutex_unlock(&c->lock);
	push(c, b);
	/* キーフレームの間隔の上限（求めてから届くまでの間に重ねて求めない） */
	if (c->sink != NULL && c->idr_ms > 0) {
		gint64 now = g_get_monotonic_time(), lim = (gint64)c->idr_ms * 1000;
		gint64 key = __atomic_load_n(&c->last_key_us, __ATOMIC_RELAXED);
		if (key != 0 && now - key >= lim && now - c->last_force_us >= lim / 2)
			force_key(c);
	}
	return G_SOURCE_CONTINUE;
}

/* 開始から 2 秒後に、エンコーダが上流に問い合わせるのと同じ latency の問い合わせ（エンコーダの入力のパッドの上流へ）を
 * ログに出す。VA-API のエンコーダは、ここでライブと答えられないと出力を 4 フレーム待たせる（2026-12-15 の調査） */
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
				log_msg("エンコーダ %s の上流の遅延：ライブ %d、最小 %.1f ms", GST_OBJECT_NAME(e), live,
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
		log_msg("標準入力が閉じました（親がいません）。終了します");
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
			/* カーソルを映像に重ねるかの切り替え。すぐに今のフレームで作り直して送る */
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
			log_msg("カーソルを映像に%s", want ? "重ねます" : "重ねません");
		} else if (len > 0) {
			log_msg("不明な指示を無視しました");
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
		log_msg("GStreamer のエラー（%s）: %s", GST_OBJECT_NAME(msg->src), err ? err->message : "?");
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

static int check_elements(void)
{
	const char *need[] = {"appsrc", "appsink", "fdsink", "videoconvert", NULL};
	int ok = 1;
	for (int i = 0; need[i]; i++) {
		GstElementFactory *f = gst_element_factory_find(need[i]);
		if (f == NULL) {
			log_msg("GStreamer の要素 %s がありません", need[i]);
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
		"使い方: %s --node <ID> [--pw-fd <FD>] [--cursor-fd <FD>] [--fps <N>] [--keepalive-ms <N>] [--embed] [--framed] [--idr-ms <N>] -- <パイプラインの残り>\n"
		"        %s --check\n",
		argv0, argv0);
	return 2;
}

int main(int argc, char **argv)
{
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
			log_msg("--cursor-fd %d が開いていません", c.cursor_fd);
			return 2;
		}
		(void)fcntl(c.cursor_fd, F_SETFD, FD_CLOEXEC);
	}
	signal(SIGPIPE, SIG_IGN);

	/* パイプライン：appsrc name=y2src ! <残り> */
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
		log_msg("パイプラインを作れません: %s", perr ? perr->message : "?");
		g_clear_error(&perr);
		return 1;
	}
	GstElement *srcel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2src");
	if (srcel == NULL || !GST_IS_APP_SRC(srcel)) {
		log_msg("appsrc が見つかりません");
		return 1;
	}
	c.src = GST_APP_SRC(srcel);
	/* ライブ、時刻は押し込んだ時刻、待ち行列は 3 個まで（超えたら古いものを捨てる） */
	g_object_set(srcel, "is-live", TRUE, "format", GST_FORMAT_TIME, "do-timestamp", TRUE, "max-buffers", (guint64)3,
		     "leaky-type", 2 /* GST_APP_LEAKY_TYPE_DOWNSTREAM */, "block", FALSE, NULL);

	if (c.framed) {
		GstElement *sinkel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2out");
		if (sinkel == NULL || !GST_IS_APP_SINK(sinkel)) {
			log_msg("--framed には、パイプラインの最後の appsink name=y2out が要ります");
			return 1;
		}
		/* 時刻合わせをせず、受けたらすぐ書く */
		g_object_set(sinkel, "sync", FALSE, "async", FALSE, "max-buffers", 0u, "drop", FALSE, NULL);
		GstAppSinkCallbacks cb = {.new_sample = on_new_sample};
		gst_app_sink_set_callbacks(GST_APP_SINK(sinkel), &cb, &c, NULL);
		c.sink = sinkel; /* 終わりまで持つ */
		signal(SIGPIPE, SIG_IGN); /* 親がいなくなったら write が EPIPE を返す */
	}

	GstElement *midel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2mid");
	GstElement *encel = gst_bin_get_by_name(GST_BIN(c.pipeline), "y2enc");
	if ((midel != NULL) != (encel != NULL) || (midel != NULL && (!GST_IS_APP_SINK(midel) || !GST_IS_APP_SRC(encel)))) {
		log_msg("appsink name=y2mid と appsrc name=y2enc は、両方そろえて置きます");
		return 1;
	}
	g_mutex_init(&c.pace_lock);
	if (midel != NULL) {
		c.enc_src = GST_APP_SRC(encel);
		/* async=false：二つの流れがあるパイプラインで、この sink が最初の 1 枚を持ったまま再生への移行を待ち続けない */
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
		log_msg("パイプラインを開始できません");
		return 1;
	}

	pw_init(NULL, NULL);
	c.loop = pw_thread_loop_new("y2-capture", NULL);
	c.context = pw_context_new(pw_thread_loop_get_loop(c.loop), NULL, 0);
	if (c.loop == NULL || c.context == NULL) {
		log_msg("PipeWire を初期化できません");
		return 1;
	}
	if (pw_thread_loop_start(c.loop) < 0) {
		log_msg("PipeWire のスレッドを開始できません");
		return 1;
	}
	pw_thread_loop_lock(c.loop);
	c.core = c.pw_fd >= 0 ? pw_context_connect_fd(c.context, fcntl(c.pw_fd, F_DUPFD_CLOEXEC, 3), NULL, 0)
			      : pw_context_connect(c.context, NULL, 0);
	if (c.core == NULL) {
		pw_thread_loop_unlock(c.loop);
		log_msg("PipeWire に接続できません");
		return 1;
	}
	pw_core_add_listener(c.core, &c.core_listener, &core_events, &c);
	c.stream = pw_stream_new(c.core, "y2-capture",
				 pw_properties_new(PW_KEY_MEDIA_TYPE, "Video", PW_KEY_MEDIA_CATEGORY, "Capture",
						   PW_KEY_MEDIA_ROLE, "Screen", NULL));
	if (c.stream == NULL) {
		pw_thread_loop_unlock(c.loop);
		log_msg("PipeWire のストリームを作れません");
		return 1;
	}
	pw_stream_add_listener(c.stream, &c.stream_listener, &stream_events, &c);
	uint8_t pod[1024];
	struct spa_pod_builder b = SPA_POD_BUILDER_INIT(pod, sizeof(pod));
	const struct spa_pod *params[1];
	params[0] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_Format, SPA_PARAM_EnumFormat,
		SPA_FORMAT_mediaType, SPA_POD_Id(SPA_MEDIA_TYPE_video),
		SPA_FORMAT_mediaSubtype, SPA_POD_Id(SPA_MEDIA_SUBTYPE_raw),
		SPA_FORMAT_VIDEO_format, SPA_POD_CHOICE_ENUM_Id(5, SPA_VIDEO_FORMAT_BGRx, SPA_VIDEO_FORMAT_BGRx,
			SPA_VIDEO_FORMAT_BGRA, SPA_VIDEO_FORMAT_RGBx, SPA_VIDEO_FORMAT_RGBA),
		SPA_FORMAT_VIDEO_size, SPA_POD_CHOICE_RANGE_Rectangle(&SPA_RECTANGLE(1280, 720), &SPA_RECTANGLE(1, 1),
			&SPA_RECTANGLE(Y2_FRAME_MAX_W, Y2_FRAME_MAX_H)),
		/* Mutter は 0/1（可変）。固定の値の提供側（試験の pipewiresink など）とも取り決められるよう範囲にする */
		SPA_FORMAT_VIDEO_framerate, SPA_POD_CHOICE_RANGE_Fraction(&SPA_FRACTION(0, 1), &SPA_FRACTION(0, 1),
			&SPA_FRACTION(1000, 1)),
		SPA_FORMAT_VIDEO_maxFramerate, SPA_POD_CHOICE_RANGE_Fraction(&SPA_FRACTION((uint32_t)c.fps, 1),
			&SPA_FRACTION(1, 1), &SPA_FRACTION((uint32_t)c.fps, 1)));
	/* ノード ID は target_id で渡す（PW_KEY_TARGET_OBJECT の数字は object.serial と解釈される。段階 0 の記録） */
	if (pw_stream_connect(c.stream, PW_DIRECTION_INPUT, c.node, PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS,
			      params, 1) < 0) {
		pw_thread_loop_unlock(c.loop);
		log_msg("PipeWire のストリームに接続できません");
		return 1;
	}
	pw_thread_loop_unlock(c.loop);
	g_timeout_add_seconds(2, log_latency, &c);
	log_msg("開始しました（ノード %u、fps %d、送り直し %d ms）", c.node, c.fps, c.keepalive_ms);

	g_main_loop_run(c.main);

	c.stopping = 1;
	g_source_remove(ka);
	/* 先に PipeWire を止め（新しいバッファを受けない）、パイプラインを止めて GStreamer が持つ画素を手放させ
	 * （PipeWire のバッファが返る）、最後のフレームも手放してから、ストリームを壊す */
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
	log_msg("終了（バッファ %" PRIu64 "、画素なし %" PRIu64 "、押し込み %" PRIu64 "、送り直し %" PRIu64 "、写した %" PRIu64 "、合成した %" PRIu64
		"、捨てた画素 %" PRIu64 "、捨てたカーソル %" PRIu64 "、書いたアクセスユニット %" PRIu64 "、変換の済んだフレーム %" PRIu64
		"、その送り直し %" PRIu64 "）",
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
