# helper-linux

[日本語版](README.ja.md)

The helper for GNOME (Wayland). Written in Go (no cgo); IPC uses the shared module `../ipc` (specification: [docs/IPC.md](../docs/IPC.md)).
On this machine, only this helper holds screen and input privileges. The gateway is not given them ([docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md)).

## Responsibilities

- Screen capture: Mutter's `org.gnome.Mutter.ScreenCast` / `RemoteDesktop` (session bus). In a headless session it creates a virtual monitor
- Encoding: runs GStreamer as a child process (uses VA-API `vah264lpenc` / `vah264enc` when available, otherwise `x264enc`).
  On the path that draws the cursor on the client, `y2-capture` ([../capture](../capture), C) receives video and cursor metadata from PipeWire
- Input injection: Mutter's RemoteDesktop (pointer and keys). Converts the W3C `KeyboardEvent.code` of KEY messages to evdev key codes
- Committed text: delivered with `CommitText` by a minimal IBus engine (y2-remote-commit). If that is unavailable, the clipboard and a paste key are used
- Screen sharing happens only while a client is connected (the gateway's `capture_start` / `capture_stop`). While sharing, GNOME shows an indicator in the top bar

## What it does not use

- **No uinput.** Write access granted via the input group or udev rules would bypass the compositor and allow injecting input into every session
  (including the login screen and the lock screen) ([SECURITY.md](../SECURITY.md))
- X11 is not supported

## Main flags

Run `helper-linux -h` for the list. They can also be set in configuration files (`/etc/y2-remote/helper.conf`, `~/.config/y2-remote/helper.conf`)
([docs/CONFIGURATION.md](../docs/CONFIGURATION.md)).
