<!--
上流への不具合の報告の英語の版（y2-remote の開発中に見つけたもの）。報告の状況は各プロジェクトの課題の一覧を参照。
-->

## Title

pipewiresrc: answers LATENCY queries with live=FALSE until the stream has started, but sends caps downstream before that, so elements that decide at set_caps time treat the source as non-live

## Environment

- Ubuntu 26.04.1 LTS, Linux 7.3.1
- PipeWire 1.6.2 (Ubuntu package gstreamer1.0-pipewire 1.6.2-1ubuntu1.3)
- GStreamer 1.28.2 (Ubuntu package gstreamer1.0-plugins-bad 1.28.2-1ubuntu1.3)
- Intel Core i5-1038NG7 (Ice Lake), intel-media-va-driver (iHD) 26.1.2. The GPU is only needed for `vah264lpenc`, the downstream element used here to show the problem.

## Description

`pipewiresrc` calls `gst_base_src_set_live(TRUE)` when it is created. However, the value it gives in its own LATENCY query handler, `pwsrc->is_live`, stays FALSE until `parse_stream_properties()` runs. That happens after the stream reaches STREAMING, and that is after the negotiated caps have already been pushed downstream.

Some elements ask the upstream LATENCY when they receive caps, and do not ask again unless the caps change. Those elements therefore see a non-live source. The VA encoders are an example: `gstvabaseenc.c` `set_format()` uses the answer to pick `preferred_output_delay`, which is 4 frames when the source is non-live and 0 when it is live.

For a screen-cast stream the cost is large. Such a stream only delivers a frame when the screen changes (or every `keepalive-time`), so the encoder holds back the newest frame until more frames have arrived.

- In a remote-desktop application, the time from a mouse move to seeing it on the remote side was a median of 174–277 ms.
- With the workaround below, it fell to 49–58 ms.

## Steps to reproduce

Only `gst-launch-1.0` is needed; no screen-cast portal. `pipewiresink` provides a Video/Source node.

Terminal 1, the source:

```sh
gst-launch-1.0 videotestsrc is-live=true \
  ! video/x-raw,format=BGRx,width=640,height=480,framerate=30/1 \
  ! pipewiresink mode=provide \
      stream-properties="props,media.class=Video/Source,node.name=repro-src"
```

Terminal 2, the consumer:

```sh
GST_DEBUG=videoencoder:5,pipewiresrc:5 gst-launch-1.0 \
  pipewiresrc target-object=repro-src do-timestamp=true num-buffers=30 \
  ! videoconvert ! video/x-raw,format=NV12 ! vah264lpenc ! fakesink 2>&1 \
  | grep -E "set format|set_latency|live [01]"
```

For comparison, run the same consumer with `identity sync=true` added straight after `pipewiresrc`. Also compare a live `videotestsrc` in place of `pipewiresrc`:

```sh
GST_DEBUG=videoencoder:5 gst-launch-1.0 videotestsrc is-live=true num-buffers=30 \
  ! video/x-raw,format=BGRx,width=640,height=480,framerate=30/1 \
  ! videoconvert ! video/x-raw,format=NV12 ! vah264lpenc ! fakesink 2>&1 \
  | grep set_latency
```

## Expected result

`pipewiresrc` is a live source, so the encoder should treat it as live and report `min_latency:0:00:00.000000000`, as it does for a live `videotestsrc`.

## Actual result

The encoder sets a latency of 4 frames (133 ms at 30 fps). `pipewiresrc` only decides it is live 5 ms later:

```
0:00:00.038728739 ... gstpipewiresrc.c:1229:gst_pipewire_src_negotiate:<pipewiresrc0> set format video/x-raw, format=(string)BGRx, ...
0:00:00.039613581 ... gstvideoencoder.c:2987:gst_video_encoder_set_latency:<vah264lpenc0> min_latency:0:00:00.133333333 max_latency:0:00:00.133333333
0:00:00.044773068 ... gstpipewiresrc.c:947:parse_stream_properties:<pipewiresrc0> live 1
```

The comparisons both give `min_latency:0:00:00.000000000`:

- with `identity sync=true` after `pipewiresrc`;
- with a live `videotestsrc` instead of `pipewiresrc`.

## Analysis

The line numbers below are from PipeWire 1.6.2, `src/gst/gstpipewiresrc.c`:

- **Line 520, in init.** `gst_base_src_set_live (GST_BASE_SRC (src), TRUE);` is called here, but `pwsrc->is_live` keeps its initial value of FALSE.
- **Line 1508, `gst_pipewire_src_query()`, GST_QUERY_LATENCY.** The answer is `gst_query_set_latency (query, pwsrc->is_live, pwsrc->min_latency, pwsrc->max_latency);`.
- **`gst_pipewire_src_negotiate()`.** Line 1230 pushes the caps downstream with `gst_base_src_set_caps (..., negotiated_caps)`. Only after that, line 1234 calls `gst_pipewire_src_stream_start()`.
- **`gst_pipewire_src_stream_start()`, line 985.** After waiting for STREAMING it calls `parse_stream_properties()`. Line 944 there is `is_live = pwsrc->is_live = var ? pw_properties_parse_bool(var) : TRUE;`, which is the first time `is_live` becomes TRUE.
- **The consumer side**, GStreamer 1.28, `subprojects/gst-plugins-bad/sys/va/`:
  - `gstvabaseenc.c`, lines 905–908, `set_format()`: `base->is_live = FALSE; query = gst_query_new_latency (); if (gst_pad_peer_query (...)) gst_query_parse_latency (query, &base->is_live, NULL, NULL);`
  - `gstvah264enc.c`, lines 1606–1610: `preferred_output_delay` is 0 if `base->is_live`, otherwise 4.
  - This is not re-evaluated unless the caps change.

## Possible fixes

1. Initialise `pwsrc->is_live` to TRUE, to match `gst_base_src_set_live(TRUE)`. `parse_stream_properties()` can still set it to FALSE for streams that set `stream.is-live=false`.
2. Or decide `stream.is-live` before the caps are pushed downstream.
3. Or post a latency message (`gst_message_new_latency`) when `is_live` changes. This alone would not help the VA encoders, which do not check liveness again on a latency reconfiguration, so 1 or 2 is more reliable.

## Workaround

Put `identity sync=true` straight after `pipewiresrc`. An identity with sync=true always answers the LATENCY query with live=TRUE.

With `do-timestamp=true` the buffer timestamps are already in the past, so the sync adds no waiting. In our application this brought the mouse-move latency back to about 50 ms.

## Not tested

- PipeWire master. The same code there looks unchanged apart from line numbers.
- Encoders other than `vah264lpenc`. Other VA encoders such as `vah265lpenc` share the base class, so I expect the same behaviour.
- Streams that set `stream.is-live=false`.

## Related note for GStreamer (not filed)

The VA encoders decide liveness once in `set_format()` and never look at it again. With a source whose liveness changes after caps (as here), they keep the non-live output delay for the whole stream.
