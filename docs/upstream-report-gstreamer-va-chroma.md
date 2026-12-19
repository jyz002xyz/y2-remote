<!--
上流への不具合の報告の英語の版（y2-remote の開発中に見つけたもの）。報告の状況は各プロジェクトの課題の一覧を参照。
-->

## Title

va: chroma plane shifted by 32 rows (NV12 sysmem → vah264lpenc) or rows skewed (BGRx sysmem → vapostproc → vah264lpenc) at certain sizes (iHD, Ice Lake)

## Environment

- Ubuntu 26.04.1 LTS, Linux 7.3.1
- Intel Core i5-1038NG7 (Ice Lake), Iris Plus Graphics G7 [8086:8a53]
- GStreamer 1.28.2 (Ubuntu package gstreamer1.0-plugins-bad 1.28.2-1ubuntu1.3)
- libva 2.23.0, intel-media-va-driver (iHD) 26.1.2
- Encoder: `vah264lpenc` (VAEntrypointEncSliceLP; this GPU has no `vah264enc`)
- For checking the output: FFmpeg 8.0.1 and `openh264dec` (both are software decoders, so the GPU decoder plays no part)

## Description

When system-memory frames go to the VA H.264 low-power encoder, the encoded picture is wrong for some sizes. There are two separate cases:

1. **NV12 in system memory → `vah264lpenc`.**
   - The chroma (UV) plane comes out 32 luma rows lower than it should be.
   - The top 32 rows have no chroma (they decode as bright green, U=V=0). Luma is in the right place.
   - This depends only on the **height**: it happens when rounding the height up to a multiple of 16 gives a different value from rounding it up to a multiple of 32. Examples are 720, 712, 900, 1200 and 648.
2. **BGRx in system memory → `vapostproc` → `video/x-raw(memory:VAMemory),format=NV12` → `vah264lpenc`.**
   - Every row is shifted further than the one above it, so the picture is skewed diagonally.
   - This depends only on the **width**, with the same 16 vs. 32 condition. Examples are 1360, 1680 and 1200.

`x264enc` gives a correct picture at every size I tried. FFmpeg's `h264_vaapi` (same driver, same entrypoint) is correct at 1280x720 too; see "Analysis".

## Steps to reproduce

Only `gst-launch-1.0` is needed. `openh264dec` is used to decode, so the result does not depend on the VA decoder.

Case 1, NV12 in system memory, 1280x720 (broken):

```sh
gst-launch-1.0 videotestsrc num-buffers=10 pattern=smpte \
  ! video/x-raw,width=1280,height=720,framerate=30/1 \
  ! videoconvert ! video/x-raw,format=NV12 \
  ! vah264lpenc ! h264parse ! filesink location=nv12-1280x720.h264
gst-launch-1.0 filesrc location=nv12-1280x720.h264 ! h264parse ! openh264dec \
  ! videoconvert ! pngenc snapshot=true ! filesink location=nv12-1280x720.png
```

Same pipeline at 1280x768 (correct, for comparison):

```sh
gst-launch-1.0 videotestsrc num-buffers=10 pattern=smpte \
  ! video/x-raw,width=1280,height=768,framerate=30/1 \
  ! videoconvert ! video/x-raw,format=NV12 \
  ! vah264lpenc ! h264parse ! filesink location=nv12-1280x768.h264
gst-launch-1.0 filesrc location=nv12-1280x768.h264 ! h264parse ! openh264dec \
  ! videoconvert ! pngenc snapshot=true ! filesink location=nv12-1280x768.png
```

Case 2, BGRx in system memory through `vapostproc`, 1360x768 (broken); change the width to 1280 for a correct result:

```sh
gst-launch-1.0 videotestsrc num-buffers=10 pattern=smpte \
  ! video/x-raw,format=BGRx,width=1360,height=768,framerate=30/1 \
  ! vapostproc ! "video/x-raw(memory:VAMemory),format=NV12" \
  ! vah264lpenc ! h264parse ! filesink location=pp-1360x768.h264
gst-launch-1.0 filesrc location=pp-1360x768.h264 ! h264parse ! openh264dec \
  ! videoconvert ! pngenc snapshot=true ! filesink location=pp-1360x768.png
```

## Expected result

