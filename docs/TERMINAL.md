# Terminals

English | [日本語](TERMINAL.ja.md)

**This is an experiment.** Only the side of the host is there; the page does not have a terminal yet. It is off by default, and its form may still change. Linux only.

A device can open a shell on the host, with the same login and over the same connection as the screen. It also works on a server without a desktop.

## Before you switch it on

A terminal is more powerful than the screen. Whoever opens one can do **everything that you can do on this computer**, quickly, and with nothing to see on the screen but a notification. Therefore:

- It is off until you switch it on, on the host. It cannot be switched on from a device.
- A passkey that may use the screen may not open a terminal. You allow each passkey, on the host.
- Every time a terminal is opened, the device asks for the passkey (face, fingerprint or PIN) again.
- While the desktop is locked, or nobody is logged in to it, no terminal can be opened, and an open one is disconnected. You can change that with `shell-when-locked = true`. A computer without a desktop has no lock, so this does not apply there.

## Switching it on

1. Add `shell = true` to `~/.config/y2-remote/gateway.conf`, and restart the gateway: `systemctl --user restart y2-remote-gateway.service`
2. `systemctl --user enable --now y2-remote-shell.service`
3. `y2-remotectl shell status` lists the passkeys. Allow one: `y2-remotectl shell allow <name>` (or the beginning of its ID)

Install `tmux` if a terminal is to go on when the device disconnects. Without it, a terminal ends with the connection.

After changing `listen`, `rp-id`, `allow-host` or `tls-cert`, also restart `y2-remote-shell.service`: it reads them at its start, and refuses the passkeys of an address that it does not know.

| Command | What it does |
|---|---|
| `y2-remotectl shell status` | shows how many terminals are open, and which passkeys may open one |
| `y2-remotectl shell deny <name>` | takes the permission back; an open terminal is disconnected |
| `y2-remotectl shell close` | disconnects all terminals. Programs in them go on |
| `systemctl --user stop y2-remote-terminal.service` | ends the programs in the terminal |
| `systemctl --user disable --now y2-remote-shell.service` | switches terminals off. Also remove `shell = true` |

## How it works

- **A process of its own.** `y2-remote-shell.service` opens the terminals. It does not listen on the network; the gateway talks to it through a socket that only your user can open.
- **It decides by itself.** The service makes the challenge for the passkey, checks the answer (signature, address of the page, user verification), and looks up the permission and the lock. A challenge is valid for 60 seconds and for one try. So a gap in the login of the gateway is not enough to open a terminal.
- **The shell** is started by systemd as a separate unit, `y2-remote-terminal.service`. The restrictions of the service do not apply to it, so `sudo` works. It is kept in a tmux with settings and a socket of its own; your `~/.tmux.conf` is neither read nor changed. All devices share one terminal.
- **While a terminal is open**, the desktop shows a notification with a button to disconnect it.
- **Stopping the screen sharing** on the host also disconnects the terminals.
- **What programs print** passes through tmux, which does not let them write to the clipboard of the device or set its title.
- **The audit log** has `shell_opened`, `shell_resumed`, `shell_closed` and `shell_refused`, with the time, the session and the reason. What you type and what is printed is not recorded. The history of your shell (such as `~/.bash_history`) is kept as always.

## Limits

- If the process of the gateway itself were taken over, it could show you a login and use your answer to open a terminal, or join one that is open. It runs as your user, so it could also do most of what you can without a terminal.
- Other programs that run as your user can take away the notification and change the permissions.

## A server without a desktop

`make deb-terminal` builds the package `y2-remote-terminal`. It has only the gateway, the terminals and `y2-remotectl`, and does not need GNOME. It cannot be installed next to `y2-remote`, which contains all of it. So that it works when you are not logged in: `loginctl enable-linger`.
