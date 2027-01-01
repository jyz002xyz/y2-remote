# y2-remote architecture

[日本語版](ARCHITECTURE.ja.md)

y2-remote is a remote desktop that lets you operate a GNOME (Wayland) desktop using only a browser.
No dedicated client app is needed; use Chrome, Firefox, or Safari on iPhone or iPad.
It is intended to be used inside a closed network such as Tailscale (exposure to the internet is not supported).

The security model is described in [SECURITY.md](../SECURITY.md), configuration in [CONFIGURATION.md](CONFIGURATION.md), and the IPC specification in [IPC.md](IPC.md).

## 1. Structure: two processes with separated privileges

```
 Browser ──WebRTC (H.264 + DataChannel)── Gateway ──Unix socket (IPC v1)── Helper ── GNOME (screen, input)
         └── WSS signaling / WebAuthn ──┘   (Go, no cgo)                    (helper-linux)
```

| Component | Language | Role | Screen/input privileges |
|---|---|---|---|
| Gateway (`gateway/`, `y2-remote-gateway` in packages) | Go (no cgo) | WebRTC (Pion), WebAuthn (passkeys), signaling, login sessions, audit log, serving the static client | None |
| Helper (`helper-linux/`) | Go (no cgo) | Screen capture, H.264 encoding, input injection, committed-text input | **Yes (this process only)** |
| y2-capture (`capture/`) | C | Receives video and cursor metadata from PipeWire and feeds them to the front of the GStreamer pipeline (a child process of the helper) | Only the PipeWire node handed over by the helper |
| Terminals (`y2-remote-gateway shell-service`; off by default) | Go (no cgo) | A process of its own that opens a shell for passkeys that are allowed to, and checks them itself ([TERMINAL.md](TERMINAL.md)) | None, but a shell can do anything that the user can |
| Client (`web/`) | Plain HTML / JavaScript | Login, enrollment and admin pages, video display, input sending, HUD | ― |
| Mock helper (`mockhelper/`) | Go | For testing. Sends test video and logs the input it receives | None |
| IPC (`ipc/`) | Go | Codec shared by the gateway and helper, and config file loading | ― |

- The gateway and helper run as the same user and talk over `$XDG_RUNTIME_DIR/y2-remote/helper.sock` (0600). Each side checks the peer's UID (SO_PEERCRED)
- IPC carries only encoded frames, normalized input events, and control messages. Even if the gateway is compromised, it can only perform the operations IPC allows.
  However, input injection is equivalent to being able to do anything as that user, so the gateway's authentication (WebAuthn) is the effective defense

### How helper-linux works

- Screen capture and input injection use Mutter's `org.gnome.Mutter.ScreenCast` and `org.gnome.Mutter.RemoteDesktop` (session bus) directly.
  xdg-desktop-portal is not used: calling Mutter directly suits unattended operation, and the boundary against processes of the same user is equally strong either way (see [SECURITY.md](../SECURITY.md))
- In a session without a physical monitor (a GDM headless session), a virtual monitor is created (`-capture auto`)
- Encoding is done in a GStreamer child process (`gst-launch-1.0`). VA-API (`vah264lpenc`, `vah264enc`) is used if available; otherwise `x264enc`
- By default the cursor is "drawn locally" on the client. The cursor is received from Mutter as metadata (y2-capture), and its shape and position are sent to the client over the cursor channel.
  If y2-capture is unavailable, it falls back to drawing the cursor into the video
- Screen sharing happens only while a client is connected. While sharing, an indicator appears in the GNOME top bar

## 2. Video and DataChannels

- Video is H.264 (Constrained Baseline, `packetization-mode=1`). Compatibility with Safari takes priority. The level is determined from the SPS and negotiated
- DataChannels