SMPTE colour bars, the same as the input. You can make a reference image with `videotestsrc num-buffers=1 pattern=smpte ! video/x-raw,format=NV12,width=1280,height=720 ! videoconvert ! pngenc ! filesink location=ref.png` (use `format=BGRx` and the matching size for case 2).

## Actual result

- `nv12-1280x720.png`:
  - The top 32 rows are bright green (their average is RGB 4, 205, 0).
  - The colour of every bar is drawn 32 rows lower than its luma, so each colour edge has a 32-row band of the wrong colour.
  - Against the reference, 9.3% of pixels differ by more than 40 in some channel. SMPTE bars are mostly flat areas, so only the edges show up in that figure.
- `nv12-1280x768.png`: correct (0.3% of pixels differ, from coding noise at the edges).
- `pp-1360x768.png`: the bars are diagonal stripes, because each row starts at the wrong offset. 85.3% of pixels differ.
- `pp-1280x768.png`: correct (0.0%).

Results by size. A pipeline is marked "broken" when 75–100% of pixels differ by more than 40 and "ok" when 0–5% do, using `pattern=colors` with BGRx input and decoding with FFmpeg:

| Size | videoconvert → NV12 (sysmem) → vah264lpenc | vapostproc (BGRx sysmem → VA NV12) → vah264lpenc |
|---|---|---|
| 1280x720 | broken | ok |
| 1280x712 | broken | ok |
| 1280x768 | ok | ok |
| 1280x800 | ok | ok |
| 1360x768 | ok | broken |
| 1364x768 | ok | ok |
| 1366x768 | ok | ok |
| 1368x768 | ok | ok |
| 1440x900 | broken | ok |
| 1536x960 | ok | ok |
| 1600x900 | broken | ok |
| 1680x1050 | ok | broken |
| 1920x1080 | ok | ok |
| 1920x1200 | broken | ok |
| 2560x1440 | ok | ok |
| 1024x600 | ok | ok |
| 1152x648 | broken | ok |
| 1200x720 | broken | broken |

Putting `identity drop-allocation=true` in front of the encoder makes no difference: frames are still copied into a VA surface without the encoder's pool, and the result is the same.

## Analysis

- **What the driver reports for the surface layout.** I created NV12 surfaces with `vaCreateSurfaces` and read their layout with `vaDeriveImage` and `vaCreateImage`:

  | Surface | UV plane starts at |
  |---|---|
  | 1280x720 | byte 942080 = 1280 × 736 (row 736, the height rounded up to 32); pitch 1280 |
  | 1280x712 | row 736 |
  | 1920x1080 | row 1088 |
  | 1280x768 | row 768 |

  The usage hint (`VASurfaceAttribUsageHint`: none, generic, decoder, encoder, vpp_read or vpp_write) does not change this.
- **FFmpeg does not show the problem.** The following encodes correctly at both 1280x720 and 1280x768, with the same driver and entrypoint:

  ```sh
  ffmpeg -vaapi_device /dev/dri/renderD128 -f lavfi -i smptebars=size=1280x720 \
    -vf format=nv12,hwupload -c:v h264_vaapi -low_power 1 out.h264
  ```
- **My guess.**
  - When the frame is uploaded, it is written with the 32-row aligned layout that the driver reports, but the encoder reads the input surface as if it were 16-row aligned.
  - At 1280x720 that means UV is written from row 736 and read from row 720. Chroma moves down by 16 chroma rows, which is 32 luma rows, and the first 32 luma rows get UV = 0.
  - The `vapostproc` case looks like the same mismatch in the horizontal direction: the row pitch of the BGRx input or of the intermediate surface is 16- vs. 32-aligned.
  - I suspect the code in the GStreamer va plugin that copies system memory into a VA surface, or the code that creates and describes the encoder's input surfaces, but I have not confirmed which one.

## Workaround

Pick the path for each size:

- If the width does not hit the condition, convert on the GPU with `vapostproc` to `VAMemory` NV12.
- If the height does not hit it, convert to NV12 on the CPU with `videoconvert` and pass system memory.
- `x264enc` is always correct.

## Not tested

- `vah264enc` (the non-low-power entrypoint is not available on this GPU)
- `vah265lpenc` (my caps did not negotiate)
- Other GPUs and drivers
- GStreamer main

## Possibly related

- #1238 "vah264enc: greenish artifacts at certain resolution"
