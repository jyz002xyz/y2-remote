# helper-macos: design of the macOS helper

[日本語版](HELPER-MACOS.ja.md)

**Status: reviewed by the owner (2026-12-19); implementation in progress (not released).** Minimum version: macOS 14 (D1).
Decisions common to macOS and Windows are in [PLATFORMS.md](PLATFORMS.md).
Items marked **(verify)** are assumptions to be checked on a real Mac before or during implementation.

## 1. Components

```
 Browser ── WebRTC ── gateway (Go, LaunchAgent) ── Unix socket (IPC v1) ── Y2RemoteHelper.app (Swift, LaunchAgent)
                                                                              ├ ScreenCaptureKit (screen, per display)
                                                                              ├ VideoToolbox (H.264)
                                                                              └ CGEvent (input), NSPasteboard (clipboard)
```

| Component | Language | Privileges |
|---|---|---|
| gateway | Go (the same code as on Linux; no cgo) | Network only. No TCC permissions |
| helper-macos (`Y2RemoteHelper.app`) | Swift, system frameworks only (no third-party packages) | TCC: Screen & System Audio Recording, and controlling the Mac (its name depends on the macOS version, section 5) |

- The helper is a signed **app bundle** (`LSUIElement`, no Dock icon) because TCC grants permissions to a code-signing
  identity. A bare command-line binary would inherit the permissions of whatever launched it (for example Terminal)
- Both run as the logged-in user, as LaunchAgents in the user's `gui/<uid>` domain (section 7). Nothing runs as root

## 2. IPC

- Same IPC v1 and the same rules as Linux ([IPC.md](IPC.md)): the helper listens, the gateway connects, one gateway at a
  time, strict parsing, the same limits and timeouts
- Socket: `<per-user temporary directory>/y2-remote/helper.sock`. The directory comes from
  `confstr(_CS_DARWIN_USER_TEMP_DIR)` (under `/var/folders/…/T/`, 0700, owned by the user). The gateway (Go, no cgo)
  gets the same path by running `/usr/bin/getconf DARWIN_USER_TEMP_DIR` once at startup. The full path must fit in
  `sun_path` (104 bytes on macOS); otherwise both refuse to start with a clear message. In short:
  `confstr(_CS_DARWIN_USER_TEMP_DIR)/y2-remote/helper.sock` (helper: `SocketPaths.defaultHelperSocket()` in the
  `Y2IPC` module; `-socket PATH` overrides it)
- Directory 0700, socket 0600, no symbolic links, a stale socket is removed only if it is a socket (same as Linux)
- Peer check: `getpeereid()` on the accepted socket; disconnect if the UID differs.
  Optional hardening **(verify)**: also check the peer's code signature from its audit token
  (`SecCodeCreateWithAuditToken` → designated requirement of the gateway). Useful once both are signed with Developer ID
- HELLO: `platform` = `macos`; capabilities `text_input`, `capture_on_demand`, `text_method_select`,
  `cursor_metadata`, `secure_input`, `input_counts`, `capture_recreate`, `clipboard`, `clipboard_files`; `host_layout` = `us` or `jp` (section 5)

## 3. Screen capture and encoding

- **ScreenCaptureKit** (`SCShareableContent` → `SCContentFilter(display:excludingWindows:)` → `SCStream`).
  CGDisplayStream and `CGDisplayCreateImage` are obsolete on current macOS
- Stream configuration: the size of the captured display in pixels scaled to the requested video size (`set_video`),
  `minimumFrameInterval` from the requested fps, pixel format `420v` (NV12) so that frames go to the encoder without
  conversion, `showsCursor = false` in local cursor mode (`true` in embedded mode), `queueDepth` small (3–5)
- **VideoToolbox** `VTCompressionSession`: H.264 Constrained Baseline (`kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel`),
  `RealTime = true`, `AllowFrameReordering = false`, bit rate and keyframe interval like Linux;
  `keyframe_request` → `kVTEncodeFrameOptionKey_ForceKeyFrame`. Hardware encoding is used when available
- Output is AVCC; the helper converts it to Annex-B and puts SPS/PPS in front of every IDR, as IPC requires.
  `pts_us` comes from the sample's presentation time
