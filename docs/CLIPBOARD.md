# Clipboard sharing (design)

[日本語版](CLIPBOARD.ja.md)

**Status: decided by the owner (2026-12-19, decisions D11–D15 in [PLATFORMS.md](PLATFORMS.md)); implemented on
Linux and macOS. On Windows, text and images are shared; files are planned (the helper does not declare
`clipboard_files`, so the client offers no file transfers there).** Text, images and files are exchanged between the client's clipboard and the host's clipboard in both
directions, with the same mechanism on Linux, macOS and Windows.

## 1. What is exchanged

| Kind | Client → host | Host → client |
|---|---|---|
| Text | `text/plain` (UTF-8) | `text/plain` (UTF-8) |
| Image | PNG (other image types from the browser are converted to PNG by the client) | PNG (the helper converts the host's image type to PNG) |
| Files | Regular files (one or more) | Regular files (one or more), delivered as browser downloads |

Not exchanged: HTML and rich text (they could carry scripts and remote references into the other side), directories
(first version), symbolic links, special files.

Both directions are **on by default**. The server settings can turn off each direction and kind; a device can only
restrict further (section 6).

## 2. Transport

### DataChannel `clipboard`

A new DataChannel `clipboard`, reliable and ordered, separate from `input` and `control`, so that a large transfer does
not delay input. The client creates it. JSON messages are text messages; chunks are binary messages.

A transfer has a sender and a receiver. Client → host: the client is the sender and the helper the receiver. Host →
client: the client asks with `clip_fetch`, then the helper is the sender.

| Message | From | Content |
|---|---|---|
| `clip_policy` | gateway → client, gateway → helper | What is allowed and the limits (section 3): `to_host`, `to_client` (lists of kinds), `max_text`, `max_image`, `max_file`, `max_files`, `max_total`, `rate` (bytes/s). Sent when the channel opens and whenever it changes. To the helper it is the effective policy (server settings ∩ device restriction) |
| `clip_restrict` | client → gateway | The device's own restriction: `to_host`, `to_client` (lists of kinds). The gateway takes the intersection with the server settings; kinds the server disabled stay disabled |
| `clip_offer` | sender | `id` (1–2^31−1, chosen by the sender of the offer; for host → client the `id` of the `clip_fetch`), `kind` (`text` / `image` / `file`), `items`: per item `size` (bytes) and, for files, `name` |
| `clip_accept` / `clip_reject` | receiver | `id`; for a rejection `reason`: `disabled`, `too_large`, `busy`, `locked`, `no_space`, `invalid`, `empty`, `secret` |
| chunk (binary) | sender | 4 bytes `id`, 2 bytes item index, 8 bytes offset (big-endian), then up to 16 KiB of data. Items are sent in order, each from offset 0 without gaps |
| `clip_end` | sender | `id`: all chunks were sent |
| `clip_done` | receiver | `id`: the content was checked and committed (put on the clipboard, files saved). For files: `names`, the names as saved on the host (for the notification only) |
| `clip_abort` | either | `id`, `reason` (`canceled`, `timeout`, `too_large`, `locked`, `disconnected`, `error`) |
| `clip_available` | helper → client | The host clipboard changed: `kind` (`text` / `image` / `file`, or empty when there is nothing that can be shared), `items` (sizes, file names), `secret` (true when the content was marked secret by the application and is not shared), `manual` (added by the gateway with `helper-trust = low`: do not copy without a tap). No content. The gateway passes on at most one in 250 ms, the newest |
| `clip_fetch` | client → helper | `id`, `kind`: send the current host content of that kind |

- No content is sent inline: every kind goes through chunks
- One transfer at a time per direction; a new offer while one is running is rejected with `busy`
- The gateway checks every message against the effective policy before passing it on (kinds, sizes, number of items,
  the total, ids, chunk order, the rate), and the helper checks again (defence in depth)
- **Rate and amount in flight**: the sender keeps at most 256 KiB buffered on the DataChannel
  (`bufferedAmountLowThreshold`). Chunks are paced to the configured rate (default 8 MiB/s), client → host by the
  gateway and host → client by the helper, so that video (RTP) and the input channels keep their share of the connection
- **Interruptions**: a transfer is aborted on disconnect, on `clip_abort`, when no chunk arrives for 30 s, when the size
  is exceeded, or when the screen locks. Nothing partial reaches a clipboard: the receiver commits only after
  `clip_done` and a size check. A partly written file is deleted

### IPC (gateway ↔ helper)

Two new message types, used only with helpers that declare the `clipboard` capability (already reserved in IPC v1):

| type | Name | Direction | payload |
|---|---|---|---|
| 0x0B | CLIP_CONTROL | both | JSON: the `clip_*` messages above except `clip_restrict` (the gateway sends the effective `clip_policy`) |
| 0x0C | CLIP_DATA | both | Binary, the same layout as a chunk: `id`, item index, offset, data (up to 16 KiB) |

The gateway passes chunks through one to one. The helper enforces the policy it received in addition to the gateway;
the gateway enforces the server settings regardless of what the client asks for. See [IPC.md](IPC.md) section 9.

## 3. Limits (defaults, configurable in the server settings)

| Setting | Default | Range |
|---|---|---|
| `clipboard-to-host` | `text,image,file` | any subset, or `none` (off) |
| `clipboard-to-client` | `text,image,file` | any subset, or `none` (off) |
| `clipboard-max-text` | 1 MiB | 1 KiB – 16 MiB |
| `clipboard-max-image` | 32 MiB | 64 KiB – 256 MiB |
| `clipboard-max-file` | 256 MiB per file | 1 MiB – 4 GiB |
| `clipboard-max-files` | 20 files per transfer | 1 – 100 |
| `clipboard-max-total` | 1 GiB per transfer (all files together) | 1 MiB – 16 GiB |
| `clipboard-rate` | 8 MiB/s | 256 KiB/s – 100 MiB/s |

Before receiving files the helper checks the free space of the destination (keeping at least 1 GiB free).

## 4. Client (browser)

### Client → host

- **Chrome and other desktop browsers**: while the video (the input sink) has focus, `Ctrl+V` / `⌘V` fires a `paste`
  event; the client takes text, images and files from `clipboardData`, sends them, and then sends the paste key to the
  host so that the host application pastes the new content
  - The paste key is `Ctrl+V` (`⌘V` on a macOS host). `Ctrl+Shift+V` on the device sends `Ctrl+Shift+V` instead, the
    paste key of Linux terminals: there `Ctrl+V` is not a paste but a control character (zsh then waits for the next
    character, and a later bracketed paste shows `^[[200~` … `~`)
- **Files** also by drag and drop onto the video and with a file picker button in the HUD
- **Safari on iPhone and iPad**: the HUD button "Send clipboard to host" reads `navigator.clipboard.read()` inside the tap
  (Safari shows its "Paste" confirmation); the Files picker button sends files
- **"Paste into terminal"** (HUD): reads the device clipboard like "Send clipboard to host", sends the text and then
  `Ctrl+Shift+V` (`⌘V` on a macOS host). For devices that have no `Ctrl+Shift+V`, such as the iPhone, whose Paste menu
  is followed by `Ctrl+V`
- **While the browser asks** whether the page may read the clipboard, the page says what to press ("Press "Paste" in the
  bubble"), away from the button and the bubble. Safari stops the page while its bubble is open, so there the hint comes
  when the button is touched and the read starts when the finger is lifted. In other browsers it comes when the read
  takes longer than 0.3 seconds, and never once reading is allowed for the site
- **If the clipboard could not be read** (the bubble also closes when something else is touched), a message with
  "Try again" is shown; if it fails again, it tells another way to paste: on touch devices a box
  where the browser's own "Paste" menu works (text, pictures and files; nothing is asked there), with a mouse the paste key. When Chrome blocks reading for the site, it
  tells where to allow it

### Host → client

- When the host clipboard changes, the helper sends `clip_available` (no content)
- **Chrome and other desktop browsers**: while the page has focus, the client fetches text and images and writes them with
  `navigator.clipboard.write()`. If the page is not focused, it waits until focus returns (only the newest content)
- **Safari**: the HUD shows "Host clipboard: text / image" and the button "Copy to this device". The tap calls
  `navigator.clipboard.write([new ClipboardItem({type: fetchPromise})])` so that the content can be fetched after the
  tap without losing the user activation
- **Files** cannot be put on the device's clipboard by a web page. They are offered in the HUD ("Host clipboard:
  files (3)" → "Download"), and saved as browser downloads after the tap (no automatic downloads)
- So there is no permanent "from the host" button: a notification or the button in the HUD bar appears **when something
  is copied on the host**. In Chrome, text and images are written to this device's clipboard automatically and only the
  notification appears
- With `helper-trust = low` ([CONFIGURATION.md](CONFIGURATION.md)) every browser works like Safari here: nothing is copied without a tap

### The Transfer tab

The clipboard row is the Transfer tab of the HUD panel; the "Clipboard" button in the HUD bar opens it (the tab and the
button are shown while clipboard sharing is on). Besides the two "send to host" buttons and the per-device
switches ("To host", "To this device"; section 6), it has a state line that says what happens with copies made on the
host, followed by what is waiting:

| State line | Meaning |
|---|---|
| "From the host: copied here automatically (text, images); files with the button in the HUD bar" | Chrome and other Chromium browsers: text and images go to this device's clipboard by themselves (while the page has focus); files need the "Download" button |
| "From the host: when the host copies (text, images, files), a button appears in the HUD bar" | Safari (iPhone, iPad) and Firefox: tap "Copy to this device" or "Download" in the HUD bar |
| "From the host: turned off on this device ("To this device" below)" | "To this device" is unchecked for every kind on this device |
| "From the host: turned off on the server" | The server settings allow nothing from the host to the client |
| "From the host: paused while the host is locked" / "paused (the host may be locked or asking for a password)" | Nothing is exchanged while the host is locked, or while that cannot be told (on Windows: while it cannot be told whether a password field has the focus) |
| "Waiting: none" / "Waiting: text" / "Waiting: files (2)" / "Waiting: not shared (marked as secret)" | What the host offered and this device has not copied or downloaded yet. Only the kind and the number of files: never contents, names or sizes |

The list of kinds follows the server settings and this device's switches. The tab fits on the screen without scrolling
on phones held either way, folding phones and small windows (checked by `scripts/selftest-chrome.sh`).

### Notification

Every exchange is shown on the screen, in both directions: what kind and, for files, the names, e.g.
"Sent to host: image (PNG)", "Copied from host: text", "Downloaded from host: report.pdf, data.csv".
With `helper-trust = low` the names are left out: the notice says only how many files there were.
Names and sizes are shown only on the screen; they are never logged.

## 5. Host (helpers)

Status: the Linux and macOS columns are implemented. On Windows, text (`CF_UNICODETEXT`) and images (the registered `PNG`
format only; `CF_DIBV5` conversion is not done yet) are implemented, with the markers, the secret detection and the
lock rule (nothing is exchanged while the input desktop is not the user's desktop, or that cannot be told); files
(`CF_HDROP`) are planned. The transfer logic is shared by the Linux and Windows helpers (`ipc/clipshare`); the macOS
helper has the same logic in Swift (`Y2Core/ClipShare.swift`, `SafeFiles.swift`).

| | Linux (Mutter) | macOS | Windows |
|---|---|---|---|
| API | RemoteDesktop session clipboard: `EnableClipboard`, `SelectionOwnerChanged`, `SelectionRead`, `SetSelection`, `SelectionTransfer` / `SelectionWrite` (already used for the committed-text `clipboard` method) | `NSPasteboard.general`, polled through `changeCount` (no change notification) | `AddClipboardFormatListener` (`WM_CLIPBOARDUPDATE`), `GetClipboardData`/`SetClipboardData` |
| Text | `text/plain;charset=utf-8` | `public.utf8-plain-text` | `CF_UNICODETEXT` |
| Image | `image/png` | `public.png` (TIFF converted to PNG) | registered `PNG` format, or `CF_DIBV5` converted to PNG |
| Files (host → client) | `text/uri-list` / `x-special/gnome-copied-files` (`file://` URIs) | `public.file-url` | `CF_HDROP` |
| Files (client → host) | Saved, then offered as `x-special/gnome-copied-files` and `text/uri-list` so that paste in Files copies them | Saved, then written as file URLs | Saved, then offered as `CF_HDROP` |
| Content marked secret by the source (password managers) | `x-kde-passwordManagerHint` = `secret` | `org.nspasteboard.ConcealedType` / `TransientType` | `ExcludeClipboardContentFromMonitorProcessing`, `CanIncludeInClipboardHistory` = 0 |
| Lock screen | session locked (`org.gnome.ScreenSaver`) | screen locked (`CGSessionCopyCurrentDictionary`) | secure desktop active or session locked |

- Content marked secret by the source is **never sent** to the client (only "Host clipboard not shared: marked as
  secret by the application" is shown)
- On Windows, content written by the helper is marked `CanIncludeInClipboardHistory` = 0 and
  `CanUploadToCloudClipboard` = 0, so that it does not go to clipboard history or other devices. On Linux it carries
  `x-kde-passwordManagerHint` = `secret`, which clipboard history programs that know the mark skip
- An image may have at most 100 million pixels, whatever its size in bytes: the program it is pasted into decodes it
- **While the host is locked** (including Windows' secure desktop) nothing is exchanged: offers are rejected with
  `locked`, changes are not announced, transfers in progress are aborted
- The helper's own writes are not announced back to the client as a change

On macOS:

- The pasteboard is looked at 4 times a second, only while the screen is shared and only in the normal input scene (not
  while the screen is locked or a password field has the focus). The types are read first; the content is read only if
  the policy allows its kind and it is not marked secret. Content that changed while it was read is dropped
- Content copied on another device and passed on by Universal Clipboard (`com.apple.is-remote-clipboard`) is not
  shared: it is not a copy made on the Mac, and reading it would fetch it from that device
- Content from the client is written for this Mac only (`currentHostOnly`: Universal Clipboard does not pass it on) and
  with `org.nspasteboard.AutoGeneratedType`, so that clipboard managers do not keep it in their history
- The announcement of a copied file gives its name and size; it is opened when the client fetches it
- macOS can ask the user whether the helper may read the clipboard or a folder (Downloads, Documents, Desktop). The
  clipboard work runs apart from the input, so the question can also be answered through y2-remote. The helper logs
  how macOS treats its access (`pasteboard_access`), never the content. On macOS 27.3, with the permission to control
  the Mac (HELPER-MACOS.md section 5) granted, it reported `allow` and nothing was asked, neither for the clipboard nor
  for the Downloads folder (checked 2026-12-24; other versions are not checked)

## 6. Security

### Contents never stored or logged

- Contents, sizes, lengths, file names and types per transfer are not written to logs, the audit log or temporary files.
  The audit log records, per connection, only counts per direction and kind:
  `"clipboard": {"to_host": {"text": 2, "image": 0, "file": 1}, "to_client": {"text": 3, "image": 1, "file": 0}}`
- Text and images stay in memory. Files received from the client are written directly into the destination folder
  (below); files sent to the client are streamed from their place

### Files from the client to the host

- Saved in a dedicated folder readable and writable only by the user (0700): Linux `~/Downloads/y2-remote`
  (always this path, also if the desktop's download folder has another name), macOS `~/Downloads/y2-remote`, Windows `%USERPROFILE%\Downloads\y2-remote` (DACL: the user,
  SYSTEM, Administrators). With the helper's systemd sandbox drop-in, this folder is added to `ReadWritePaths`
- File names: on macOS normalized to Unicode NFC (Linux and Windows keep the form they receive); path separators (`/`,
  `\`), `..`, control characters and characters invalid on the host are removed or replaced; a leading `.` becomes `_` (no hidden files); trailing dots and spaces and Windows reserved names
  (`CON`, `NUL`, `COM1`, …) are changed; at most 200 bytes; an empty result becomes `file`
- Never overwrite: if the name exists, `name (2).ext`, `name (3).ext`, …; created with `O_CREAT|O_EXCL|O_NOFOLLOW`
  (Windows: `CREATE_NEW`) as a temporary name in the same folder, written, synced and renamed without replacing
  (`renameat2(RENAME_NOREPLACE)` on Linux, `renamex_np(RENAME_EXCL)` on macOS, `MoveFileEx` without replace on Windows)
- No execute permission (mode 0600). macOS: the quarantine attribute is set (`com.apple.quarantine`), so Gatekeeper
  checks the file when opened. Windows: the Mark of the Web is added (`Zone.Identifier` with `ZoneId=3`)
- The shared functions of SR-09 (`ipc/safefile`) are extended for this (exclusive creation in a checked folder,
  no-replace rename); the Swift and Windows helpers follow the same rules

### Files from the host to the client

- Only regular files: opened with `O_NOFOLLOW` (Windows: reparse points refused), type checked on the open
  descriptor, size checked before and while reading (a growing file is cut off and the transfer aborted)
- Directories, symbolic links, special files and files over the limits are left out. The client is told only about the
  files that are offered, not about those left out

### Server settings and device settings

- The server settings (section 3) decide what is allowed. The gateway rejects anything else, whatever the client sends,
  and passes the policy to the helper, which checks it again
- A device can turn off directions or kinds for itself (stored per device like the other device settings). It cannot
  enable what the server disabled: the client shows such items with "(disabled by the server)"

### Existing clipboard uses

- **Committed text, `clipboard` method**: it writes the text and sends the paste key. If the clipboard held content that
  clipboard sharing put there (y2-remote is still its owner), the helper puts that content back right after the paste,
  so that typing Japanese does not destroy shared content. Content owned by another application is not read for this
  (it is overwritten, as before). These writes are not announced to the client. macOS does not tell when the paste has
  read the text, so the content is not put back there; the default method (`keyevent`) does not use the clipboard
- **Clearing on disconnect (D12)**: when screen sharing stops, the clipboard is cleared **only if y2-remote wrote the
  current content and is still the clipboard owner**, whether it was committed text or content sent with clipboard
  sharing. If something else was copied on the host since, it is left alone
- **Marker**: everything y2-remote puts on the clipboard also offers the MIME type `application/x-y2-remote`
  (macOS: the type `io.github.y2remote.marker`), so that
  tests (and the user) can see whether the current content came from y2-remote without reading it

### Threat model additions

| Threat | Mitigation |
|---|---|
| Malicious content from the host to the device (very large data, crafted images, file names) | Limits; only text, PNG and regular files; no HTML; file names shown as plain text; downloads only after a tap |
| Malicious files from the device to the host (executables, path traversal, overwriting, filling the disk) | Dedicated folder, name sanitizing, no overwrite, no execute bit, quarantine / Mark of the Web, free-space check, limits |
| Unintended leakage of the host clipboard (a password copied on the host) to the device | Content marked secret by the source is never sent; every exchange is announced; host → client can be disabled in the server settings or per device; nothing is exchanged while the host is locked; automatic copying only while the page has focus |
| Unintended leakage of the device clipboard to the host | Client → host happens only on an explicit paste, drop, file choice or button tap; never automatically |
| Content spreading further on the device (e.g. Apple's Universal Clipboard, clipboard managers) | Documented; on Safari the user copies explicitly with the button |
| A compromised gateway reading the host clipboard | As before, a compromised gateway is equivalent to an authenticated user. The helper sends content only after `clip_fetch` while screen sharing is active and never while locked |
| Disk or memory exhaustion | Per-kind limits, one transfer per direction, the 30 s stall timeout, free-space check |
