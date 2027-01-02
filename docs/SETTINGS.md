# Changing server settings (y2-remotectl and y2-remote-settings)

[日本語版](SETTINGS.ja.md)

This mechanism reads and writes the gateway's settings while it is running, from a CLI (`y2-remotectl`) and a GUI (`y2-remote-settings`).
The configuration file format itself is described in [CONFIGURATION.md](CONFIGURATION.md).

## 1. Principles

- Settings are split into **server settings** and **per-device settings**
  - Server settings: listen address, ICE, idle disconnect, keyboard layout, RP ID and allowed hosts, certificate paths, etc. Used by the gateway
  - Per-device settings: cursor drawing, low latency, HUD details, committed-text input method. The server only defines **defaults**;
    whatever a device changes takes precedence on that device only (stored in the device's localStorage; the committed-text input method stays per connection, as before)
- The CLI and GUI never write configuration files directly. They read and write through the gateway's **admin socket**
  (`$XDG_RUNTIME_DIR/y2-remote/admin.sock`, 0600, peer UID checked). Validation, writing the file, audit logging, and applying changes
  live in one place in the gateway (`gateway/internal/settings`)
- The safety rules are the same as at startup (listening on anything other than loopback without TLS is refused, etc.). In addition, changes
  reject ports below 1024, ports used by other programs, and using the same port for listening and ICE
- Settings that need a restart are restarted only after confirmation, and **are reverted unless confirmed** (section 4). The exception: if
  you edit the configuration file yourself meanwhile, even on another line, nothing is reverted

## 2. Settings

In the "Applies" column, **live** means the change takes effect while the gateway keeps running, from the next connection.
**Restart** means the gateway restarts and waits for confirmation (section 4).

### Server settings

| Key | Type | Default | Range and rules | Applies |
|---|---|---|---|---|
| `listen` | `IP:port` | `127.0.0.1:8443` | IP on loopback (127.0.0.1, ::1) or in the Tailscale address range, or `tailscale` (`tailscale ip -4` at startup). Port 1024–65535. TLS is required except on loopback (the certificate must be readable) | Restart |
| `ice-ip` | IP, `tailscale`, or empty | empty (IP of `listen`) | Loopback or the Tailscale address range | Restart |
| `ice-port` | integer | `8444` | 1024–65535. Different from the `listen` port. Both UDP and TCP must be free | Restart |
| `rp-id` | DNS name | `localhost` | Same as, or a parent domain of, the hosts of the allowed Origins. **Changing it makes existing passkeys unusable** (credentials are stored per RP ID) | Restart |
| `rp-name` | string | `y2-remote` | 1–64 characters, no control or invisible characters | Restart |
| `allow-host` | list of DNS names | none | Lowercase FQDNs (no port, IP, or wildcard), up to 16 | Restart |
| `tls-cert`・`tls-key` | absolute path | `/etc/y2-remote/tls/fullchain.pem`・`privkey.pem` | When listening with TLS: readable, a matching pair, and not expired | Restart |
| `idle-timeout` | duration | `30m` | `0` (never disconnect) or `4s`–`24h` | Live |
| `idle-warn` | duration | `1m` | Longer than 0 and shorter than `idle-timeout` (capped at half of it) | Live |
| `host-layout` | `us`・`jp` | `us` (when not set, the layout found on the host is used if it is us or jp) | ― | Live |
| `clipboard-to-host`・`clipboard-to-client` | kinds | `text,image,file` | A comma-separated list of `text`, `image`, `file` (any order, no duplicates; stored in that order), or `none` (off). An empty value is refused | Live (at once, also for the connected client; a transfer of a kind no longer allowed is aborted) |
| `clipboard-max-text` | size | `1MiB` | `1KiB`–`16MiB` | Live (at once) |
| `clipboard-max-image` | size | `32MiB` | `64KiB`–`256MiB` | Live (at once) |
| `clipboard-max-file` | size | `256MiB` | `1MiB`–`4GiB` | Live (at once) |
| `clipboard-max-files` | integer | `20` | 1–100 | Live (at once) |
| `clipboard-max-total` | size | `1GiB` | `1MiB`–`16GiB` | Live (at once) |
| `clipboard-rate` | rate | `8MiB/s` | `256KiB/s`–`100MiB/s` | Live (at once) |

Sizes are an integer with the unit `B`, `KiB`, `MiB` or `GiB` (no unit means bytes; no decimals). They are stored with the
largest unit that divides them exactly (`1048576` → `1MiB`). A rate is a size per second, written with or without `/s`
(stored with `/s`). Example: `y2-remotectl config set clipboard-to-client=none clipboard-max-file=1GiB`.
The clipboard settings are what the server allows: a device can restrict them further for itself, never widen them
([CLIPBOARD.md](CLIPBOARD.md) section 6).

### Device defaults

| Key | Type | Default | Meaning |
|---|---|---|---|
| `client-low-latency` | boolean | `true` | Low-latency playback |
| `client-cursor-local` | boolean | `true` | Draw the host cursor on the client |
| `client-hud-details` | boolean | `false` | Keep the HUD panel (opened with "…" in the HUD bar) open |
| `client-text-method` | `ibus`・`clipboard` | `ibus` | Committed-text input method (reset to this on every connection) |
| `client-language` | `auto`・`en`・`ja` | `auto` | UI language of the browser client (`auto` follows the browser language: Japanese if it is Japanese, otherwise English) |

All device defaults apply live. Clients receive them from `/api/session` (only after login) and use them for anything not changed on the device.

### Settings that cannot be changed

`also-listen`, `allow-network` (and the value `network` of `listen` and `ice-ip`), `web`, `socket`, `admin-socket`, `cred-dir`, `audit-log`, `helper-trust`, `sound`, and `debug` cannot be changed through the admin socket (change them in a configuration file or with flags). Neither can
`settings-trial` (a configuration file or a flag) and `config` (a flag only).
Settings given as command-line flags are also refused, because writing the file would have no effect (`config list` shows their source as "command-line").

### Where changes are written

- With the default startup, changes are written to the per-user file `~/.config/y2-remote/gateway.conf`. Values in `/etc/y2-remote/gateway.conf`
  are overridden by the per-user file (`/etc` is never written). The exception is `allow-host`: the names in both files are accepted
- When started with `-config <path>`, that file is written. With `-config none`, changes are refused
- Only the lines of the changed keys are rewritten; comments and other lines are kept. The file is written to a temporary file and replaced with rename (0600)
- "Reset to default" (`config unset`) removes the key's lines (a value in `/etc`, if any, then applies)

## 3. Admin socket messages

One line of JSON per request and one line of JSON per response (a request may have up to 4 KiB; unknown fields are rejected).
`by` in a request names the caller for the audit log (`y2-remotectl`, `y2-remote-settings`; up to 32 lowercase letters, digits, and `-`).

| `cmd` | Request fields | Response |
|---|---|---|
| `status` | ― | `status`: version, PID, start time, listen URLs, number of connected clients, number of registered passkeys (`passkeys`), helper connection, configuration file and whether it is writable, `trial` (pending confirmation; `revert_failed` is true while the previous settings could not be restored), `last` (result of the last confirmation or revert), `trial_period_s` (seconds a change waits for confirmation); with `listen = network:…` also `network` and `network_state` (`open`, or why the gateway does not listen, such as `interface_missing`); with `also-listen` these and `tailnet_state` (the same for Tailscale) |
| `config_get` | ― | `items`: per key, `key`, `label` (display name), `kind` (`server`, `client`), `type`, `value`, `default`, `source` (`default`, `system`, `user`, `file`, `command-line`), `restart`, `locked`, `choices`, `min`, `max` |
| `config_validate` | `changes` | `result`: `ok`, `errors` (key and reason), `warnings`, `restart` (whether a restart is needed), `changes` (keys with old and new values) |
| `config_set` | `changes`, `restart_ok` | Validates and writes. If a restart is needed and `restart_ok` is false, nothing is written and `code: restart_required` is returned. When a restart is needed, the gateway restarts after sending the response |
| `config_confirm` | ― | Confirms the pending change (`code: no_trial` if nothing is pending) |
| `config_revert` | ― | Cancels the pending change, restores the previous settings, and restarts |
| `enroll` | `admin`, `first`, `label` | Enrollment token. With `first`, the passkey is an administrator only if none is registered when the enrollment completes, and an earlier token issued this way is no longer valid |

`changes` looks like `[{"key":"ice-port","value":"8450"}, {"key":"allow-host","value":"a.example.net,b.example.net"}, {"key":"idle-warn","reset":true}]`
(values are strings; list values are comma-separated; `reset` restores the default). Error responses carry `error` (a message) and `code`
(`invalid`, `restart_required`, `busy`, `no_trial`, `not_writable`, `locked`).

Example:

```json
{"cmd":"config_set","by":"y2-remotectl","restart_ok":true,"changes":[{"key":"listen","value":"127.0.0.1:8450"}]}
{"result":{"ok":true,"restart":true,"changes":[{"key":"listen","old":"127.0.0.1:8443","new":"127.0.0.1:8450"}],"trial_seconds":120}}
```

## 4. Automatic revert unless confirmed

```
            config_set (needs restart, confirmed)
 [normal] ────────────────────────────────▶ [applying]
    ▲   write the file, save the previous contents, restart  │
    │                                                       │ start with the new settings
    │           cannot start (validation, listen, certificate) ├────────────────▶ restore and restart ─▶ [normal]
    │                                                       │ listening
    │                                                       ▼
    │   confirm (CLI, GUI, or a client logged in with the new settings)   [trial] (2 minutes by default)
    ├────────────────────────────────────────────────────── │
    │                                                       │ revert, or timeout
    └──────────────── restore and restart ◀────────────────┘
```

- The pending state is kept in `$XDG_STATE_HOME/y2-remote/settings-pending.json` (0600), together with the previous contents of the configuration file,
  the changed keys, and the deadline. If the gateway dies midway, it resumes the state when it starts again (and reverts before starting if the deadline has passed, or at the fifth crash within 10 minutes)
- The state file is tied to the path of the configuration file being written. A gateway started with a different configuration file
  (for example a test instance with `-config`) never touches someone else's pending change
- While a change is pending, other changes are refused (`code: busy`). Confirm or revert first
- The trial period can be changed with `-settings-trial` (default `2m`, 3 seconds to 30 minutes)
- If the previous settings cannot be written back (for example because the disk is full), the gateway keeps running with the new ones
  and tries again. The browser, the settings app and `y2-remotectl status` say so, and the new settings can still be kept
- If you edit the configuration file yourself while a change is pending, your file stays: the gateway does not write the previous contents
  over it, and the change is no longer pending. A running gateway keeps the settings it has until you restart it. This is recorded in the log and in `last` (`edited`),
  and the browser says so to admins
- The last result (confirmed or reverted, and why) is kept in `settings-last.json` and shown in `last` of `status`

### How the gateway restarts

- The gateway closes the connected sessions (clients see "the gateway is shutting down"), finishes writing the audit log, and then
  **re-executes itself in the same process** (execve). Because the PID does not change, the systemd user unit stays active and
  there is no `RestartSec` delay. Neither sudo nor `systemctl` is needed
- If re-executing fails (for example because the executable was removed), the gateway exits with status 75 and `Restart=always` of the user unit starts it again
- When the listen port changes, the allowed Origins are derived again from the new port (`https://<name>:<port>`, `http://localhost:<port>`).
  Passkeys are bound to the RP ID, so they do not need to be registered again unless the RP ID changes

### Reverting by hand

If the gateway is running, use `y2-remotectl config revert`. If it is not:

```sh
systemctl --user stop y2-remote-gateway.service
cat ~/.local/state/y2-remote/settings-pending.json   # backup holds the previous contents of the configuration file
y2-remotectl recover                                  # writes backup back to the file and removes the state file (no gateway needed)
systemctl --user start y2-remote-gateway.service
```

`recover` works only while the gateway is stopped, and only on the user settings file. If the gateway is started with
`-config FILE`, give the same file: `y2-remotectl recover --config FILE`.

## 5. Audit log

| Event | Contents |
|---|---|
| `settings_change` | `by`, `restart`, `changes` (key names with old and new values), `file` (the file written) |
| `settings_trial` | Listening with the new settings started. `deadline`, `changes` |
| `settings_confirm` | `by` (`y2-remotectl`, `y2-remote-settings`, `client`), `changes` |
| `settings_revert` | `reason` (`request`, `timeout`, `start_failed`), `by`, `changes`, `error` (why it could not start). `start_failed` is also used when the fifth crash within 10 minutes comes before the change is confirmed |
| `crash_limit` | The gateway crashed too often and does not start again, unless a pending change is reverted (`settings_revert` then follows). `crashes`, `minutes` |
| `settings_revert_failed` | The previous settings could not be written back (recorded once; the gateway tries again). `reason`, `error` |
| `settings_revert_skipped` | Not reverted, because the configuration file was edited after the change. `reason` (as above, or `start`: found when starting), `by`, `changes` |
| `prefs_changed` | The gesture settings of a passkey were saved (section 8). `credential`, `platform`, `changed` (the names of the settings that changed, not their values) |

Keys that contain secrets are marked so that their values are not recorded (none of the current keys contain secrets; certificates and keys are handled only as **paths**).

## 6. CLI (y2-remotectl)

```
y2-remotectl status [--json]
y2-remotectl config list [--json]
y2-remotectl config get <key> [--json]
y2-remotectl config set <key>=<value> … [--yes] [--json]
y2-remotectl config unset <key> … [--yes] [--json]
y2-remotectl config confirm
y2-remotectl config revert [--yes]
y2-remotectl recover [--config FILE] # restore the configuration file from before a pending change, while the gateway is not running
```

- For changes that need a restart, it shows that connected devices will be disconnected and that the change is reverted unless confirmed, and asks for confirmation (`--yes` skips it; required when not on a terminal)
- After the restart, it waits and shows whether the gateway started with the new settings (or could not start and was reverted)
- `--admin-socket` selects the admin socket (for testing)
- Human-readable output follows the environment's language (decided as in the GUI): English or Japanese. `--json` output is the same in every language.
  Translations are in `gateway/cmd/y2-remotectl/messages_ja.go`

Exit status: 0 success, 1 failure, 2 usage or invalid value, 3 cannot connect to the gateway, 4 cancelled at the confirmation prompt.

## 7. GUI (y2-remote-settings)

- A separate Python and GTK4 (libadwaita) application (no cgo in the gateway or the helper). It talks to the admin socket with the same messages as the CLI
  (and also checks the peer UID)
- Pages "Connection", "Authentication and certificates", "Session", "Device defaults" and "Clipboard" edit server settings and device defaults together; "Apply" validates before sending
- Changes that need a restart show a confirmation dialog; after the restart, the remaining time and "Keep These Settings" / "Revert" are shown
- When the gateway is not running, it says so and shows how to start it (`systemctl --user start y2-remote-gateway.service`)
- "Set Up y2-remote" there, or `y2-remote-settings --guide`, opens a guide for the first setup. It uses `tailscale status`, `y2-remote-gateway networks --json`
  and `y2-remote-gateway doctor --json` to see what is missing. It recommends a separate (headless) session if you also want to use the computer when you are not in
  front of it, and your usual desktop if not. Up to "Write and Start" it changes nothing; it only keeps your answers in `$XDG_STATE_HOME/y2-remote/guide.json`
  (`~/.local/state` by default) so that you can close it and go on later, and removes them once there is an enrollment URL. Then it writes `gateway.conf` and the helper's `seat0.conf`
  drop-in (lines with other keys stay, and the files that were there are kept with `.<date>.old` at the end of their names), enables the two user services, and shows
  the enrollment URL as a QR code. It does not go on while a change of the settings waits for confirmation, or while Tailscale Funnel publishes
  the gateway or port 443; if the gateway does not start with the settings that were shown, it stops the services again and says which ones differ. Commands that need root are only shown, with what they change and how to undo it. "Look for the Cause"
  shows what `y2-remote-gateway doctor` finds. While a gateway is running, it changes no settings and only adds devices
- `io.github.jyz002xyz.Y2RemoteSettings.desktop` is installed so that it can be started from the application list
- The language follows the environment (`LANGUAGE`, `LC_ALL`, `LC_MESSAGES`, `LANG`, as in gettext): Japanese for a Japanese locale, otherwise English.
  Translations use gettext (`settings-gui/po/ja.po`, installed as `/usr/share/locale/ja/LC_MESSAGES/y2-remote-settings.mo`); untranslated text is shown in English

## 8. Client

- After login, `/api/session` carries `client_defaults`, which are used for anything not stored on the device
- UI language: the choice made on the device ("Language" in the Settings tab of the HUD panel, stored per device), then the server default `client-language`,
  then the browser language (Japanese if it is Japanese, otherwise English). The login page, which has no session yet, uses the device choice or the
  browser language. Translations are in `web/i18n/ja.js`; untranslated text, and gateway messages that contain values, are shown in English
- A client that logs in with the new settings during the trial **with an admin passkey** receives `settings_trial` (deadline and remaining time)
  and shows a bar with "Keep these settings" and "Revert". The buttons send `POST /api/settings/confirm` or `/api/settings/revert`
  (login with an admin passkey, an exact Origin match, and JSON are required). Non-admin devices see no bar, and the API refuses them (403).
  After a change of `rp-id` the existing passkeys do not work, so confirm it with `y2-remotectl` or the settings app at the host
- Notebook layout: when the screen is split in two, top and bottom, the video goes in the top part, and the bottom part holds the HUD bar,
  the client's own keyboard and a trackpad. It turns on by itself when the browser reports two viewport segments one above the other
  (a folded dual-screen device; the Viewport Segments API, behind a feature flag in some browsers), or with "Notebook" in the Settings tab
  (stored per device; "Video share" sets the most the video's part may take of the height: the part is no higher than the
  video at the host screen's aspect, and the rest goes to the keyboard and the trackpad). In portrait the bottom part uses
  the whole width (the side safe areas are at the top of the screen), and the trackpad reaches into the margin of the
  home indicator except about 22px at the bottom
  - The keyboard follows the host's platform and keyboard layout (us / jp), including the function keys and the keys for switching the input
    method. A key is sent when the finger lifts; Backspace, the arrows and the like repeat while held. The modifiers work as in the key row
    (a tap applies once, two taps lock, a long press sends the modifier alone). The ⌨ key switches to the device's own software keyboard
    (for Japanese and other input with the device's IME); ⇄⌨ at the start of the key row above that keyboard switches back
    - The "Keyboard" button of the HUD opens the one used last on this device, this keyboard or the device's (at first the
      device's), and closes the one that is open. It is the same switch as "Keyboard + trackpad" in the Settings tab. Where the
      window is too low for this keyboard (a phone held sideways), the button opens the device's. On two screens, this
      keyboard also returns by itself when the device's closes; closed with the button, it stays away until it is opened
      or the device is unfolded and folded again
    - "Open by itself" next to it (off by default, stored per device; shown when the host can say it: Linux with IBus, not with
      `helper-trust = low`): this keyboard opens when your tap on the video puts a text field of the host in focus, and closes
      a moment after no text field has it. It waits until your fingers are off the screen, and long enough for a double tap.
      For 0.4 seconds after it opened or closed by itself, taps do nothing: they were aimed at what was there before. The
      same goes for other changes that move the keys or the buttons by themselves, such as the clipboard row (in all, for
      about half of the time at most).
      What you opened with the button stays open; closed with the button, it stays closed until you go to another field.
      A key of a physical keyboard closes it and keeps it closed until you open it yourself. The device's own
      keyboard cannot open this way: browsers on a phone allow that only during the tap itself
    - The rows from the digits to Z are staggered as on a real keyboard (each 15 keys wide; A a quarter of a key right of Q,
      Z half a key right of A), and F and J carry a mark, so that the fingers find the home position. On jp, Enter is one key
      over two rows. (In a narrow window this is so with "Full keyboard" only)
    - "Keys" in the Settings tab chooses the keys. By default the special keys are where a Mac has them: Tab left of Q, Shift left of
      Z, and Fn, Control or Caps Lock, Option (Alt) and Command (Windows, Super) left of Space. "Mac, as the host's layout" has Control
      left of A with the Japanese layout (jp) and Caps Lock with the English one (us); "Mac (Japanese)" and "Mac (English)" always have
      the one or the other. What the letter and symbol keys type and say is always as the host's layout. In a wide window all keys are
      there. In a narrow one the letters are big: the digits stay, Esc and the arrows are in the top row, and the other symbols are
      behind #+=. Fn shows Home, End, Page Up and Page Down on the arrows, Insert, and the keys for the input source. In a wide window
      Backspace is Delete then, and I is Insert; in a narrow one Fn shows F1 to F12 and the volume, too, and Delete is at the right of
      the top row on the other pages. A tap on Fn or #+= keeps its page until the next tap; held while another finger types, or slid
      to a key, the page goes back. Words cannot be typed with a slide on the Fn page. "Full keyboard" is the keyboard of earlier
      versions; the key left of its A is a second Ctrl
    - "Special keys…" in the Settings tab changes what the special keys of this keyboard do: one press swaps Control and Caps Lock, or
      Option (Alt) and Command (Windows, Super), and each of Caps Lock, Control, Option, Command, Esc and Tab can be any of the others or
      nothing. The keys then say what they do. A key that you would lose this way (all but Caps Lock) moves to the place that is free, so
      that every one of them stays on the keyboard. "Full keyboard" and "Big keys" have no Caps Lock: a key that would be only at its
      place stays where it is there, and the panel says which; the rest of your choice applies. The choice
      is kept on the device, one for each operating system of the host, and "Back to the defaults" undoes it. It does not change the key row, a physical keyboard or anything on the host. The page cannot
      know whether Caps Lock is on at the host, and so does not show it. If this keyboard may have left it on, a notice says so when a
      password field or the lock screen comes, or when you press it there. The page only counts the presses of this keyboard: the notice can
      be missing or wrong. Press Caps Lock again before you choose keys without it
    - The touch bar: the strip above the keys shows buttons with pictures while it has no words to suggest. It shows the first of these that
      applies: F1 to F12 on the Fn page (in a wide window with the keys of a Mac); in a password field and the like (below) a trackpad with "Left"
      and "Right", or nothing if there is a trackpad under the keys; "Left"
      and "Right" after a slide on the keys (without a trackpad under the keys with ⌨, and on the Fn page as well); the candidates of the
      Japanese input or the suggested words; while the key input field has the cursor the trackpad again, if there is none under the keys;
      otherwise the buttons that
      you chose (at first copy, paste, previous app, all windows, play or pause, and the volume) and your own buttons, which then are not
      under the bar. After something was probably selected with this keyboard, and after dragging, copy, paste and cut come first. In a wide
      window with the keys of a Mac, Esc is at its left end; the keys then have no row for Esc, F1 to F12, mute, the volume and play.
      Slide on the volume, or tap − or +. "PC" marks what acts on the sound of the host, not on what you hear on the device. Swipe
      the bar sideways when not all buttons fit
      - Letting go outside of a button presses nothing. When other buttons come, the bar takes no touch for 0.4 seconds, and after words it
        is empty for a moment first (0.5 seconds after Japanese, 1.2 after English)
      - A modifier tapped once goes with Esc, F1 to F12 and your own buttons (Alt, then F4), but not with the buttons with pictures. One
        that is locked (tapped twice) goes with all of them
      - In a password field, on a lock screen, and while the page does not know what the host shows, it has no buttons but Esc and F1 to
        F12: none for the sound and none of your own. Without a trackpad below the keys, there is one for the pointer, with "Left" and "Right". On Windows the page may not know for long. To use your own buttons then, close the
        keyboard or switch the touch bar off. With `helper-trust = low`, the buttons for the previous app and all windows are not there
      - The buttons press shortcuts of the host: copy is Ctrl+Insert on Linux and Windows, because Ctrl+C ends the program in a
        terminal window. In most terminals on Linux, paste (Ctrl+V) and cut (Ctrl+X) do not work, and undo (Ctrl+Z) and redo stop the
        program for the time being. With a macOS host there is no button for play or pause. "Previous app" and "All windows"
        open the host's own views; the page does not learn what is open
      - "Buttons…" in the Settings tab: what is in it, in which order, and whether it is there. Without it, the strip is as in earlier
        versions, and Esc and F1 to F12 have their row. Without a trackpad below the keys, the one for the pointer and the buttons after a
        slide on the keys still come there. Kept on the device
    - Big keys: "Big keys" there, or A+ / A− at the right of the suggestion strip (A− goes back to the
      keys before): ten to a row, in five rows, on four pages (letters; 123: digits and symbols; #+=: the other symbols
      and Home, End and the like; Fn: F1 to F12, the input source and the volume). Esc, Tab, the modifiers,
      the arrows and Backspace stay in the top row of every page, and Shift, the page keys, Space, the punctuation and Enter
      (one key over the last two rows) in their places; a modifier
      stays on when the page changes (Ctrl, 123, 1 is Ctrl+1). A page stays until another is chosen; a finger that slides
      from a page key to a key and lifts there types that one key and returns. Symbols are sent as the keys of the host's
      layout. With the Japanese input on no key moves: , . and - type 、 。 and the long vowel mark, and 「」 are on 123. ⌨ and
      12 (while the Japanese input is on) are in the suggestion strip, left of A−. The choice is kept on the device, one for
      windows narrower than 600 px and one for wider ones (a folding phone has both); until one of them is chosen, it
      follows the other
  - The trackpad moves the pointer by how far the fingers slide. One finger: tap = left click, tap then touch again and slide = drag;
    two fingers: tap = right click, slide = scroll; three fingers: slide = drag, tap = middle click; four fingers: swipe left, right or
    up = the host's shortcut for switching desktops or showing the windows. Three fingers that touch the keyboard at once act on the
    trackpad instead of typing
  - The keys are a trackpad, too. "Slide on the keys" in the Settings tab says what a slide there does (kept on the device):
    - "Moves the pointer" (the default): a finger that slides 16 px or more from a key moves the pointer, and the key is not sent. While you
      type it takes 28 px, so that a finger that slips is not taken for a slide. After a slide of 40 px or more the keys stay pale: a tap on
      them then clicks, and another one at the same place within 0.35 seconds makes it a double click. After the click the keys type again, so
      that you can click into a field and type. When the time runs out, a frame around the keys lights up for a moment. "Then taps click for" says how long the keys wait for that tap: 1.2, 2.5 (the default) or 5 seconds, or until you
      press ⌨, also after clicks. (Where the window is too low for the button ⌨, it is 2.5 seconds then; if it gets too low while the keys wait, they type again at once.) With the other choices, a click
      somewhere else, on the video for example, ends the time, too. Meanwhile the strip above the keys (or the trackpad below them, if you have one) shows the buttons "Left" and "Right", ⌨ (back to typing at once) and a
      line for the time left. "Left" and "Right" stay a moment longer after a click, until you type; hold "Left" and slide with another finger
      to drag. While a finger rests on the keys after its slide, a tap of another finger on the keys clicks, too. Two fingers scroll. Hold a key for half a second and then slide 28 px or more to drag. On the 12 keys a slide is a flick; hold Space there,
      and the keys are the trackpad while you hold it. Page keys (123 and so on), a key that is repeating, and a mouse do not move the pointer.
      The keys only type, and a slip does nothing, in a password field, on a lock screen, in the key-input field, and while a modifier
      (Shift, Ctrl …) is on. When one of these begins, the time for a click ends, and "Left" and "Right" are let go and go away. To move the pointer then: in a password field, on a lock screen and in the key-input
      field, the strip above the keys is a trackpad with "Left" and "Right" at its right end. Slide on it; a tap there does not click, as it may be
      a finger that slipped off the keys. For the same reason "Left" and "Right" do nothing for 1.5 seconds after a key, unless you slid 40 px or more on the strip since; with a modifier on (for a click with Ctrl, for example) and
      in the key-input field, hold Space, and the keys are the trackpad. If you chose a trackpad below the keys, use that one
    - "Types English words": swipe typing, below. While Space is held, the keys are the trackpad: the finger on Space moves the pointer,
      and other fingers tap, slide and scroll as above, in a password field and with a modifier on, too. Space does not repeat then
  - "Trackpad" in the Settings tab says what is under the keys. "None, taller keys" (the default): nothing, and the keys are taller; you move the
    pointer on the keys, and where they only type, as above. Where the keys have their full height already and there is room for a whole trackpad
    (a folding phone that stands half open), it stays. "Low bar" leaves a bar on which a tap always clicks, and makes
    the keys taller or the video larger. "Full height" is as in older versions. What you chose in an earlier version stays
  - Word suggestions: the strip between the HUD bar and the keyboard shows up to three English words for the word typed
    on the own keyboard (corrections of typing mistakes and completions). Tapping one sends Backspace for each character
    of the typed word, then the word and a space; nothing is corrected by itself. EN at the left of the strip turns
    them off (for a Japanese input method on the host). The strip is empty, and the typed word forgotten, while the
    host reports a password field, the lock screen or an unknown scene, while the key-input field or the iOS keyboard
    has the focus, and while a modifier is on; any other input (the trackpad, the video, the key row, a physical
    keyboard, the arrows) ends the word, as the caret may have moved
  - Swipe typing: with "Slide on the keys" set to "Types English words" and EN on, draw one finger over the letters of a word on the QWERTY keys (a line shows its path) and
    lift it: the likeliest word of the same dictionary is typed, and the strip shows up to three others; tapping one
    replaces it. The space before the next word comes with the next swipe. A finger that moves less than 0.8 keys (or
    24 px), or lifts within 0.1 s, types its key as before; a second finger on the keyboard ends the swipe. It works
    while the word suggestions do (see above), so not in a password field nor with a modifier on (Shift included), and
    not in Japanese. Swipes start on letters only (Space, Backspace, the arrows and the modifiers keep their long
    press). The path stays in the page. `scripts/dict-en/swipe-eval.sh` measures how often the word is found
  - The dictionary (web/dict/en.*.txt; SCOWL and Google Books Ngram counts, see NOTICE; scripts/dict-en/build.sh) is
    served from `/dict/` for a session. The gateway serves a file there only when its name carries the start of its
    content's SHA-256, so a new dictionary needs no new gateway, and the browser keeps it for a year (the other files
    stay `no-store`). Nothing typed is sent anywhere for the suggestions
  - "Learn words" in the Settings tab (off by default) counts the words finished on the own keyboard (letters and
    apostrophes, up to 1000 words, the least used dropped first) in the device's localStorage; a word not in the
    dictionary is suggested after two uses. Nothing of it goes to the gateway or the diagnostics. "Forget learned words"
    removes them; logging out does not. Words are counted only once the line reads as a sentence: when a word is followed
    by a punctuation mark and a space (such as `, `). The words before that wait, and are dropped at Enter, Tab or another
    break. A word next to a digit or a symbol is not counted, nor one with a punctuation mark not followed by a space.
    This is for passwords and passphrases typed where the host cannot tell (such as `sudo` in a terminal). One that itself
    contains a punctuation mark and a space, or that follows a sentence on the same line, can still be counted, so use
    the key-input field for those. Leave the setting off on a device that others use
  - Japanese input: the key at the bottom left of the own keyboard switches between Japanese (あ) and the keys as they are
    (EN; the default, kept on the device). In Japanese, letters typed in romaji make a reading (nn, n' and n before a
    consonant: ん; a doubled consonant: っ; `-` `,` `.`: ー、。), and the strip shows the reading and its candidates in
    place of the word suggestions. Tapping a candidate, or Enter for the selected one (Space selects the next, … shows
    three more), sends it as text; a candidate that covers only the first word (dotted) leaves the rest of the reading to
    convert. Backspace takes back one character, Esc drops the reading. Another key of the own keyboard, or input from
    elsewhere (the trackpad, the video, the key row), sends the selected candidate first. Nothing reaches the host before
    a candidate is sent; the host's input method is not used (leave it in alphanumeric mode)
  - Phrases: while there is a reading, ← and → (on both keyboards) move the end of its first phrase by one character; the
    strip shows it as `|`, the candidates are for the characters before it, and sending one leaves the rest to convert.
    ↓ and ↑ select the next and the previous candidate. When something else sends the text (another key, the trackpad),
    the rest goes with it, converted. Typing or Backspace gives the phrases back to the gateway. Without a reading the
    arrows go to the host as before
  - With "Learn words" on, the text chosen for a reading in hiragana is counted too (up to 1000 pairs of a reading and a
    text, the least used dropped first), in the device's localStorage only, and comes first for that reading the next
    time. Nothing is learned while the Japanese input is stopped (below). "Forget learned words" removes these too
  - 12-key layout (flick): with Japanese on, the 12 key next to ⌨ switches to four rows of kana keys (あかさたなはまやらわ,
    the punctuation key, ゛゜小), in the height of the QWERTY keys; ABC switches back. The choice is kept on the device. A
    kana key types its first kana when tapped, and the others when the finger moves 20 px or more left, up, right or
    down before it lifts (the larger movement decides); a cross over the key shows the kana, the one the finger points
    to marked. ゛゜小 changes the kana before it in turn (か → が, は → ば → ぱ, つ → っ → づ); Backspace takes back the last
    change. The kana go into the reading and are converted, chosen and sent as above (Space, Enter, Backspace and Esc
    are on the 12 keys too). While the Japanese input is stopped (below), the QWERTY keys are shown
  - The Japanese input stops, the reading being dropped without sending anything, while the host reports a password
    field, the lock screen or an unknown scene, while the key-input field or the iOS keyboard has the focus, while a
    modifier other than Shift is on, and when the gateway has no dictionary (the keys then go as they are)
  - The conversion runs in the gateway (`POST /api/conv`, a session and the exact Origin required; a reading of at most
    64 printable characters; at most 30 requests a second per session, bursts of 60). The reading and the candidates are
    neither logged, audited, put in the diagnostics nor kept. The dictionary (web/dict/ja.*.bin, about 16 MB; converted
    from the Mozc dictionary files, see NOTICE; scripts/dict-ja/build.sh) is read by the gateway at the first
    conversion (under a second, about 70 MiB of memory), only when its name carries the start of its content's SHA-256;
    it is not served to the browser. `/api/session` carries `conv: true` when a dictionary is there
- Your own buttons: "Buttons…" in the Settings tab puts up to eight buttons for shortcuts under the bar's buttons, one set for each
  operating system of the host, kept on this device. Start from an example (copy, close the window, lock the screen, ...) or choose the
  modifiers and a key (letters, digits, F1 to F12, the arrows, Enter and the like, or the modifiers alone), and give it a name if you
  like; the button then shows its keys in small letters below the name. A press sends the keys to the host as the key row does, with the modifiers that are on in the key row. The page does not ask
  before it sends a shortcut that closes or logs out something: whether the host asks is up to the host. Without any, the bar is as before
- Gestures: "Gestures…" in the Settings tab chooses what some gestures do. What one and two fingers do (click, drag, right click,
  scroll, zoom) cannot be changed, so no choice leaves a device without a click
  - Long press on the video: right click (the default), middle click or nothing
  - Three-finger tap, and four fingers left, right, up and down on the trackpad of the notebook layout: right click, middle click,
    previous or next desktop, show the windows, open the keyboard, open or close the panel, reset the zoom, or nothing. The defaults
    are a middle click, the previous and next desktop, the windows, and nothing
  - Speed of the pointer (on the trackpad) and of scrolling: 0.5 to 3 times. Windows narrower than 600 px and wider ones have their own
  - Scroll direction: as the host's own setting (the default), or reversed
  - A change is used at once and saved by itself. The gateway keeps the choices for the passkey used to log in, one set for each
    operating system of the host (`prefs/<rp-id>.json` in its state directory, 0600; only what differs from the defaults), so every
    browser that logs in with the same passkey gets them the next time it connects. Deleting the passkey deletes them. They are read
    and saved with `GET` and `POST /api/prefs`; only values from the lists above are accepted
- Page version: `/api/session` carries `web_version`, a short fingerprint of the content of the web files the gateway serves
  (also logged at start as `web files ... web_version=`). The Status tab shows the version the page was loaded with ("Page").
  Reconnecting does not load the page again, so each later connection asks again; when the server's files changed, the row
  shows both versions and a notice asks for a reload
- Input diagnostics: "Save diagnostics" in the Status tab sends the last 30 keyboard and input events to the gateway, with a note of up
  to 200 characters if you write one beside the button (its words are kept, in one line: no passwords)
  (`POST /api/diag`), which keeps them in `diag.jsonl` next to the audit log (at most 30 saves and 256 KiB, the oldest dropped
  first; 0600 on Linux and macOS; on Windows readable by the gateway's account, SYSTEM and administrators). Kept: the kind,
  `code` (for keys that enter characters only whether it is a letter, a digit, a symbol or another one), the key's name only for named keys (Shift, Process), the IME flags, the input type, how many characters an event
  carried, what the client did with it, and the page's and server's web versions. Never kept: typed characters, inserted
  text, clipboard content. Events in the key-input field or during a secure scene keep only their kind, and several in a
  row are kept as one, so that they do not give the length of what was entered. The save also
  keeps the page's geometry (sizes and states only): the window and visual viewport sizes, the height the on-screen
  keyboard is taken to cover, the viewport segments, the posture and orientation, the notebook layout's source, the
  HUD's layout, which kind of element has the focus, and the rectangles of the video, the bar, the suggestion strip,
  the keyboard, the trackpad and the key row; once as it is now and once as it was the last time the iOS keyboard was
  open. The last 20 steps of connecting are kept too, under their technical names (`signaling`, `signaling_open`,
  `signaling_closed`, then WebRTC's `connecting`, `connected`, `disconnected`, `failed` …), because the page itself shows
  them in plain words. After a slide on the keys of the page's own keyboard, the kind of the first three touches is kept as well (a click, a
  key, Backspace, "Left", "Right" or ⌨; never which key) with the time since the slide in steps of 100 ms and the time chosen under "Then
  taps click for", the last 30 of them, to see whether that time is right (the second click of a double click is told apart). Nothing of it
  is kept in a password field or on a lock screen that the host has recognized, in the key-input field or while a modifier is on. A password that you type
  in a terminal is not recognized: of it, up to three such touches after each slide can be kept. Pressing the button does not take the focus from the
  input field. Only the field for the note is left half a second after it was saved, unless you go on there: what you type then goes to the host
- Practice: "Log in and practice first" on the login page, or "Practice" in the Settings tab (address `/practice`), opens the same page with a
  computer that exists only in the browser. It has seven short exercises for the fingers or the mouse, and for the keyboard. No clicks,
  keys or text reach the host's desktop, and another device that is connected stays connected (opening it from the Settings tab ends the
  connection of this one). The gateway still does what it does for the page itself: it converts Japanese input and saves settings. The
  settings are the same as usual, so what you change there stays; words typed there are not learned, and learned words cannot be forgotten there
- Values stored on a device (localStorage) are per Origin. After the listen port changes, the new URL has no stored values, so the server defaults apply
- Session cookies are not separated by port, but sessions are lost when the gateway restarts, so you log in again with your passkey at the new URL
  (passkeys are bound to the RP ID, so they do not need to be registered again unless the RP ID changes)

## 9. Tests

- To try it by hand: `./scripts/try-settings-gui.sh` creates a temporary directory and a temporary gateway (loopback only, port 18800, with its own
  sockets and configuration file, separate from the resident one), opens the GUI, and prints CLI commands to try. Closing the GUI or pressing Ctrl+C
  cleans everything up. Without a display, `--no-gui` runs everything up to the point of starting the GUI (tested by `scripts/test-try-settings-gui.sh`)

- Unit tests: `gateway/internal/settings` (validation, writing, confirm, revert, timeout, start failure, handling the state at startup, audit log),
  `gateway/internal/admin` (requests and responses), `gateway/internal/server` (confirm/revert API, live changes), `ipc/conffile` (line editing),
  and `settings-gui/tests` (the parts of the GUI that do not depend on GTK)
- `scripts/test-settings.sh`: starts a gateway with a temporary directory and a separate port and socket, and uses `y2-remotectl` to check
  live changes, rejected changes, a port change and confirmation, timeout revert, revert on request, immediate revert when the gateway cannot start,
  `recover`, and the audit log. If `gtk4-broadwayd` is available, it also drives the GUI (on broadway, without a display)
- `scripts/test-settings-chrome.sh`: with headless Chrome, checks that after a port change the new URL accepts the existing passkey without
  re-registration, uses the server defaults, and that "Keep these settings" in the bar confirms the change