| Label | Reliability | Purpose |
|---|---|---|
| motion | Ordered, no retransmission | Pointer movement (absolute coordinates) |
| input | Reliable, ordered | Buttons, wheel, keys, committed text, release_all. Each message has a sequence number |
| control | Reliable, ordered | Status notifications, keyframe requests, statistics, switching the committed-text input method, idle warnings, etc. |
| cursor | Ordered, no retransmission (gateway → client only) | Host cursor shape and position (local drawing mode; overwritten by newer state) |

- The gateway rejects DataChannels whose reliability settings differ from those defined for their label
- **Backpressure**: the video queue holds up to 8 frames per peer. On overflow, frames are dropped until the next keyframe, and a keyframe is requested from the helper

### Sound

A device can listen to what the host plays ("Listen to the computer" in the Settings tab; helper-linux only). The microphone is
never recorded.

- **Off until asked for.** The helper records nothing until a device switches the sound on (`set_sound`), and stops when the device
  switches it off, disconnects, or screen sharing ends. The switch is off again each time the page is opened. A phone or tablet
  also stops while its browser is in the background, unless its browser says that a mouse, a trackpad or a pen is the main input
- **Also while the host is locked.** A headless session can be used while it is locked, so whoever is logged in to y2-remote can listen to
  it without the password of the host
- **What is recorded** is the monitor of the host's default output, through PipeWire (`y2-capture --sound`). The host's own
  speakers go on playing. With a sound card, muting the host or lowering its volume does not change what the device hears.
  A host without any output has PipeWire's "Dummy Output", which works as well
- **Who can tell.** On the device, "Sound on" stays in the status line while sound arrives; a tap on it stops the sound. On the
  host, GNOME shows its screen sharing icon the whole time, and its microphone icon while sound is sent, **but only if the host has
  a microphone or another input**. `y2-remotectl status` shows it too, and the audit log records `sound_started` and `sound_stopped`
  (what a device asked for, also when the host could not record)
- **What it can give away.** Notification sounds, calls and videos of whoever uses the host are heard on the device. Opus runs at a
  constant bit rate (64 kbit/s, 20 ms packets, no pauses in silence), so the size and timing of the encrypted packets do
  not show what is played (RFC 6562)
- **Input and video come first.** Sound has a queue of its own of 200 ms, which drops the oldest, and a media stream of its own, so the
  browser does not delay the video to match it. When video had to be dropped, or 10 % of the sound packets are lost twice in a row,
  sound pauses for 10 seconds and the device says so ("Sound paused"). The host goes on recording during the pause
- **Turning it off for good**: `sound = false` in the gateway's configuration. It is also off with `helper-trust = low`.
  `sound = false` in the helper's configuration (`helper.conf`) makes the helper refuse, whatever the gateway asks for
- Listening does not count as activity: the idle disconnect (section 6) also ends the sound

### The size of the screen

A device can have the host's screen in its own shape, so that it fills the display without bars and the text can be read ("Fit to
this device" in the Settings tab; off by default, and set on each device).

- **Only for a virtual screen**: a headless session, or any GNOME session without a monitor (helper-linux with `y2-capture`). A real
  monitor is never changed, and the setting is not shown then