- While sharing, the helper keeps the display on (`PreventUserIdleDisplaySleep`), and at the start it turns the display
  on if it is off (D21). ScreenCaptureKit does not list a display that is off, and a capture ends when its display goes
  off; if someone turns it off during sharing, the gateway reconnects and it comes on again. With the lid closed and no
  other display there is no picture. Locking the Mac is not held off
- When capturing fails, the helper tells the gateway why (`no_picture`, IPC.md section 9.4): Screen Recording is not
  allowed, the display is off, or something else (the error text stays in the helper's log). The page shows it
- Display choice: the main display by default (like `-monitor primary`); an option selects another display by ID
- **macOS 15 and later (verify):** apps that capture the screen without the system picker are asked again periodically
  ("… is requesting to bypass the system private window picker"). For unattended use this prompt appears on the host's
  screen. Apple offers an entitlement for remote-desktop apps (`com.apple.developer.persistent-content-capture`,
  granted on request). Until it is obtained, the prompt can be approved remotely through y2-remote itself only if
  capture keeps running while the prompt is shown (to verify); otherwise someone at the Mac must approve it

## 4. Cursor

- Shape: `NSCursor.currentSystem` (image and hot spot) polled at the cursor rate; a change is detected by comparing a
  hash of the image. Sent as CURSOR_SHAPE (PNG) with the same IDs and limits as Linux **(verify the API on macOS 14/15)**
- Position: `CGEvent(source: nil)?.location` (global coordinates, points) converted to the captured display's
  normalized coordinates; sent as CURSOR_STATE
- If the shape cannot be read, the helper offers only `embedded` mode (`showsCursor = true`), as Linux does without y2-capture

## 5. Input

- Injected with `CGEvent.post(tap: .cghidEventTap)`; requires the permission to control the Mac. System Settings →
  Privacy & Security lists it as **Accessibility** up to macOS 26, as "Device Control and Data Access" on 27.0 to 27.2
  (according to press reports), and as **System & App Protection Override** from 27.3, where Accessibility is reserved
  for assistive technology ([Apple](https://support.apple.com/en-gb/149699)). Checked on 27.3: granting it asks for the
  password or Touch ID, and input works at once, without starting the helper again
- 27.3 can also limit the permission to chosen apps, each with "Ask First" or "At Any Time". Remote control needs all
  apps ("Bypass System Protections"); whether the per-app form lets posted events through is not checked **(verify)**
- **Coordinates**: normalized (0..1) → the captured display's frame in global coordinates (points):
  `x = frame.minX + nx × frame.width`, `y = frame.minY + ny × frame.height` (CoreGraphics global space, origin at the
  top-left of the main display). The Retina scale factor matters only for capture (pixels), not for input (points)
- **Buttons**: left, right, middle (`otherMouseDown` button 2), back and forward (buttons 3 and 4). Double clicks need
  `kCGMouseEventClickState`: the helper counts clicks itself (same button, within the system double-click interval and a
  few points of the previous click)
- Drags: while a button is held, motion is posted as `leftMouseDragged` etc., not `mouseMoved`
- **Wheel**: `CGEvent(scrollWheelEvent2Source:units: .pixel, …)`; 1 notch (120) = 80 points by
  default (`-wheel-pixels`), so that the content follows the finger (the client sends a notch per 100 video pixels)
- **Keys**: W3C `code` → macOS virtual key code (`kVK_*`) table. Modifier keys are posted as `flagsChanged` and the
  helper keeps the modifier flags on every event. JIS keys: `IntlYen` → `kVK_JIS_Yen`, `IntlRo` → `kVK_JIS_Underscore`,
  `Lang1` → `kVK_JIS_Kana`, `Lang2` → `kVK_JIS_Eisu`. Meta ↔ Command (as the client sends it)
- **Keyboard type and layout**: the character a virtual key code produces depends on the current keyboard layout **and**
  the keyboard type (ANSI, ISO, JIS). The helper reports `host_layout` = `jp` when the keyboard type is JIS
  (`KBGetLayoutType(LMGetKbdType()) == kKeyboardJIS`), otherwise `us`, and sets the same keyboard type
  (`kCGKeyboardEventKeyboardType`) on injected key events so that the result matches the reported layout (checked
  on a MacBook Air with a JIS keyboard, macOS 27.3)
- **Mac JIS keyboards differ from PC JIS keyboards** for `\` only: the shared table `ipc/keychars` (`jp`) follows the PC
  (xkb) layout, where `\` is the Ro key. On a Mac the Ro key types `_` with and without Shift, the Yen key `¥` and `|`,
  and `\` is Option+Yen (checked on macOS 27.3). The helper's keystrokes for password fields and the client's key-input
  field use Option+Yen for `\` on a Mac; the client's own keyboard labels the two keys accordingly
- `release_all`: posts releases for every key and button the helper has pressed, as on Linux

## 6. Committed text (Japanese)

Linux inserts committed text through IBus (an engine that commits the text). Options on macOS:

| Option | How | Pros | Cons |
|---|---|---|---|
| A. Unicode key events | `CGEventKeyboardSetUnicodeString` on a key-down/up pair (up to 20 UTF-16 units per event; longer text is split) | No installation; works in most Cocoa apps | When a Japanese input method is active it may treat the events as keystrokes **(verify)**: the helper then switches the input source to ABC/US with `TISSelectInputSource` while inserting and restores it (like the IBus engine switch). Some apps (terminals, Java, some Electron apps) may handle it differently |
| B. Own input method | An InputMethodKit bundle installed in `~/Library/Input Methods`; the helper hands text to it (XPC) and it calls `insertText` on the client | The same path as real Japanese input; works wherever input methods work | The user must enable it once in System Settings; a second bundle to sign and maintain; switching to it programmatically |
| C. Clipboard and ⌘V | The existing `clipboard` method | Works almost everywhere | Overwrites the clipboard |

Decision (D2): **A with C as the fallback**; B may be evaluated after real-device tests.
IPC's text methods are named after the Linux mechanism (`ibus`, `clipboard`); A gets its own name, `keyevent`, added to
the allowed values of `set_text_method` and `text_method` (the client shows it as "direct input"). Windows uses the same
name for its Unicode `SendInput` method.

Implementation (helper-macos):

- Methods offered: `keyevent` first, `clipboard` selectable (`-text-method auto`, the default); `-text-method keyevent`
  or `clipboard` offers only that one. A request for `ibus` (the gateway's default) keeps the current method
- `keyevent` text is counted in `input_counts` as `text_keyevent` / `text_keyevent_chars` (omitted when zero)
- `clipboard`: the text is written with the pasteboard marker type `io.github.y2remote.marker` (the macOS counterpart
  of `application/x-y2-remote` on Linux) plus `org.nspasteboard.TransientType` and `org.nspasteboard.ConcealedType`, so
  that clipboard managers skip it; the helper clears it only if the pasteboard's change count is still that of its own
  write (D12). The same marker is used for clipboard sharing (CLIPBOARD.md)
- The input source switch with `TISSelectInputSource` described for A is not implemented yet; it is added if the
  real-device test shows that a Japanese input method intercepts the events

### Secure input ([SECURE-INPUT.md](SECURE-INPUT.md))

- Password fields turn on Secure Event Input; the helper checks `IsSecureEventInputEnabled()` at every injection
  (scene `password`). While the screen is locked (`CGSessionCopyCurrentDictionary` → `CGSSessionScreenIsLocked`) the scene
  is `locked`; with D5 the first version refuses input there instead of typing into the login window
- In the `password` scene committed text is typed as key codes for the host's layout (JIS/US, the shared table
  `ipc/keychars` mapped to `kVK_*`), never as Unicode string events and never through the clipboard; untypable
  characters are refused with `secure_input_refused`. Counting and logging follow SECURE-INPUT.md (no content, no
  counts of characters or keys)

## 7. Starting: LaunchAgents, files

- `~/Library/LaunchAgents/io.github.y2remote.gateway.plist` and `…helper.plist`, loaded with
  `launchctl bootstrap gui/<uid>`. `LimitLoadToSessionType = Aqua` for the helper (only in a GUI login session),
  `KeepAlive` (restart after a crash), `ThrottleInterval = 1`, `Umask = 63` (0077), `ProcessType = Interactive` for the helper
- Templates: `helper-macos/launchd/io.github.y2remote.helper.plist` and `…gateway.plist` (replace `@HOME@`; create
  `~/Library/Logs/y2-remote/` first). The app bundle is built by `helper-macos/scripts/make-app.sh` (Info.plist and
  entitlements in `helper-macos/Resources/`; `keychars.json` is copied into `Contents/Resources`); CI runs it on the
  macOS runner and uploads `Y2RemoteHelper.zip` as an artifact
- Files: settings and passkeys in `~/Library/Application Support/y2-remote/` (0700), state and audit log in
  `…/y2-remote/state/`, logs in `~/Library/Logs/y2-remote/` (stdout/stderr of the agents)
- TLS (direct TLS setup): certificate and key paths in the gateway settings, by default
  `~/Library/Application Support/y2-remote/tls/` (0700); the gateway checks owner and permissions with the shared
  file rules (SR-09). On macOS the key is readable only by the user (no shared group as on Linux)
- The app needs a GUI login session: the helper does not work at the login window or for a user who is logged in but
  not the active console user (fast user switching). The gateway keeps running and tells the client that the helper is
  not connected

## 8. The physical screen

Everything done remotely is visible on a display attached to the Mac.

- A Mac without a display (e.g. a Mac mini used headless): nothing is shown, but macOS needs a display to capture
  **(verify)**: some Macs provide a framebuffer without a monitor, others need an HDMI dummy plug
- A Mac with a display (e.g. a MacBook): there is no public API to blank the physical screen while capturing it or to
  create a virtual display (`CGVirtualDisplay` is private; using it would be fragile and rules out notarization review).
  The first version accepts this and documents it; dimming the built-in display is not an option because capture follows
  the display state
- Decision (D10): the physical screen is accepted and documented
- Decision (D5): the lock screen is not handled in the first version: injected events do not reach the login window,
  and capture of the lock screen is restricted **(verify)**. Recommendation: do not use while the Mac is locked
- Not checked on a real Mac yet **(verify)**: keys sent while the Mac is locked; what the client shows while another
  user is switched to; a gateway that listens on the Mac's Tailscale address, and whether macOS then asks for the Local
  Network permission (the tests used the loopback address, where it is not needed)

## 9. Testing on a Mac that belongs to someone else

Principles: a dedicated **standard** account (here `y2test`), SSH with a public key only for that account, no Tailscale,
nothing installed outside that account's home folder, and everything removable afterwards.

**Preparation (on the Linux development host)**

```sh
ssh-keygen -t ed25519 -f ~/.ssh/y2test_mac -C y2test-mac   # with a passphrase; ssh-agent holds it during tests
cat ~/.ssh/y2test_mac.pub                                   # the public key to put on the Mac
```

**Preparation (on the Mac, by its administrator)**

1. System Settings → Users & Groups → Add User: account type **Standard**, name `y2test`
2. System Settings → General → Sharing → Remote Login: on; (i) → "Allow access for: Only these users" → `y2test` only.
   Turn off "Allow full disk access for remote users"
3. Disable password logins for that account over SSH: `/etc/ssh/sshd_config.d/200-y2test.conf` (administrator, `sudo`)
   ```
   Match User y2test
       PasswordAuthentication no
       KbdInteractiveAuthentication no
       AllowTcpForwarding local
       X11Forwarding no
   ```
4. Log in once as `y2test` at the Mac, create `~/.ssh/authorized_keys` (0600, `~/.ssh` 0700) with the public key
   (copy it from a USB stick or a shared note; it is not secret)
5. From the development host: `ssh -i ~/.ssh/y2test_mac y2test@<mac-lan-address>`; a password prompt means step 3 or 4 failed

**Building and installing** (no Xcode on the Mac: installing the Command Line Tools is system-wide)

- The app is built by GitHub Actions (macOS runner) and downloaded as an artifact, then copied with `scp` to
  `~y2test/Applications/` (not `/Applications`). Files copied with scp have no quarantine attribute
- Decision (D4): the app is re-signed on the Mac **ad hoc** with `/usr/bin/codesign` (part of macOS, no Command Line
  Tools): `codesign --force --deep --options runtime --sign - ~/Applications/Y2RemoteHelper.app`.
  TCC ties permissions to the signature, and an ad hoc signature changes with every build, so Screen Recording and
  Accessibility must be granted again at the Mac after each new build (remove the old entry first). Test builds are
  therefore batched
- Granting Screen Recording and Accessibility happens at the Mac, in `y2test`'s session, and may require the
  administrator's password **(verify)**. It cannot be done over SSH
- During tests `y2test` must be the active console user (section 7)
- Connection: the gateway listens on loopback on the Mac (local setup, no TLS); the development host forwards the ports:
  `ssh -N -L 18443:127.0.0.1:18443 -L 18444:127.0.0.1:18444 y2test@<mac>`, and the browser opens
  `http://localhost:18443/`. WebRTC uses the ICE TCP candidate through the tunnel (the same port number on both ends)

**Cleanup (by the Mac's administrator)**

1. Remote Login off; remove `/etc/ssh/sshd_config.d/200-y2test.conf`
2. Users & Groups → delete `y2test` and its home folder (this removes the app, the LaunchAgents, the keychain and the settings)
3. `tccutil reset ScreenCapture io.github.y2remote.helper` and `tccutil reset Accessibility io.github.y2remote.helper`
   (entries of a deleted account are usually removed with it **(verify)**)

## 10. Distribution

**Decision (2026-12-23)**: no release for macOS yet. A release needs the Apple Developer Program, which is on hold;
everything that does not need it is prepared, so that signing can start at any time.

- **`.pkg`** (`packaging/macos/`, built on macOS by `build-pkg.sh`): installs for one user, without an administrator
  - `~/Applications/Y2RemoteHelper.app`, and `~/Applications/y2-remote/` with the gateway, `y2-remotectl`, the web client
    and `y2-remote-agents`. All programs are universal (arm64 and x86_64)
  - A first installation starts nothing. `~/Applications/y2-remote/y2-remote-agents start` puts the two LaunchAgents in
    place and starts them, now and at every login; `stop` takes them out, `status` shows them
  - An update starts the agents again if they are in use, because macOS stops programs whose file was replaced.
    Connected devices are disconnected
  - `y2-remote-agents uninstall` removes the programs and keeps `~/Library/Application Support/y2-remote` (settings,
    passkeys, audit log)
  - CI builds it, and installs, updates and removes it on the runner (`test-pkg.sh`)
- **Hardened Runtime**: on for all three programs, without any exception. No entitlement is needed: Screen Recording and
  Accessibility are permissions the user gives, and the Go programs use neither JIT nor unsigned libraries
- **Signing and notarization**: `build-pkg.sh` signs with the Developer ID identities and notarizes if it is given them;
  the release workflow does so when the repository has the secrets (named in `release.yml`) and skips it otherwise
- Without them the programs are signed ad hoc. macOS then refuses a downloaded package until the user allows it in
  System Settings → Privacy & Security, and Screen Recording and Accessibility must be granted again after every update:
  the old entry stays in both lists, switched on, but has no effect. Remove it with `−` and add Y2RemoteHelper again.
  With one signing certificate for all versions the permissions stay (checked on macOS 27.3 with a self-made one)
- A Homebrew cask needs a notarized app (Homebrew is phasing out casks that fail Gatekeeper)

## 11. Security rules on macOS

| Rule | On macOS |
|---|---|
| SR-01 loopback on both addresses | Shared gateway code |
| SR-02, 04, 05, 07, 08, 11, 25 | Shared gateway and client code |
| SR-03 pinned Go, govulncheck | The CI macOS job uses the same Go version; the helper has no third-party Swift packages |
| SR-06 restart quickly | `KeepAlive` and `ThrottleInterval = 1` |
| SR-09 safe file handling | `ipc/safefile` builds on darwin (`O_NOFOLLOW`, checks on the open descriptor); the Swift helper uses the same rules with `open(2)`/`fstat(2)` for its state file and received files |
| SR-13 provenance | Release artifacts get build provenance attestations; signing and notarization for releases |
| SR-14 service hardening | Hardened Runtime for both binaries (no JIT, no unsigned-memory exceptions), `Umask` 0077, the minimum entitlements; App Sandbox for the gateway to be evaluated (it needs only network and its own files) |
| SR-19 no markup in GUIs | Applies to a future settings app (SwiftUI `Text` with verbatim strings) |
