# Terminals

English | [日本語](TERMINAL.ja.md)

**This is an experiment.** It is off by default, and its form may still change. Linux only.

A device can open a shell on the host, with the same login and over the same connection as the screen. It also works on a server without a desktop.

## Before you switch it on

A terminal is more powerful than the screen. Whoever opens one can do **everything that you can do on this computer**, quickly, and with nothing to see on the screen but a notification. Therefore:

- It is off until you switch it on, on the host. It cannot be switched on from a device.
- A passkey that may use the screen may not open a terminal. You allow each passkey, on the host.
- Every time a terminal is opened, the device asks for the passkey (face, fingerprint or PIN) again.
- While the desktop is locked, or nobody is logged in to it, no terminal can be opened, and an open one is disconnected. You can change that with `shell-when-locked = true`. A computer without a desktop has no lock, so this does not apply there.
- Whether the desktop is locked can be told on GNOME and KDE Plasma. On a desktop where nothing answers that question (for example Sway with swaylock), terminals are refused as if it were locked, until you set `shell-when-locked = true`.
- The permission belongs to one passkey. If the passkey is deleted, the permission is gone too, also for a new passkey that comes with the same ID.

## Switching it on

1. Add `shell = true` to `~/.config/y2-remote/gateway.conf`, and restart the gateway: `systemctl --user restart y2-remote-gateway.service`
2. `systemctl --user enable --now y2-remote-shell.service`
3. `y2-remotectl shell status` lists the passkeys. Allow one: `y2-remotectl shell allow <name>` (or the beginning of its ID)

Install `tmux` if a terminal is to go on when the device disconnects. Without it, a terminal ends with the connection.

After changing `shell-when-locked`, `cred-dir`, `shell-socket`, `listen`, `also-listen`, `allow-network`, `rp-id`, `allow-host`, `tls-cert` or `tls-key`, also restart `y2-remote-shell.service`: `systemctl --user restart y2-remote-shell.service`. It reads them at its start. Until then it goes on with the old `shell-when-locked`, also when you have removed it, and refuses the passkeys of an address that it does not know. `y2-remotectl shell status` shows whether terminals can be opened while the desktop is locked.

Like the gateway, `y2-remote-shell.service` is started again after a crash, but not after 5 crashes within 10 minutes. Look in its log for the cause, then start it with `systemctl --user start y2-remote-shell.service`.

`y2-remotectl shell` needs the running service. After an update, a terminal that goes on in tmux keeps the older settings of y2-remote for tmux until you end it.

| Command | What it does |
|---|---|
| `y2-remotectl shell status` | shows how many terminals are open, and which passkeys may open one |
| `y2-remotectl shell deny <name>` | takes the permission back; an open terminal is disconnected |
| `y2-remotectl shell close` | disconnects all terminals. Programs in them go on |
| `systemctl --user stop y2-remote-terminal.service` | ends the programs in the terminal |
| `systemctl --user disable --now y2-remote-shell.service` | switches terminals off. Also remove `shell = true` |

## Using it

Press "Terminal" in the bar over the picture, then "Use the passkey". The terminal covers the picture; "Screen" goes back to it. With `tmux` on the computer, the terminal goes on meanwhile, and is there again the next time.

| On a phone or tablet | |
|---|---|
| Move a finger up or down | scrolls. "Newest" goes back to the last line, and so does typing |
| Hold | selects. Move the two marks to change the selection, then "Copy". New output waits until you let go of it |
| Two fingers | change the size of the text, like A− and A+ |
| Slide on the keys | moves the cursor, like the arrow keys, and types nothing. On the 12 keys a slide is a flick: hold the space bar there, then slide |
| Ctrl, Alt, ⇧ | tap once for the next key, twice to keep it on |
| あ / A | Japanese input: Space converts, Enter sends. The readings go to the dictionary of the gateway only, and nothing is learned |
| ⤢ | hides the bar, for more lines |
| … | a light background, and where the keyboard is |

With a mouse and a keyboard, the terminal works like others: drag to select, Ctrl+Shift+C copies, Ctrl+Shift+V pastes. While the terminal is open, no key goes to the screen of the host, and files dropped on it go nowhere. When it ends, what was printed is removed from the page.

Text of several lines, with invisible characters, or with letters that are written from right to left is shown before it is pasted, in the order in which the shell gets it. Invisible characters are taken out: control characters, and those that change the direction of the text or have no width. Special spaces become normal ones. This also changes a few flags, variants of kanji, and words of languages that need such characters (Persian, for example).

