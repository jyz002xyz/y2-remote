# IPC protocol specification v1

[日本語版](IPC.ja.md)

Defines the communication between the gateway and the helper. It is OS-independent.
The implementation lives in the shared module `ipc/` (Go) and is used by the gateway, the mock helper, and helper-linux.
The macOS helper (in development, not released) implements this specification separately, in Swift.

Changes from v0 are summarized in [Section 7](#7-differences-from-v0). v0 and v1 are incompatible; the connection is closed during the handshake.

## 1. Transport

| Item | Details |
|---|---|
| Type | Unix domain socket (SOCK_STREAM) |
| Path | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`. If `XDG_RUNTIME_DIR` is unset, `~/.y2-remote/helper.sock` |
| Directory | Permissions 0700. Error if not owned by the current user. Symbolic links are not allowed. Looser permissions are fixed to 0700 |
| Socket | Permissions 0600 (created with umask 0177, then also chmod-ed after creation) |
| Listening | The helper listens and the gateway connects |
| Existing socket | If it responds, it is an error ("another process is running"). If it does not respond, it is treated as a stale socket and removed. Files other than sockets are never removed |
| Connections | The helper accepts only one gateway at a time. A second connection is closed |

### Peer UID check

Immediately after connecting, each side checks the UID of the peer process and disconnects if it differs from its own UID. Implemented with `golang.org/x/sys/unix` without cgo.

- Linux: `getsockopt(SOL_SOCKET, SO_PEERCRED)` (`unix.GetsockoptUcred`)
- macOS: `getsockopt(SOL_LOCAL, LOCAL_PEERCRED)` (`unix.GetsockoptXucred`; the same source of information as `getpeereid(3)`)

The gateway's admin socket (`admin.sock`, used by `gateway enroll`) follows the same rules for location, permissions, and UID check. Its protocol is separate from IPC (a single-line JSON request and response).

## 2. Framing

```
+----------------+--------+------------------+
| length (4, BE) | type(1)| payload (length-1)|
+----------------+--------+------------------+
```

- `length` is **the combined length of the 1-byte type and the payload**, as an unsigned 32-bit big-endian integer.
- If `length` is 0 or exceeds `MaxFrameLength = 8 MiB (8,388,608)`, the connection is closed immediately, before reading the payload.
- An unknown `type` also causes an immediate disconnect before reading the payload.
- The gateway disconnects a helper that sends more than 200 CONTROL messages per second for long (a burst of 1000 is allowed).
- EOF in the middle of a frame (within the header or the payload) is an error and causes a disconnect. Only EOF at a frame boundary is treated as a normal end.
- **An invalid type, length, content, or sequence number is logged and then the connection is closed.** Invalid messages are never skipped to continue.
- Writing one frame must complete within 2 seconds. If it takes longer, the writer closes the connection (because a partially written frame corrupts the stream).

## 3. Handshake

1. After connecting, each side sends `HELLO` as its first message (without waiting for the peer's HELLO).
2. If the first message received is not `HELLO`, disconnect.
3. If `version` differs from one's own version, disconnect (`1` in v1; no connection is made with a v0 peer).
4. If `role` is the same as one's own, disconnect (gateway-to-gateway and helper-to-helper are not allowed).
5. A second or later `HELLO` is treated as an invalid message and causes a disconnect.
6. The handshake timeout is 3 seconds.
7. The gateway connects again after a disconnect. Failed attempts double the wait before the next one, starting at
   200 ms: up to 2 seconds while the helper cannot be reached, up to 30 seconds after a failed handshake or a
   connection that ended within 10 seconds of the handshake (something accepts the connection but no working helper is
   behind it, e.g. a socket-activated ssh to a machine whose helper is not running). A connection that lasts 10 seconds
   ends the run of failures. Only the first failure of a run is logged at its own level, and the end of the run once.

## 4. Message types

| type | Name | Sender | Sequence number | payload |
|---|---|---|---|---|
| 0x01 | HELLO | Both | No | JSON |
| 0x02 | VIDEO_FRAME | helper | No | Binary |
| 0x03 | MOTION | gateway | No | Binary, 8 bytes |
| 0x04 | KEY | gateway | **Yes** | Binary |
| 0x05 | TEXT | gateway | **Yes** | Binary (sequence number + UTF-8) |
| 0x06 | CONTROL | Both (direction fixed per subtype) | No | JSON |
| 0x07 | BUTTON | gateway | **Yes** | Binary, 17 bytes |
| 0x08 | WHEEL | gateway | **Yes** | Binary, 20 bytes |
| 0x09 | CURSOR_SHAPE | helper | No | Binary (20 bytes + PNG). Added 2026-12-15 |
| 0x0A | CURSOR_STATE | helper | No | Binary, 13 bytes. Added 2026-12-15 |
| 0x0B | CLIP_CONTROL | Both (direction fixed per subtype) | No | JSON. Added 2026-12-19 (section 9.1) |
| 0x0C | CLIP_DATA | Both | No | Binary (14 bytes + 1–16384 bytes). Added 2026-12-19 (section 9.1) |
| 0x0D | AUDIO_FRAME | helper | No | Binary (8 bytes + 1–1276 bytes). Added 2026-12-27 (section 9.5) |

The receiver checks the sender's role. Receiving a type that the sender's role may not send causes a disconnect. Examples: a KEY arriving from the helper, a VIDEO_FRAME arriving from the gateway, etc.

All JSON payloads are parsed strictly. Specifically, they must be valid UTF-8, contain no unknown fields, and have no extra data after the JSON value.

Coordinates (x, y) are float32 BE, normalized relative to the video (top-left is 0, 0; bottom-right is 1, 1). NaN and values outside 0..1 are invalid.

### 4.1 HELLO (0x01)

```json
{"version":1,"role":"helper","platform":"mock","capabilities":["text_input","input_echo"]}
```

| Field | Type | Description |
|---|---|---|
| version | int (required) | Protocol version. `1` in v1 |
| role | string | `gateway` or `helper` |
| platform | string | Required for helper; one of `macos` / `windows` / `linux-wayland` / `linux-x11` / `mock`. Empty for gateway |
| capabilities | string[] | Up to 32 entries. Each entry matches `[a-z0-9_]{1,32}`. Unknown capabilities are accepted and ignored |
| host_layout | string (optional) | Helper only (added 2026-12-19). The host's keyboard layout found by the helper: `us`, `jp`, another xkb name (`gb`, `us+dvorak`, ...) or omitted if unknown. Printable ASCII, up to 64 bytes. The gateway uses it when `host-layout` is not configured (docs/CONFIGURATION.md) |
| host_layout_from | string (optional) | Helper only. Where `host_layout` was found, for logs (for example `mru-sources ibus:anthy -> sources xkb:jp`). Printable ASCII, up to 200 bytes |

Known capabilities: `window_capture` (per-window capture; reserved, not implemented), `text_input` (can inject TEXT), `clipboard` (added 2026-12-19; clipboard sharing, section 9.1), `clipboard_files` (added 2026-12-20; files too, section 9.1), `input_echo` (echoes received input back via CONTROL input_echo; for the mock), `capture_on_demand` (added 2026-12-15; see below), `text_method_select` (added 2026-12-15; see below), `cursor_metadata` (added 2026-12-15; sends the host cursor as CURSOR_SHAPE and CURSOR_STATE, sections 4.9 and 4.10), `secure_input` and `input_counts` (added 2026-12-19; section 9.2), `capture_recreate` (added 2026-12-19; section 9.3), `secure_desktop` (added 2026-12-19; section 9.4), `no_picture` (declared by the gateway; added 2026-12-28; section 9.4), `no_lock` (declared by the gateway; added 2026-12-31; section 9.4), `sound` (added 2026-12-27; section 9.5), `fit_screen` (added 2026-12-28; section 9.6), `text_field` (added 2026-12-28; section 9.7).

`capture_on_demand`: the helper does not start screen capture and input injection merely on connection; it starts on receiving CONTROL `capture_start` and stops on `capture_stop` (or disconnect). The gateway sends `capture_start` when the number of authenticated clients (screen-sharing WebSockets) becomes one or more, and `capture_stop` when it becomes zero. When the helper reconnects, the gateway resends `capture_start` if there are clients. Input the helper receives while not capturing is discarded. These messages are not sent to helpers that do not declare it (such as the mock), which keep receiving video for the whole connection as before.

`text_method_select`: the helper allows the method of inserting committed text (TEXT) to be switched by client action. The methods are `ibus` (passes committed text via the input method; does not use the clipboard) and `clipboard` (puts the text on the clipboard and injects a paste key; overwrites the clipboard).
- The helper reports the current method (`method`) and available methods (`methods`) via CONTROL `text_method` when screen capture starts (after `capture_start` with `capture_on_demand`; right after connecting if not declared) and every time it receives `set_text_method`. The available methods depend on the environment (only `["clipboard"]` if IBus is unavailable). The default is the first entry of `methods`
- The gateway relays `set_text_method` from the client's control channel as-is, and relays `text_method` from the helper to the client (it remembers the last notification and also sends it when the control channel opens)
- The switch is effective only for the session: every time an authenticated client connects (including replacement by a reload, etc.), the gateway sends `set_text_method` (`ibus`) to restore the default. A helper asked for an unavailable method keeps its method unchanged and reports the current method again
- `set_text_method` is not sent to helpers that do not declare it (rejected on the gateway's sending side)

The gateway keeps the received HELLO and notifies the client over the control channel.

HELLO JSON is limited to 4 KiB.

### 4.2 VIDEO_FRAME (0x02, helper → gateway)

| Offset | Length | Content |
|---|---|---|
| 0 | 8 | `pts_us`: uint64 BE. Presentation time (microseconds). Should be monotonically increasing |
| 8 | 1 | flags: bit0 = keyframe (contains an IDR). All other bits must be 0 |
| 9 | rest | One H.264 Annex-B access unit. Must start with `00 00 01` or `00 00 00 01` |

- Access units containing an IDR must also contain SPS/PPS, so that peers joining midway can start decoding.
- AUD (NAL type 9) may or may not be included (the gateway's RTP packetizer strips it).
- The gateway uses the difference in `pts_us` between consecutive frames as the RTP timestamp increment. When the difference cannot be obtained, 33 ms is used; the upper limit is 1 second.
- The gateway has a bounded send queue (8 frames) per peer. On overflow, frames for that peer are dropped until the next keyframe, and a `keyframe_request` is sent (docs/ARCHITECTURE.md).

### 4.3 MOTION (0x03, gateway → helper)

Fixed 8 bytes. Represents pointer movement (absolute coordinates) only.

| Offset | Length | Content |
|---|---|---|
| 0 | 4 | x: float32 BE |
| 4 | 4 | y: float32 BE |

- It arrives from the client over a channel without retransmission (motion), so some may be missing. Since it is overwritten by the next MOTION, the helper can ignore gaps and simply move to the latest coordinates.
- It carries no button state (that is sent with BUTTON).

### 4.4 BUTTON (0x07, gateway → helper)

Fixed 17 bytes.

| Offset | Length | Content |
|---|---|---|
| 0 | 8 | seq: sequence number (uint64 BE; [Section 5](#5-sequence-numbers-for-input-messages)) |
| 8 | 4 | x: float32 BE |
| 12 | 4 | y: float32 BE |
| 16 | 1 | buttons: the full set of buttons held after the change. bit0 = left, bit1 = right, bit2 = middle, bit3 = back, bit4 = forward (same assignment as W3C `PointerEvent.buttons`). bits 5–7 are 0 |

- The helper first moves the pointer to (x, y), then injects presses and releases based on the difference from the previous buttons.
- Presses and releases are treated as occurring at these coordinates (so the position does not drift even if the preceding MOTION was lost).

### 4.5 WHEEL (0x08, gateway → helper)

Fixed 20 bytes.

| Offset | Length | Content |
|---|---|---|
| 0 | 8 | seq: sequence number |
| 8 | 4 | x: float32 BE |
| 12 | 4 | y: float32 BE |
| 16 | 2 | dx: int16 BE. 1 notch = 120. Positive is rightward |
| 18 | 2 | dy: int16 BE. 1 notch = 120. Positive is downward |

- A message with both dx and dy equal to 0 is invalid.

### 4.6 KEY (0x04, gateway → helper)

| Offset | Length | Content |
|---|---|---|
| 0 | 8 | seq: sequence number |
| 8 | 1 | flags: bit0 = down (1 for press, 0 for release). All other bits are 0 |
| 9 | 1 | mods: bit0 = Shift, bit1 = Ctrl, bit2 = Alt, bit3 = Meta, bit4 = CapsLock. bits 5–7 are 0 |
| 10 | 1 | code_len |
| 11 | code_len | code: W3C `KeyboardEvent.code` string (ASCII) |

- The format of code is `^[A-Z][A-Za-z0-9]{0,31}$` (e.g. `KeyA`, `ArrowLeft`, `F12`, `NumpadEnter`, `IntlRo`).
- The payload length must equal `11 + code_len`.
- Each helper converts to OS-specific key codes (evdev, macOS virtual key codes). Codes not in the conversion table are logged and ignored by the helper (no disconnect).
- mods is informational. Modifier keys themselves also arrive as KEY (e.g. `ShiftLeft`), so the helper should, as a rule, inject the individual KEYs.

### 4.7 TEXT (0x05, gateway → helper)

| Offset | Length | Content |
|---|---|---|
| 0 | 8 | seq: sequence number |
| 8 | rest | Committed text (UTF-8). Input from an IME's compositionend or the iPhone software keyboard |

- The text is 1 to **1024** bytes (4096 in v0). Text that is invalid UTF-8, or that contains control characters (U+0000–001F, U+007F–009F) other than newline (U+000A) and tab (U+0009), is invalid. Control keys are sent with KEY.
- TEXT must not be sent to a helper without the `text_input` capability (the gateway checks before sending and discards it in that case).

### 4.8 CONTROL (0x06)

JSON. The subtype is given by `type`. Unknown subtypes and fields not belonging to the subtype are invalid. Limited to 16 KiB.

| type | Direction | Fields | Description |
|---|---|---|---|
| `keyframe_request` | gateway → helper | None | Requests that the next frame be an IDR |
| `set_video` | gateway → helper | width, height, fps | Requests a change of resolution and fps |
| `release_all` | gateway → helper | None | **(v1)** Requests release of all keys and buttons currently held ([Section 6](#6-stuck-input-prevention-release_all)) |
| `video_info` | helper → gateway | width, height, fps, encoder (optional) | Reports the current video parameters. Sent right after connecting and on change. encoder is the name of the encoder in use (lowercase letters, digits, `_`, `-`, up to 32 characters; e.g. `vah264lpenc`, `x264enc`). The gateway passes it to the client as-is, which shows it in a corner of the screen (added 2026-12-14. Backward compatible: may be omitted; invalid on subtypes other than `video_info`) |
| `input_echo` | helper → gateway | text (1–256 bytes) | Summary of the received input (for the mock; `input_echo` capability) |
| `capture_start` | gateway → helper | None | Requests that screen capture and input injection start (sent only to `capture_on_demand` helpers. Added 2026-12-15) |
| `capture_stop` | gateway → helper | None | Requests that screen capture and input injection stop (same as above) |
| `set_text_method` | gateway → helper | method (`ibus` / `clipboard`) | Requests a switch of the committed-text input method (sent only to `text_method_select` helpers. Added 2026-12-15) |
| `text_method` | helper → gateway | method, methods (1–2 entries, no duplicates, including method) | The current committed-text input method and the available methods (same as above) |
| `set_cursor_mode` | gateway → helper | mode (`client` / `embedded`) | Requests a switch of how the cursor is drawn (sent only to `cursor_metadata` helpers. Added 2026-12-15) |
| `cursor_mode` | helper → gateway | mode, modes (1–2 entries, no duplicates, including mode) | The current cursor drawing mode and the available modes. Sent when screen sharing starts and on change (same as above) |
| `ime_reverted` | helper → gateway | None | Notification that the host's input source (the IBus global engine) had been changed externally, so it was switched back to y2-remote-commit before passing committed text (added 2026-12-19). Sent every time it is switched back. The gateway relays `{"type":"ime_reverted"}` to the client's control channel, and the client shows "ホストの入力ソースは使えません。日本語はこのデバイスの IME で変換・確定してください" ("The host input source cannot be used. Use the IME on this device to convert and commit Japanese text") for a few seconds, only once per connection. No capability is required (behavior with helpers that do not send it is unchanged) |
| `text_undelivered` | helper → gateway | None | Notification that committed text was dropped because no text input has the focus on the host (helper-linux: the IBus engine has no focused input target; added 2026-12-21). At most one per second; nothing about the text. The gateway relays `{"type":"text_undelivered"}` to the client's control channel (not logged), and the client shows "No text input field is selected on the host, so the text could not be sent" for a few seconds. No capability is required |
| `scroll_pref` | helper → gateway | natural (boolean, required; must not appear on other subtypes) | The host touchpad's "natural scrolling" setting (added 2026-12-15). The helper reports it when screen capture starts (not reported if it cannot be read). The gateway relays it to the client, remembers the last notification, and also sends it when the control channel opens. The client matches the two-finger scroll direction to it |

Constraints: width is an even number from 160 to 7680, height is an even number from 120 to 4320, fps is 1 to 120.

Examples:

```json
{"type":"keyframe_request"}
{"type":"set_video","width":1920,"height":1080,"fps":30}
{"type":"release_all"}
{"type":"video_info","width":1280,"height":720,"fps":30}
{"type":"video_info","width":1536,"height":960,"fps":30,"encoder":"vah264lpenc"}
{"type":"input_echo","text":"KEY KeyA down mods=[shift] #4"}
{"type":"set_text_method","method":"clipboard"}
{"type":"text_method","method":"ibus","methods":["ibus","clipboard"]}
{"type":"scroll_pref","natural":true}
{"type":"text_method","method":"clipboard","methods":["clipboard"]}
{"type":"ime_reverted"}
{"type":"text_undelivered"}
```

`method` and `methods` may only be specified on `set_text_method` and `text_method` (specifying them elsewhere makes the message invalid). Likewise, `mode` and `modes` may only be specified on `set_cursor_mode` and `cursor_mode`.

The gateway throttles `keyframe_request` to at most once per 500 ms. Throttled requests are not discarded; a single request is sent once the interval has passed.

### 4.9 CURSOR_SHAPE (0x09, helper → gateway)

The host cursor's shape (`cursor_metadata` capability. Added 2026-12-15). Used when the cursor is not drawn into the video and the client draws it locally.

| Offset | Length | Content |
|---|---|---|
| 0 | 4 | id (uint32 BE, non-zero. An identifier derived from the image, size, and hotspot; the same id means the same content) |
| 4 | 2 + 2 | Width, height (uint16 BE, 1–256 pixels) |
| 8 | 2 + 2 | Hotspot (uint16 BE, 0 ≤ hx ≤ width, 0 ≤ hy ≤ height) |
| 12 | 4 + 4 | Display size (float32 BE, as a fraction of the video width and height; greater than 0 and at most 1) |
| 20 | rest | PNG (RGBA, non-premultiplied alpha. Up to 32 KiB. IHDR width and height must match the values above) |

- The display size is the size of the original shape when overlaid on the video. Even if the video is sent downscaled or the helper has downscaled the image, the client gets the original size by drawing at this fraction
- Large shapes (over 256 pixels, or PNG over 32 KiB) are downscaled by the helper by halves. 32 KiB is the size at which the gateway can send the base64-encoded JSON in a single DataChannel message (64 KiB)
- The gateway checks only the PNG signature and the IHDR size (it does not decode the pixels)
- The helper does not resend a shape with the same id repeatedly. The gateway remembers shapes per id (up to 128) and sends each id to the client only once

### 4.10 CURSOR_STATE (0x0A, helper → gateway)

The host cursor's state (same as above).

| Offset | Length | Content |
|---|---|---|
| 0 | 1 | Flags (bit0: visible, bit1: moved on the host side. Other bits are invalid) |
| 1 | 4 | id (uint32 BE. The shape id when visible, 0 when not) |
| 5 | 4 + 4 | Hotspot position (float32 BE, normalized coordinates 0..1 relative to the video. The last position when not visible) |

- "Not visible" means the cursor is outside the video, hidden, or has an empty shape. The client does not draw it
- "Moved on the host side" means the position is more than 3 pixels away from every position the helper injected recently (within 1 second): the host's mouse or an application moved the cursor. While the user is operating locally, the client draws at the local pointer position, and draws at this position only when this flag is set
- The helper sends only when the state changes. The gateway throttles to at most 30 Hz (sending only the last state for throttled updates)

## 5. Sequence numbers for input messages

BUTTON, WHEEL, KEY, and TEXT (input messages) carry a sequence number (seq, uint64 BE) in their first 8 bytes.

- The sender (gateway) assigns numbers **starting from 1 per connection**, incrementing by 1 in write order. MOTION and CONTROL do not consume numbers. In the Go implementation, `Conn.Send` assigns them automatically (any value set by the caller is overwritten).
- The receiver (helper) treats anything other than the previous number + 1 (a gap, reordering, duplicate, or 0) as invalid and disconnects. The stream is reliable and ordered, so this never happens with a correct implementation.
- Purpose: to allow each stage to verify that input order is preserved from the client to the helper. There is a separate sequence number between the client and the gateway, which the gateway checks (docs/ARCHITECTURE.md). The IPC numbers are assigned independently of it (the IPC numbering continues even if the client connection changes).
- If the helper logs the numbers, they can be used to investigate dropped or reordered input (the mock displays `#number`).

## 6. Stuck-input prevention (release_all)

- The gateway sends CONTROL `release_all` when the client peer disconnects or has not answered for a few seconds, when the input channel closes, or when release_all arrives from the client (omitted if no input has been sent since the previous release_all).
- On receiving `release_all`, the helper releases all keys and buttons it injected that have not been released. The helper tracks the pressed state itself (it does not rely on the gateway's state).
- **The helper also releases everything on its own when the IPC connection is lost, without waiting for release_all** (to handle an abnormal termination of the gateway).
- The mock helper displays the released keys and buttons and returns `RELEASE_ALL keys=[...] buttons=[...]` via `input_echo`.

## 7. Differences from v0

| Item | v0 | v1 |
|---|---|---|
| HELLO version | 0 | 1 (disconnected from v0 during the handshake) |
| 0x03 | POINTER (13 bytes: x, y, buttons, wheel_x, wheel_y) | MOTION (8 bytes: x, y only) |
| Buttons | POINTER's buttons | BUTTON (0x07, with sequence number and coordinates) |
| Wheel | POINTER's wheel_x / wheel_y | WHEEL (0x08, with sequence number and coordinates; 0, 0 is invalid) |
| KEY | flags, mods, len, code | seq (8 bytes) prepended |
| TEXT | UTF-8 only, up to 4096 bytes | seq (8 bytes) prepended, up to 1024 bytes |
| CONTROL | keyframe_request / set_video / video_info / input_echo | release_all (gateway → helper) added |
| Sequence number check | None | Receiver disconnects on gaps or reordering (Section 5) |
| On IPC disconnect | Unspecified | Helper releases everything on its own (Section 6) |

Reason for the change (docs/ARCHITECTURE.md): in v0, key and text were on separate DataChannels, so their order could be swapped (this actually happened during early testing). Also, button presses and releases were carried on the pointer channel without retransmission, so a lost release left the button stuck down. v1 separates movement that may be lost (MOTION) from input that must not be lost and whose order matters (BUTTON, WHEEL, KEY, TEXT), and gives the latter sequence numbers.

## 8. Compatibility

- The protocol is strict: any unknown field, type, or flag is grounds for disconnection.
- When making an incompatible change, raise `version`. Differing versions cause disconnection during the handshake.
- Merely adding a capability is compatible (unknown capabilities are ignored).
- CURSOR_SHAPE, CURSOR_STATE, and `cursor_mode` are sent only by helpers that declare `cursor_metadata`. They are not used when combining a gateway with a helper that does not declare it. An older gateway disconnects on them as unknown types, so a helper should not assume it can declare the capability regardless of the gateway's version (use the gateway and helper from the same release)

## 9. Additions of 2026-12-19

These are part of protocol v1 (compatible additions: each is used only with a helper that declares its capability;
use the gateway and the helper from the same release, as in section 8).

### 9.1 Clipboard sharing: CLIP_CONTROL (0x0B) and CLIP_DATA (0x0C), capability `clipboard`

Design: [CLIPBOARD.md](CLIPBOARD.md). Both types go in both directions; the gateway sends them only to a helper that
declares `clipboard` and accepts them only from such a helper.

Capability `clipboard_files` (added 2026-12-20): the helper also exchanges files. A helper that declares `clipboard`
without it shares text and images only; the gateway then leaves `file` out of both lists of the policy it sends to
the helper (clip_policy) and to the client, so file transfers are never offered (the Windows helper, for now). The
configured policy is unchanged.

**CLIP_CONTROL** is JSON (strict as in section 4, at most 60 KiB). `type` selects the kind; a field that does not belong
to the kind makes the message invalid.

| type | Direction | Fields | Description |
|---|---|---|---|
| `clip_policy` | gateway → helper | `policy` (required) | The effective policy: the server settings intersected with the connected device's restriction. Sent when the helper connects, after `capture_start`, when the settings change and when the device's restriction changes |
| `clip_offer` | sender → receiver | `id`, `kind`, `items` (required) | A transfer: client → host (the gateway passes on the client's offer) or host → client (the helper answers a `clip_fetch` with the same `id`) |
| `clip_accept` | receiver → sender | `id` | The receiver takes the offer; chunks may follow |
| `clip_reject` | receiver → sender | `id`, `reason` | `disabled`, `too_large`, `busy`, `locked`, `no_space`, `invalid`, `empty`, `secret` |
| `clip_end` | sender → receiver | `id` | All chunks were sent |
| `clip_done` | receiver → sender | `id`, `names` (optional) | Checked and committed. `names`: for files from the client, the names as saved on the host (at most 100) |
| `clip_abort` | either | `id`, `reason` | `canceled`, `timeout`, `too_large`, `locked`, `disconnected`, `error` |
| `clip_available` | helper → gateway | `kind`, `items`, `secret` (all optional) | The host clipboard changed. Without `kind` (and without `items`): nothing that can be shared. `secret: true`: the content was marked secret and is not shared. No content |
| `clip_fetch` | gateway → helper | `id`, `kind` | Send the current host content of that kind (answered with `clip_offer` or `clip_reject`) |

- `id`: 1 to 2^31−1. `kind`: `text`, `image` (PNG) or `file`
- `items`: a list of `{"size": bytes, "name": "..."}`. Text and images have exactly one item without a name and a size of
  at least 1; files have 1 to 100 items, each with a name (valid UTF-8, 1 to 255 bytes, no control characters; the
  receiving helper still sanitizes it) and a size of 0 or more
- `policy`: `to_host`, `to_client` (lists of kinds without duplicates; empty = off; both required), `max_text`
  (1 B–16 MiB), `max_image` (1 B–256 MiB), `max_file` (1 B–4 GiB), `max_files` (1–100), `max_total` (1 B–16 GiB),
  `rate` (256 KiB/s–100 MiB/s)

**CLIP_DATA** is binary: `id` (uint32 BE), item index (uint16 BE, below 100), offset within the item (uint64 BE), then
1 to 16384 bytes of data. The same layout is used for binary messages on the client's DataChannel `clipboard`.

Rules the gateway enforces (and the helper checks again):

- One transfer per direction; a second offer or fetch in the same direction is rejected with `busy`, an `id` already in
  use in the other direction with `invalid`
- An offer from the client is checked against the effective policy (kind allowed, sizes, number of files, total) and
  rejected by the gateway itself (`disabled`, `too_large`) when it fails. An offer from the helper must answer the
  client's pending `clip_fetch` (same `id` and `kind`) and fit the client's limits; otherwise both sides get `clip_reject`
- Chunks only after `clip_accept`, item by item, each from offset 0 without gaps or overlaps, never past the announced
  size (empty files have no chunks); `clip_end` only when every byte was sent. A violation aborts the transfer towards
  both sides (`error`, or `too_large` for data past the size)
- No progress for 30 s: `clip_abort` `timeout` to both sides. When the client disconnects, running transfers are aborted
  towards the helper with `disconnected`. If more than 4 MiB would be buffered towards the client, the transfer is aborted
  (`error`)
- Client → host chunks are paced by the gateway to the policy's `rate`; the helper paces host → client chunks itself
- Nothing about transfers is logged. The audit log records, per connection, only the counts of completed transfers
  (`clip_done`) per direction and kind (`"clipboard"` in `client_disconnected`)

Examples:

```json
{"type":"clip_policy","policy":{"to_host":["text","image","file"],"to_client":["text"],"max_text":1048576,"max_image":33554432,"max_file":268435456,"max_files":20,"max_total":1073741824,"rate":8388608}}
{"type":"clip_offer","id":7,"kind":"file","items":[{"size":1200,"name":"a.txt"},{"size":0,"name":"empty.txt"}]}
{"type":"clip_fetch","id":8,"kind":"image"}
{"type":"clip_available","kind":"text","items":[{"size":12}]}
{"type":"clip_available","secret":true}
{"type":"clip_abort","id":7,"reason":"timeout"}
```

### 9.2 Secure input: capabilities `secure_input` and `input_counts`

Design: [SECURE-INPUT.md](SECURE-INPUT.md). New CONTROL kinds (the other fields of section 4.8 must be absent):

| type | Direction | Fields | Description |
|---|---|---|---|
| `input_scene` | helper → gateway | `scene` (required): `normal`, `locked`, `password`, `unknown` | `secure_input`. Sent when capturing starts and on every change. The gateway passes `{"type":"input_scene","scene":...}` to the client, sends the last one again when the control channel opens, and forgets it when the helper disconnects or capturing stops. Never logged |
| `secure_input_refused` | helper → gateway | none | `secure_input`. Text that cannot be typed on the host layout was refused (no content, no count). Passed to the client as `{"type":"secure_input_refused"}`; never logged. With two helpers (Windows), passed on from the helper that takes the input as well as from the one whose video is shown (while an elevated window is in front, the secure helper takes the input but the video stays the user helper's; 2026-12-22) |
| `host_layout` | gateway → helper | `layout` (required): `us`, `jp` | `secure_input`. The host keyboard layout in use (the `host-layout` setting, or the layout the helper found). Sent when the helper connects, after `capture_start` and when the setting changes |
| `input_counts_request` | gateway → helper | none | `input_counts`. Asks for the counts since the previous request |
| `input_counts` | helper → gateway | `counts` (required): `keys`, `text_ibus`, `text_ibus_chars`, `text_clipboard`, `text_clipboard_chars`, `secure_input_sends` | `input_counts`. The reply, in the order of the requests |
| `key_source` | gateway → helper | `source` (required): `direct`, `keyfield` | `input_counts`. Where the following KEY messages come from: `direct` for keys pressed on the client's keyboard, `keyfield` for keys generated from the key-input field. Sent only when the source changes, on the same ordered stream just before the KEY. Both sides start at `direct` on each connection and after each `capture_start`. The helper never counts `keyfield` keys |

With a helper that declares `input_counts`, the gateway does not count keys or committed text itself and does not write
its per-input debug line for them. It sends `input_counts_request` when a client connects (the reply is discarded, so
that the counts start at zero; not when the connection replaces another one) and when the client disconnects; it then
waits up to 500 ms for the reply and adds it to the `"input"` object of `client_disconnected`. Without a reply in time
the record has no helper counts and `"helper_counts": "missing"`. Helpers without the capability (the mock) keep the
gateway's own counting.

### 9.3 Screen sharing closed on the host: capability `capture_recreate`

| type | Direction | Fields | Description |
|---|---|---|---|
| `capture_closed` | helper → gateway | `reason` (required): `external`, `repeated` | The screen sharing session was closed from outside (for example the stop button in GNOME's top bar, or the button of the Windows sign; also when that sign cannot be shown); the helper keeps running. `external`: the next `capture_start` creates a new session. `repeated`: it was closed repeatedly and the helper refuses `capture_start` for a while |

The gateway passes `{"type":"capture_closed","reason":...}` to the client and logs the reason only. **Sharing then stays
stopped until someone presses "Reconnect" on a client** (a connection to `/ws?resume=1`); where in doubt, nothing is shown:

| What happens | Sharing | Why |
|---|---|---|
| The client's page stays open | Stays stopped | Someone at the host stopped it |
| The helper starts again or reconnects | Stays stopped | Nobody asked for it |
| The gateway starts again | Stays stopped | The state is kept in `sharing-stopped` next to the audit log. If the gateway cannot tell, it takes sharing as stopped |
| The page connects again by itself, or is reloaded | Stays stopped | Not a decision to share again. The gateway sends `capture_closed` when the control channel opens, so the page says why |
| Another device or browser connects | Stays stopped | Its user may not know that sharing was stopped; the page says so |
| "Reconnect" is pressed, on any client | Starts again | An explicit request. It counts only in a login session that has been told that sharing was stopped (the gateway says so again otherwise). After the third stop within 5 minutes the gateway reports `repeated` and does not start sharing for 5 minutes, whatever reason the helper gave; the helper may refuse too and report `capture_closed` again |

Locking the screen also closes the session, and is treated the same. GNOME closes the session first and reports the lock only
when the lock screen has slid in, so the helper cannot tell a lock from the stop button for certain, and sharing does not start
again by itself after unlocking. The Linux helper reads the lock state for 3 seconds after `capture_closed`; if the screen is
locked by then, it sends `input_scene` `locked`, and the client's notice names the lock as the cause.

The gateway answers `capture_closed` with `capture_stop`, because a `capture_start` may have been on its way; a helper that is
not capturing ignores it. If the connection ends before the helper could send `capture_closed`, the helper answers the next
`capture_start` with it instead of starting.

While sharing is stopped the gateway sends no `capture_start` and passes no video on, whatever the helper sends. The audit
log records `sharing_stopped` (`reason`) and `sharing_resumed` (`session`, `conn`, `remote`). `/ws?resume=1` also asks the
helper again when no picture has come since capturing was asked for (its start may have failed).

The client covers the picture as soon as it is no longer live (sharing stopped, the helper gone, the connection ended)
and shows it again with the first new frame. In its place it says why: stopped on the host, the helper is not connected,
the host is locked, or not connected to the gateway. When the helper tells the reason (`no_picture`, section 9.4), it also
says whether the display is off, screen recording is not allowed or capturing failed; otherwise these three share one text.

### 9.4 Windows and macOS: platform `windows`, text method `keyevent`, capability `secure_desktop`

- HELLO `platform` may be `windows`
- `set_text_method` / `text_method` may use the method `keyevent`: committed text sent as Unicode key events (macOS
  `CGEventKeyboardSetUnicodeString`, Windows `SendInput` with `KEYEVENTF_UNICODE`; no clipboard). `methods` may then
  have up to 3 entries. It is not a value of the gateway's `client-text-method` setting
- CONTROL `desktop` (helper → gateway, capability `secure_desktop`, field `active`: boolean, required): whether the
  helper's desktop (Windows: the Winlogon secure desktop with the lock screen and UAC prompts) is the input desktop
  ([HELPER-WINDOWS.md](HELPER-WINDOWS.md) section 1). The Windows gateway service sends video and input to the
  secure helper while it is true (decisions D22 and D23, HELPER-WINDOWS.md section 5); it is not passed to the client
- CONTROL `elevated_front` (helper → gateway, capability `secure_desktop`, field `active`: boolean, required; added
  2026-12-21, decision D25): the secure helper sees a window of an elevated program (integrity level above medium) in
  front of the normal desktop, or under the mouse cursor (a click goes there; the state does not change while a mouse
  button or a modifier key is held). The gateway then sends input to the secure helper (which UIPI does not stop), keeps the
  user helper's video, and holds back the user helper's `input_blocked`. Sent on changes while the gateway is
  connected; "not elevated" is assumed at the start. It never names the window or the program; it is neither logged
  nor passed to the client
- CONTROL `input_blocked` (helper → gateway, no capability, field `active`: boolean, required; added 2026-12-20): the
  host currently drops the helper's injected input. Windows: a window of a process with a higher integrity level than
  the user helper (a program running as administrator) is in the foreground, and UIPI then drops all injected mouse
  and keyboard input, wherever it is aimed ([HELPER-WINDOWS.md](HELPER-WINDOWS.md) section 4, D9). Sent only on
  changes during screen sharing; "not blocked" is assumed when sharing starts. It never names the window or the
  program. The gateway logs each change (`blocked=true|false`), keeps the state until capturing stops or the helper
  disconnects, relays `{"type":"input_blocked","active":…}` to the client and replays `true` when the control channel
  opens; the client shows a notice for as long as it lasts
- CONTROL `no_picture` (helper → gateway, all hosts, field `reason`: required; added 2026-12-28): why there is no picture
  although screen sharing was asked for. `permission`: the system does not allow screen recording (macOS). `display_off`:
  the display is off (Linux, macOS). `failed`: capturing or encoding failed. The helper sends it only when it knows the reason,
  and only to a gateway that declares the capability `no_picture` in its HELLO (an older gateway closes the connection on
  an unknown CONTROL). Error texts stay in the helper's log. The gateway relays
  `{"type":"no_picture","reason":…}` to the client and replays it when the control channel opens. The next video frame
  ends it (`reason` is then empty). It survives the helper connecting again, because the helper closes the connection after
  a failure
- CONTROL `no_lock` (helper → gateway, field `reason`: required; added 2026-12-31): with `lock-after-use`, the desktop will not be locked after
  this use, or was not after the last one. `seated`: it is the desktop in front of the machine. `unclear`: the helper cannot tell
  which desktop would be locked. `failed`: the last try to lock failed. Sent after sharing has started, and only to a gateway that
  declares the capability `no_lock` in its HELLO. The gateway relays `{"type":"no_lock","reason":…}` to the client, replays it when the
  control channel opens, and forgets it when capturing stops or the helper disconnects. The client shows a notice

### 9.5 Sound of the host: AUDIO_FRAME (0x0D), capability `sound`

Added 2026-12-27. What it does: [ARCHITECTURE.md](ARCHITECTURE.md#sound).

- CONTROL `set_sound` (gateway → helper, field `active`: boolean, required): a device wants the host's sound, or no longer does. Sent
  only to a helper that declares `sound`. The helper records nothing before `active` is `true`. Every period of screen
  sharing starts without sound; the gateway asks again if the device still wants it
- CONTROL `sound_state` (helper → gateway, field `active`: boolean, required): whether the helper sends sound now. It answers
  `set_sound`, and is also sent when recording ends by itself. The gateway relays it to the client
- AUDIO_FRAME (helper → gateway): time in microseconds (uint64 BE, the host's monotonic clock; not the clock of the video's frames), then one
  Opus packet (48 kHz, stereo, 20 ms). The gateway passes the packet on unchanged. It drops frames that no device asked for
  and then sends `set_sound` with `active` = `false` again, at most once a second. It ignores frames from a helper that did not declare `sound`

### 9.6 Size of the host's screen: CONTROL `set_screen`, capability `fit_screen`

Added 2026-12-28. What it does: [ARCHITECTURE.md](ARCHITECTURE.md#the-size-of-the-screen).

- A helper declares `fit_screen` if it shares a virtual monitor whose size it can choose. helper-linux looks at the monitors each time the gateway connects
- `set_screen` (gateway → helper, fields `width` and `height`): the size for the client. Each side is even and from 320 to 3840, with at most 3840 × 2160 pixels in
  all. Without both fields (0 × 0), the usual size (`virtual-size`). Every connection of the gateway starts with the usual size
- The gateway sends it before `capture_start` if the size is another one than the helper has. While the screen is shared, it sends `set_screen` alone to change
  from one chosen size to another; between the usual size and a chosen one, it sends `capture_stop`, `set_screen` and `capture_start`. The helper reports the
  new size of the video with `video_info`
- The client asks with `/ws?screen=WIDTHxHEIGHT` (anything invalid is the usual size), and on the control channel with
  `{"type":"set_screen","width":…,"height":…}`. The `helper` message to the client has `fit_screen` (boolean). Only the current connection is listened to

### 9.7 Focus of the host's text fields: capability `text_field`

Added 2026-12-28, for the client's own keyboard that comes and goes by itself ([SETTINGS.md](SETTINGS.md#8-client), "Open by itself").

- CONTROL `watch_field` (gateway → helper, field `active`: boolean, required): a device wants to know when a text field has the focus, or no
  longer does. Sent only to a helper that declares `text_field`, and never with `helper-trust = low`. The helper says nothing before
  `active` is `true`. Every period of screen sharing starts without; the gateway asks again if the device still wants it
- CONTROL `text_field` (helper → gateway, field `active`: boolean, required): whether a text field has the focus: at once if one has, and at every
  change. It says nothing about the field or its application, and neither side logs it. The gateway relays it to the client that
  asked (`{"type":"text_field","active":…}`) and drops it otherwise. On Linux it is known from IBus, so only while the
  committed-text input method is IBus

### 9.8 Still planned (design only)

| Item | Design document | Summary |
|---|---|---|
| Named pipes on Windows | [HELPER-WINDOWS.md](HELPER-WINDOWS.md) section 2 | The transport of section 1 on Windows, with the peer checked through the pipe's process token instead of the UID |
| Socket path on macOS | [HELPER-MACOS.md](HELPER-MACOS.md) section 2 | The per-user temporary directory instead of `XDG_RUNTIME_DIR` |