- **When it changes**: at the start of the connection, when the device is turned or unfolded, and when its window gets another size. In the
  notebook layout (also: the client's own keyboard), it takes the shape of the video's part. Not when the browser's bars come and
  go, and not for the device's own software keyboard
- **The size of the text**: on a phone, the screen is 1.5 times as wide and high as the display in CSS pixels, on a small tablet
  1.25 times, elsewhere the same. "Larger text" and "more room" change that by a quarter
- **Several devices**: the size is that of the device that is connected now. One that did not switch it on gets the usual size
  (`virtual-size`)
- **The way back**: without the setting, the screen is made exactly as before. When the device disconnects, the virtual screen goes away as
  always, and the next connection starts again with its own size. If the host gives no picture at the size asked for, the helper goes
  back to the usual size until it is restarted
- **Limit: windows do not grow back.** GNOME moves and shrinks windows that do not fit on a smaller screen. On a larger screen they
  keep that smaller size; maximized windows follow. GNOME has no way to put them back from outside
- The change takes about 0.2 seconds, during which the last picture stays. Between the usual size and one of a device, screen sharing starts again,
  which takes a little longer. Applications keep running in both cases

## 3. Input

- Keys are sent as W3C `KeyboardEvent.code`, and the helper converts them to evdev key codes. The client sends a release only for keys whose press it sent
- Movement that may be lost (motion) is separated from input that must not be lost and whose order matters (input). Input messages carry sequence numbers, and the gateway and helper detect gaps and reordering
- **Stuck-input prevention (release_all)**: when the client loses focus, the page is hidden, the browser has zoomed the whole page (no input is sent while it is), the connection is closed or gets no answer from the client for a few seconds, or IPC is disconnected, the helper releases all keys and buttons currently held down
- **Old input after an interruption**: the input channel retransmits, so what was typed or clicked before the browser noticed an interruption would arrive once the connection is back, aimed at an old picture.
  When the gateway notices an interruption (after about 5 seconds), it discards input. Once the connection is back, it sends `input_hold` with a number on the control channel, and the page answers with `resume` and that number on the input channel.
  The channel is ordered, so everything before the answer is old and is discarded, and input passes again from there. If something was discarded, the page says so. Without an answer within 5 seconds the gateway closes the connection (`input_resume_timeout` in the audit log), and the page connects again.
  A page from an older version does not announce that it can answer, and its input is not held. Interruptions shorter than about 5 seconds are not noticed: their input arrives late.
  The same goes for input that is delayed while other packets of the connection still get through. The input and motion channels are held, and the terminal's, on which the page answers with a `resume` of its own; not the clipboard
- **Rate limits**: per peer, motion 240/s and input 100/s. Releases of held keys/buttons are not limited
- **Committed text (Japanese input, etc.)**: text converted and committed by the client-side IME or software keyboard is sent.
  The helper inserts it with `CommitText` as a minimal IBus engine (y2-remote-commit). It switches the global engine only while connected and restores it on disconnect.
  When IBus is unavailable, or when the user chooses it, the text is written to the clipboard and a paste key is sent (a warning is shown on screen)
- **Key-input field**: a field for sending passwords and the like as key presses instead of committed text. Characters are converted to keys on the host keyboard layout and sent. It never uses the committed-text path
- Text being composed is only shown on the client's screen and is not sent to the gateway. The exception is the on-screen
  keyboard's Japanese conversion, which sends the reading to the gateway to be converted (neither logged nor kept)

### Keys or characters

A keydown on the remote screen (outside the key-input field) is sent either as a key position (`KeyboardEvent.code`, KEY) or as the character itself (committed text, TEXT). The rule (`keyAsText` in `web/keyinput.js`):

| Input | Sent as |
|---|---|
| A key pressed with Ctrl, Alt or Meta (shortcuts such as Ctrl+C) | Key position |
| A key that does not produce one character (Enter, Backspace, Tab, Escape, arrows, F keys, modifiers, Dead, Unidentified) | Key position |
| Keypad keys (`Numpad*`) and the space bar | Key position |
| A key that produces one character, where that position (with or without Shift, as pressed) types the same character on the host layout | Key position |
| Any other key that produces one character | The character (committed text). Its release is not sent |
| A keydown without a code, and text committed by an IME or a software keyboard | The character (committed text), as before |

- So a physical keyboard whose layout matches the host (a PC, an iPad with a Magic Keyboard) keeps sending key positions, including shortcuts and key repeat
- The iPhone software keyboard reports symbols with a US position and no Shift (`@` as `Digit2`), so they are sent as characters. A physical keyboard with a layout different from the host's also sends its characters this way (shortcuts still go by position)
- Text sent as characters needs the committed-text path (IBus, or the clipboard method)

### Host keyboard layout

The key-input field and the rule above use the host keyboard layout (us or jp):

- helper-linux reads the GNOME input sources (`org.gnome.desktop.input-sources`: the first of `mru-sources`, else of `sources`) at connection and reports the xkb layout in HELLO (`host_layout`). For an IBus engine it uses the layout in the engine name (`xkb:jp::jpn`) or, for an input method such as Anthy, the first xkb source
- When `host-layout` is set, the gateway uses it. When the detected layout differs, it logs a warning and the client shows it in the HUD (row "Layout") and as an alert
- When `host-layout` is not set, the detected layout is used if it is us or jp; otherwise `us`
- `/api/session` returns the layout in use (`host_layout`) and how it was chosen (`host_layout_info`); `gateway check-config` prints what the client receives (`effective.client`)

## 4. Authentication and sessions

- Only WebAuthn (passkeys) is used. There are no passwords. `userVerification=required`, `residentKey=required`, `attestation=none`
- There is a single user (the host user), who can register multiple passkeys
- **RP ID and allowed Origins**: `rp-id` (default `localhost`). Allowed Origins are derived from the `allow-host` names (with a port when listening with TLS on a port other than 443).
  If the RP ID is not the same as, or a parent domain of, the host of an allowed Origin, startup is refused
- **Credentials**: `~/.config/y2-remote/credentials/<RP ID>.json` (0600). It contains no secrets, but modifying it is equivalent to granting access, so its integrity is protected
- **Enrollment tokens**: issued with `y2-remote-gateway enroll [--admin | --first] [--label NAME]` through the admin socket (0600, UID checked). Single use, valid for 10 minutes.
  They are passed in the URL fragment (`/enroll#token=…`) so they are not left in server logs. The gateway keeps only their hash in memory
- **Administrators**: only passkeys registered with a token issued with `--admin` are administrators, or with `--first` if no passkey was registered before. Admin operations (list, change label, delete) require re-authentication within the last 5 minutes
- **Login sessions**: a 32-byte random ID is held in a cookie (`HttpOnly`, `SameSite=Strict`; named `__Host-y2_session` over HTTPS and `y2_session` otherwise). Sessions have a 12-hour absolute lifetime and a 30-minute idle timeout
- **Session binding**: cookies are shared by every port of a host, so the cookie alone is not enough. At login the gateway also returns a second random value, which the client keeps in the Origin's own storage (`localStorage`) and sends with every API request (`X-Y2-Binding` header) and with `/ws` (as a WebSocket subprotocol). The session is also tied to the Origin it was created from. Only page loads (which cannot carry a header) use the cookie alone, to choose between the login page and the client
- State-changing APIs require an exact Origin match and JSON. `/ws` requires a valid session with its binding and an exact Origin match
- **Login and enrollment ceremonies** are not kept on the server: the challenge state is sealed (authenticated encryption with a key made at startup) and returned to the browser, so starting many ceremonies uses no server memory. A completed ceremony cannot be used again
- **DTLS binding**: offers are accepted only from an authenticated `/ws`; the fingerprint of the DTLS remote certificate is checked against the one in the offer and recorded in the audit log
- **Failure limits**: after 5 failed logins or enrollments, further failing attempts get 429 for 5 minutes (counted per source with direct TLS: an IPv4 address, an IPv6 address of Tailscale or of the VPN in `allow-network`, or a /64 of other IPv6 addresses; and globally on loopback, where `tailscale serve` hides the source). A valid passkey or enrollment token is still accepted while the limit is in effect, so failures by someone else cannot lock you out
- **Audit log**: `~/.local/state/y2-remote/audit.log` (JSON Lines, 0600). Enrollment, login, admin operations, connections and disconnections (with the reason and per-input-path counts), etc. At 16 MiB the file becomes `audit.log.1` (one old file is kept). Attempts refused while an address is locked out are not recorded one by one; `lockout_ended` gives their number. The lines about failures are also limited for all sources together (100, then one a minute); `failures_omitted` gives the number left out, the number of their sources, and the sources with the most. Successful logins, enrollments and admin operations are always recorded
  The content of input, the kinds of keys, and the number of characters or keys sent via the key-input field are not recorded

## 5. Network

- The listen address (`listen`) may only be a loopback IP (127.0.0.1, ::1) or an IP in the Tailscale address ranges (100.64.0.0/10, fd7a:115c:a1e0::/48).
  Because other networks use 100.64.0.0/10 too, such an address must also belong to Tailscale's network interface on this machine.
  On a Tailscale address, HTTP and ICE accept only peers whose address is in those ranges: an operating system may also accept traffic for the address that arrives on another interface, for example from the LAN. This looks at the peer's address, not at the interface, and is an addition to TLS and the passkey, not a replacement.
  (Devices behind a Tailscale subnet router that does not translate addresses, `--snat-subnet-routes=false`, are refused too.)
  `0.0.0.0`, host names, LAN IPs, etc. cause startup to be refused
- With `listen = network:<port>`, the gateway listens on the VPN given by `allow-network` instead (Linux; `gateway/internal/vpnnet`,
  `gateway/internal/server/network.go`). The rule is: when in doubt, closed. It listens only while a check of the interface
  (repeated every 2 seconds) says that it is a WireGuard or TUN interface, is up, and has exactly one address in the range. The
  sockets are bound to that interface and accept only peers in the range, except addresses of this machine (Linux delivers its own
  traffic to itself as if it came in through the interface). A failed check closes the listeners, all connections
  they accepted and the screen sharing; so does the absence of a successful check for 10 seconds, watched separately in case a
  check hangs. The gateway itself keeps running and opens the sockets again when the network is back. The audit log has
  `network_open`, and `network_closed` with the reason. After 20 of these pairs only one a minute is written; the next `network_open` tells
  how many were left out (`omitted`)
- `allow-network` can also name a LAN (`gateway/internal/lannet`). The same rule and the same sockets apply; what differs is the check,
  because a LAN's address range identifies nothing:
  - `nm:<uuid>`: NetworkManager (asked over D-Bus; it must run as root) says that this connection is active on the interface. For
    Wi-Fi the settings in use must be WPA2 or WPA3 Personal: the handshake then proves that the access point knows the password too.
    The state is read before and after, and must be the same
  - `router:<mac>`: the default router of the interface has this hardware address in the kernel's neighbor table, confirmed within the
    last 58 seconds (the gateway makes the kernel ask again when needed). Required for wired networks. It can be forged.
    Every check also pings the router. The kernel sends the ping to the hardware address it has, so an answer confirms that address
    at once; a router that used to answer and is silent for 5 seconds has to be confirmed by the kernel anew.
    The kernel's times also depend on the other programs of the host, which are trusted here (as in [SECURITY.md](../SECURITY.md))
  - `if:<interface>` with `router:`: for wired networks without NetworkManager
  - After the gateway started, the interface was disconnected and connected, or the computer slept, only an answer that came later counts
- The gateway is told by the kernel and by NetworkManager when something changes, and then checks at once; if it cannot be told, the network
  counts as not there. The time asleep is the difference between two clocks of the kernel. It is looked at for every connection and
  every packet, so nothing is accepted after waking up before the network was checked again
- With `also-listen = network`, the gateway listens on the Tailscale address and on the allowed network (`gateway/internal/server/tailport.go`).
  Each side has its own sockets, limit of connections and WebRTC sockets, and refuses the peers of the other. The network side follows the
  rule above. The Tailscale side follows the opposite one, so that a mistake in recognizing the network cannot lock the owner out: no failed
  check closes it. It closes, with all its connections, when the address is on another interface now and not on Tailscale's, which is told by its name (`tailscale*`), and
  listens anew when Tailscale has a new address and the old one is gone. While there is no
  Tailscale address, it tries again every few seconds. The audit log has `tailscale_open`, and `tailscale_closed` with the reason. Screen sharing uses the side that its WebSocket came in on, and only that side's closing ends it
- `y2-remote-gateway networks` prints the lines that can be used. `y2-remote-gateway doctor` checks the configuration on the host.
  Both change no settings. They ask the default routers whether they are there (a ping and an empty UDP packet); `doctor` also looks up the
  `allow-host` names and opens the ports for a moment
- **TLS is mandatory for anything other than loopback** (startup is refused if the certificate cannot be read). The gateway does not issue certificates itself; it reads ones placed by another mechanism and reloads them when it detects an update
- ICE candidates are only host candidates for `ice-ip` (the `listen` IP if unspecified). No mDNS candidates are generated
- The Host header is accepted only for the listen address, `localhost:<port>` on loopback, and the `allow-host` names (DNS rebinding protection)
- **On loopback the gateway holds the port on both 127.0.0.1 and ::1**, whichever of the two `listen` names. Browsers resolve `localhost` to both, so a port left free on one of them could be taken by another program. If either address is already in use, startup is refused (logged, and recorded as `listen_conflict` in the audit log). Without IPv6, only 127.0.0.1 is used
- HTTP connections use HTTP/1.1 and have time limits (10 seconds for the request header, 30 seconds for the request, 60 seconds for the response, 90 seconds idle; WebSocket connections are exempt after the upgrade), a 16 KiB header limit, and at most 256 simultaneous connections, 64 of them from one source (loopback is exempt from the latter). At a limit, a new connection replaces the oldest one that is not a WebSocket, taken from the source with the most connections (the oldest of all if no source has more than 8), so holding connections open does not keep you out and does not end a connection in use. ICE over TCP has its own limits (128 connections, 16 per address) of the same kind

There are three configurations ([CONFIGURATION.md](CONFIGURATION.md)). Listening on your own VPN or LAN is a variant of direct TLS.

| Configuration | Listen | TLS | When to use |
|---|---|---|---|
| Local | 127.0.0.1:8443 (plaintext) | None | From a browser on the same machine (`http://localhost:8443/`) |
| serve | 127.0.0.1:8443 (plaintext) | Terminated by `tailscale serve` with the MagicDNS name | When you don't want to provide a certificate yourself |
| Direct TLS | Tailscale address:8443 | Terminated by the gateway (certificate for your own domain) | When using the same passkey on multiple hosts (set the RP ID to a common parent domain) |

## 6. Idle disconnect

- If there is no input from the client (including pointer movement) for `idle-timeout` (default 30 minutes), the gateway closes the connection. A warning is given `idle-warn` (default 1 minute) beforehand
- After disconnection, the client does not reconnect automatically
- The login session ends with the idle disconnect, so connecting again needs the passkey ("Reconnect" goes back to the login page). The audit log records `client_disconnected` with reason `idle` and `session_ended` with reason `idle`

## 7. Changing settings while running

- `y2-remotectl` (CLI) and `y2-remote-settings` (GUI, Python with GTK4 and libadwaita) read and write settings only through the gateway's admin socket (peer UID checked). Validation, writing the configuration file, the audit log, and applying the change live in one place in the gateway (`gateway/internal/settings`)
- Changes that need a restart make the gateway re-execute itself (same PID) and are reverted unless confirmed within the trial period. Details: [SETTINGS.md](SETTINGS.md)

## 8. Headless session (optional)

To use it without sharing the physical screen in front of the machine (seat0), the helper can run inside a GDM headless session (`gnome-headless-session@<user>.service`).
By default, the helper's user unit runs only in a seatless session. Steps that change system configuration, such as enabling the headless session,
are not applied just by installing the package ([contrib/system/README.md](../contrib/system/README.md)).