### Your own tmux

`tmux new -A -s work` opens the session `work`, or creates it, as in any other terminal. It is the same session over SSH: you can begin in one place and go on in the other. Your `~/.tmux.conf` and your keys apply in it. A session of your own does not end with the terminal. On Ubuntu 26.04 it also goes on after `systemctl --user stop y2-remote-terminal.service`; end it with `tmux kill-session -t work`. If tmux says "sessions should be nested with care", the terminal was started by an earlier version: leave it with `exit` and open a new one.

## How it works

- **A process of its own.** `y2-remote-shell.service` opens the terminals. It does not listen on the network; the gateway talks to it through a socket that only your user can open.
- **It decides by itself.** The service makes the challenge for the passkey, checks the answer (signature, address of the page, user verification), and looks up the permission and the lock. A challenge is valid for 60 seconds and for one try. So a gap in the login of the gateway is not enough to open a terminal.
- **The shell** is started by systemd as a separate unit, `y2-remote-terminal.service`. The restrictions of the service do not apply to it, so `sudo` works. It is kept in a tmux with settings and a socket of its own; your `~/.tmux.conf` is neither read nor changed. All devices share one terminal.
- **While a terminal is open**, the desktop shows a notification with a button to disconnect it, if it shows notifications.
- **Stopping the screen sharing** on the host also disconnects the terminals.
- **What programs print** passes through tmux, which does not let them write to the clipboard of the device or set its title.
- **The audit log** has `shell_opened`, `shell_resumed`, `shell_closed` and `shell_refused`, with the time, the session and the reason. When terminals are refused very often, only their number is written (`omitted`). What you type and what is printed is not recorded. The history of your shell (such as `~/.bash_history`) is kept as always.

- **In the page**, the terminal is drawn by [xterm.js](https://xtermjs.org/), under the same strict Content-Security-Policy as the rest. Its files are served only while `shell = true`, and loaded when you open a terminal. Links that a program prints are not opened by a tap.

## Limits

- The keyboard of the phone itself (and its dictation and other languages) cannot be used in the terminal; it has a keyboard of its own.
- With tmux, only what is in view can be selected at once.
- What you type while the connection is interrupted is not sent. The terminal says so. An interruption is noticed after about 5 seconds; what you type in a shorter one arrives late. Someone on the network between the device and the computer can also hold back what you type without an interruption being noticed. They cannot read or change it, but it then arrives later, when the terminal may be asking something else. So stop typing when the terminal does not answer.
- GNOME also counts as locked while its screen is blank. Typing in the terminal is not activity for the desktop, so a terminal on a computer with a desktop closes when the screen goes blank. What runs in tmux goes on.
- On a computer without a desktop, an X server that you started yourself (`Xvfb`, VNC) looks like a desktop that does not tell whether it is locked. While it runs, terminals are refused, unless you set `shell-when-locked = true`.
- If the process of the gateway itself were taken over, it could show you a login and use your answer to open a terminal, or join one that is open. It runs as your user, so it could also do most of what you can without a terminal.
- Other programs that run as your user can take away the notification and change the permissions. So can a device that uses the screen while it is not locked: it can run `y2-remotectl` there. The separate permission protects a locked computer, and one without a desktop.

## A server without a desktop

`make deb-terminal` builds the package `y2-remote-terminal`. It has only the gateway, the terminals and `y2-remotectl`, and does not need GNOME. It cannot be installed next to `y2-remote`, which contains all of it. It has no helper: when you update or remove it, leave `y2-remote-helper.service` out of the commands. So that it works when you are not logged in: `loginctl enable-linger`.

There is no finished package for it yet, so build it yourself, from the source of a release:

```sh
git clone --branch v<version> https://github.com/jyz002xyz/y2-remote && cd y2-remote
make deb-terminal VERSION=<version>
sha256sum dist/y2-remote-terminal_<version>_amd64.deb
```

- The build needs the same packages as the whole of y2-remote ([README.md](../README.md)), also those for the screen. You can build on another computer that you trust and copy the .deb; compare the SHA-256 on the server before you install it.
- Do not install one that somebody else built: `gh attestation verify` can check only the packages in the Releases.
- A server without a desktop has no lock. Whoever has a device with an allowed passkey can open a terminal at any time.
