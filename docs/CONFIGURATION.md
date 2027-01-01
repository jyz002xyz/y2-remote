# Configuration and usage

[日本語版](CONFIGURATION.ja.md)

The names used in this document (`host1.rd.example.net`, `host1.tailnet-example.ts.net`, etc.) are placeholders. Replace them with the names in your environment.
When installed from a package, the command is `y2-remote-gateway` and the helper is `/usr/libexec/y2-remote/helper-linux`.
When running from source, they are `./bin/gateway` and `./bin/helper-linux`.

## 1. Configuration files

To change settings while the gateway is running, use `y2-remotectl` (CLI) or `y2-remote-settings` (GUI) instead of editing the files: they validate the values, keep an audit record, and revert a change that needs a restart unless it is confirmed. See [SETTINGS.md](SETTINGS.md).

The gateway (`gateway`) and the helper (`helper`) each read their configuration in the following order. Later sources override earlier ones.

1. System configuration: `/etc/y2-remote/gateway.conf`, `/etc/y2-remote/helper.conf` (the package installs fully commented-out samples)
2. Per-user configuration: `~/.config/y2-remote/gateway.conf`, `~/.config/y2-remote/helper.conf` (under `$XDG_CONFIG_HOME` if it is set)
3. Command-line flags

- The paths above are for Linux. On macOS and Windows the default locations of the configuration, credentials, audit
  log and sockets differ (`$XDG_*` still overrides them on every operating system); see
  [PLATFORMS.md, section 3](PLATFORMS.md#3-gateway-differences-between-operating-systems)
- With `-config <path>`, only that file is read instead of 1 and 2. `-config none` reads no configuration file (for testing)
- The format is one `key = value` per line. Keys are the flag names (without the leading `-`). Lines starting with `#` and empty lines are ignored.
  A `#` later in a line does not start a comment: it becomes part of the value.
  The whole value may be enclosed in `"…"`. Keys that can be given multiple times (`allow-host`) are repeated on separate lines; for these, a later file adds to the earlier one instead of overriding it
- Startup is refused (exit code 78; the user unit does not restart) in these cases: an unknown key, an invalid value, a line not in `key = value` form,
  a file writable by anyone other than its owner (fix with `chmod go-w`), a file owned by neither root nor yourself, or a value that the gateway
  cannot use (a `listen` address that is not allowed, a mistake in `rp-id`, `allow-host` or `allow-network`, or an `idle-timeout` that is too short, for example).
  If something is missing that may come back (Tailscale is not connected, a certificate cannot be read, or the place in `audit-log`, `cred-dir` or `web` cannot be used, for example), the gateway ends with exit code 1, and the user unit tries again and again.
  In both cases, look for `refusing to start` or `cannot start` in the log. `y2-remote-gateway check-config` finds such mistakes before you restart the gateway
- After a crash, the user units start the gateway again within 1 to 10 seconds, and the helper after 5 seconds. One that crashes 5 times within 10 minutes is not started
  again (exit code 78; the log says so). Look in the log for the cause, then run `systemctl --user start y2-remote-gateway.service` (or `y2-remote-helper.service`).
  A service that you stopped yourself is not started again. If a change of the settings is still waiting to be confirmed after the fifth crash, the gateway goes back to the settings before it and starts once more; it stays stopped if it cannot go back.
  When the gateway was started again, every device has to log in again. When only the helper was, the devices that are logged in get the screen, input and clipboard back without a new login, and the sound, too, if it was on.
  If the sharing had been stopped on the host, it stays stopped in both cases, until someone presses "Reconnect" on a device
- The files that were read are shown in the "configuration files" line of the startup log
- If the directory holding a file that was read is writable by others (for example a `~/.config/y2-remote` made by hand with umask 002), startup continues but the log has a "configuration file directory is not private" warning; fix it with `chmod go-w`. When the gateway itself writes the file (the settings feature), it makes the directory 0700 (removes group and other permissions) and refuses to write through a symbolic link
- `y2-remote-gateway check-config [flags]` reads the configuration files and flags as the gateway would and prints, as JSON, the settings that would take effect (with `tailscale` resolved, and the effective TLS files, ICE address, allowed Origins and idle timing), and what a logged-in client receives (`effective.client`: the keyboard layout and the device defaults). It also reads the TLS certificate. It does not listen or touch the running gateway; the exit code is 0 if the gateway could start with these settings. It does not try whether it can write to `audit-log` and `cred-dir`
- Windows: the service's account can write `%ProgramData%\y2-remote\gateway.conf`. When you run `gateway.exe` yourself, `check-config` and `doctor` open only files on a drive of this computer that such a file names, without following links, and the gateway does not start with it. Start the service instead, or give a file of your own with `-config`

### Gateway keys

| Key | Default | Description |
|---|---|---|
| `listen` | `127.0.0.1:8443` | Listen address. `IP:port` on loopback or in the Tailscale address range. Writing `tailscale:8443` uses the address from `tailscale ip -4` at startup. TLS is required for anything other than loopback. `network:8443` listens on the VPN or LAN given by `allow-network` |
| `ice-ip` | IP of `listen` | IP used for WebRTC (ICE). `tailscale` can be written. With `listen = network:…` leave it out, or write `network` |
| `also-listen` | none | `network`: with `listen` on Tailscale, listen on the network of `allow-network` too ([Over the LAN at home](#over-the-lan-at-home-over-tailscale-elsewhere)). Linux only. Can be changed only in the settings file or with a flag |
| `allow-network` | none | The network to listen on with `listen = network:…` or `also-listen = network`: a VPN as its address range and interface, such as `10.8.0.0/24 if:wg0` ([Your own VPN](#your-own-vpn-wireguard)), or a LAN as the line printed by `y2-remote-gateway networks` ([Your own LAN](#your-own-lan-wi-fi-or-wired)). Only one; Linux only. Without it, the gateway listens only on loopback or Tailscale. Can be changed only in the settings file or with a flag |
| `ice-port` | `8444` | ICE port (UDP and TCP) |
| `rp-id` | `localhost` | WebAuthn RP ID |
| `rp-name` | `y2-remote` | WebAuthn RP display name |
| `allow-host` | none | Host name to accept in addition to the listen address and `localhost` (repeatable). Allowed Origins are derived from it: `https://<name>` in the serve setup, `https://<name>:<port>` with direct TLS |
| `tls-cert`・`tls-key` | `/etc/y2-remote/tls/fullchain.pem`・`privkey.pem` | TLS certificate and private key. Always used when listening on anything other than loopback (on loopback, only when given explicitly). Reloaded automatically when renewed |
| `host-layout` | not set (`us`) | Host keyboard layout (`us`, `jp`). Used to convert characters into keys in the key-input field, and to decide which keys are sent as characters. When not set, the layout helper-linux finds on the host is used (`us` if none). When set and different from the host's, a warning is logged and shown in the client ([ARCHITECTURE.md](ARCHITECTURE.md) "Host keyboard layout") |
| `helper-trust` | `normal` | `low` is for a helper that runs in another machine and may be taken over by what runs there, such as a virtual machine used to open untrusted files. The gateway then takes less from it: text and images copied on the host reach a device's clipboard only after a tap, also in Chrome, and only if they arrive soon after it (10 seconds, more for large images); text that the helper wants to show, such as file names, is not shown in notices; and the keyboard layout it reports is not used, so `host-layout` has to be set. What you see and what you type still go through that machine: do not type passwords there that it must not learn. In the audit log, the numbers of keys and texts typed are still those that the helper reports |
| `idle-timeout`・`idle-warn` | `30m`・`1m` | Time until an idle connection is closed (`0` disables it; minimum `4s`), and how long before that the client is warned (capped at half of `idle-timeout`) |
| `client-low-latency`・`client-cursor-local`・`client-hud-details`・`client-text-method`・`client-language` | `true`・`true`・`false`・`ibus`・`auto` | Defaults for per-device settings (low-latency playback, drawing the host cursor on the client, keeping the HUD details open, committed-text input method, UI language: `auto`, `en` or `ja`). A value changed on a device takes precedence on that device ([SETTINGS.md](SETTINGS.md)) |
| `sound` | `true` | Whether a device may listen to what the host plays (Linux). Nothing is recorded until sound is switched on on the device ([Sound](ARCHITECTURE.md#sound)). Always off with `helper-trust = low` |
| `shell`・`shell-when-locked` | `false`・`false` | Experiment (Linux): whether passkeys that you allowed to may open a terminal on the host, and whether also while the desktop is locked or nobody is logged in to it. Needs the service `y2-remote-shell.service` ([TERMINAL.md](TERMINAL.md)). Its socket is `shell.sock` next to `admin.sock` (`shell-socket`) |
| `clipboard-to-host`・`clipboard-to-client` | `text,image,file` | Clipboard sharing: the kinds a device may send to the host, and receive from the host. A comma-separated list of `text`, `image`, `file`, or `none` to turn the direction off (an empty value is refused; write `none`). A device can only restrict further ([CLIPBOARD.md](CLIPBOARD.md)) |
| `clipboard-max-text`・`clipboard-max-image`・`clipboard-max-file` | `1MiB`・`32MiB`・`256MiB` | Largest text (`1KiB`–`16MiB`), image (`64KiB`–`256MiB`) and file (`1MiB`–`4GiB`). Sizes are an integer with `B`, `KiB`, `MiB` or `GiB` (no unit: bytes) |
| `clipboard-max-files`・`clipboard-max-total` | `20`・`1GiB` | Most files per transfer (1–100), and most bytes per transfer, all files together (`1MiB`–`16GiB`) |
| `clipboard-rate` | `8MiB/s` | Transfer rate of clipboard content (`256KiB/s`–`100MiB/s`; `/s` may be left out) |
| `settings-trial` | `2m` | When a setting that needs a restart is changed while running, how long to wait for confirmation before reverting (3 seconds to 30 minutes) |
| `cred-dir` | `~/.config/y2-remote/credentials` | Location of credentials |
| `audit-log` | `~/.local/state/y2-remote/audit.log` | Audit log. At 16 MiB it is renamed to `audit.log.1` (replacing the older one) and a new one is started |
| `web` | `/usr/share/y2-remote/web` (`web` from source) | Static client |
| `socket`・`admin-socket` | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`・`admin.sock` | IPC with the helper, and the admin socket |
| `debug` | `false` | Debug logging (input contents are not written) |

For development only, the gateway also takes the flag `-dev-selftest`, which lets the client run its built-in selftests (`#selftest` in the URL). It can be given only on the command line (startup is refused if it appears in a configuration file) and should not be used on a gateway you actually use.

### Helper keys

| Key | Default | Description |
|---|---|---|
| `capture` | `auto` | `auto` (virtual monitor if there is no physical monitor), `monitor`, `virtual`. The user unit starts the helper with `-capture auto`, which takes precedence: to use another value, change `ExecStart` in a drop-in (`own-config.conf` below does so: with it, the value in `helper.conf` counts) |
| `virtual-size` | `1280x720` | Size of the virtual monitor, unless the device asks for its own ([The size of the screen](ARCHITECTURE.md#the-size-of-the-screen)) |
| `monitor` | primary monitor | Connector name of the physical monitor (e.g. `eDP-1`) |
| `fps`・`bitrate`・`max-width` | `30`・`4000`・`0` | Video fps, x264enc target bitrate (kbps), width to scale down to |
| `encoder` | `auto` | `auto` (VA-API if available, otherwise x264enc), `va`, `x264` |
| `cursor` | `auto` | `auto` (drawn on the client if y2-capture is available), `embedded` (drawn into the video; y2-capture is not used then, so there is no sound either) |
| `text-method` | `auto` | How committed text is entered: `auto`, `ibus`, `clipboard` |
| `paste-keys` | `ctrl+v` | Paste keys for the clipboard method |
| `sound` | `true` | Whether the helper sends what the host plays when a device asks for it. `false` refuses it whatever the gateway asks for |
| `lock-after-use` | `off` | Lock a headless session when the last device has left: `off`, `headless` ([Locking after use](#locking-after-use)) |
| `capture-bin`・`gst` | `y2-capture` in the same directory as the helper・`gst-launch-1.0` (from `PATH`) | Executables |
| `socket`・`debug` | | Same as the gateway |

### Locking after use

With `lock-after-use = headless`, the helper locks a headless session one minute after the last device has left. You unlock it from the device
with your password. If a device comes back before that (you loaded the page again, or the phone changed networks), nothing is locked.

- When the helper is stopped or restarted while a device is connected, or in that minute, it locks at once. If it ended without locking (it
  crashed, for example), the session stays open until the helper runs again: that one locks it, at the latest a minute after it started, unless a device is still connected then.
  If you change `socket` while the session is still open in that way, lock it yourself: the helper does not look at what was left for another socket
- If you stop the sharing on the host while a device is connected (the stop button in the top bar), it locks a minute later, too
- If a lock is due but the helper does not start, because of a wrong setting or because it crashed 5 times within 10 minutes, it locks before
  it ends. If that fails (GNOME does not answer, for example), the session stays open until you start the helper yourself
- **The desktop in front of the machine is never locked**: GNOME does not share that one while it is locked, so nobody could connect until
  someone had unlocked it at the machine. Lock it yourself, or let GNOME do it (Settings → Privacy & Security → Screen Lock). If the helper
  runs in that desktop, the setting does nothing, and the log says so when the gateway connects
- If you are logged in at the machine and have a headless session as well, the helper cannot be certain which of the two would be locked, and
  locks neither. It tries again a few times, in case one of them ends, and the lock stays due for the next start of the helper
- If locking is switched off in GNOME, the helper tries a few times and then writes an error to its log
- The device is told, too: when you connect and the session will not be locked after this use, or could not be locked after the last one, the
  page says so for 10 seconds. Lock it yourself then when you are done
- While the session is locked, a device that is logged in can still hear the host's sound, if you switched it on, and change the size of the
  screen ("Fit to this device")

## 2. Running as a service (user units)

The gateway and the helper run with the privileges of the host user (not as root).

```sh
# Installed from a package (units are in /usr/lib/systemd/user/)
systemctl --user enable --now y2-remote-gateway.service
systemctl --user enable y2-remote-helper.service   # starts together with the graphical session

# Running from source (builds bin/ and places units in ~/.config/systemd/user/)
./scripts/install-user-units.sh
```

- To keep the gateway running while you are not logged in, enable Linger: `loginctl enable-linger` (you can usually change your own Linger without sudo;
  depending on the polkit configuration, authentication may be required)
- By default, the helper unit runs **only in seatless sessions (GDM headless sessions)** and does not share the screen in front of the machine (seat0).
  To use it on your regular desktop as well, remove the condition with a drop-in (GNOME shows an indicator in the top bar while the screen is shared):

  ```sh
  mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
  printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
  systemctl --user daemon-reload && systemctl --user restart y2-remote-helper.service
  ```

- Logs: `journalctl --user -u y2-remote-gateway -u y2-remote-helper`
- Both units restrict themselves with settings that work in any user service manager (`NoNewPrivileges=`,
  `RestrictAddressFamilies=`, `SystemCallArchitectures=`, `UMask=0077`, and for the gateway also `MemoryDenyWriteExecute=`).
  File system sandboxing (`ProtectSystem=strict`, `ProtectHome=read-only`, `PrivateTmp=`) is an optional drop-in for each
  unit, because in a user unit it needs unprivileged user namespaces, which some distributions restrict.
  **With the default settings of Ubuntu 26.04 it has no effect**: the services start without it, and only a line in their log says so (`has no effect on this system`; a drop-in copied from 0.1.0 or older does not have this line). Elsewhere a service may fail to start with status 226/NAMESPACE.
  On a system whose `/` is read-only anyway, that line does not appear and the command below prints `ro` in any case.
  So check the result with the last command below. Run this in the source tree, or in `/usr/share/doc/y2-remote` when installed from the package:

  ```sh
  mkdir -p ~/Downloads && mkdir -p -m 0700 ~/Downloads/y2-remote   # files from devices; it must exist before the helper starts
  mkdir -p ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d
  cp deploy/systemd-user/y2-remote-gateway-sandbox.conf ~/.config/systemd/user/y2-remote-gateway.service.d/sandbox.conf
  cp deploy/systemd-user/y2-remote-helper-sandbox.conf ~/.config/systemd/user/y2-remote-helper.service.d/sandbox.conf
  systemctl --user daemon-reload
  systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
  systemctl --user status y2-remote-gateway.service y2-remote-helper.service   # if one failed to start, remove its sandbox.conf
  for u in gateway helper; do   # "ro": the restriction works. "rw": it has no effect
    awk -v u=$u '$5 == "/" {print u ": " substr($6, 1, 2)}' /proc/$(systemctl --user show -p MainPID --value y2-remote-$u.service)/mountinfo
  done
  ```

  If the last command prints `ro`, the gateway can write only to the runtime directory, `~/.config/y2-remote` and `~/.local/state/y2-remote`;
  the helper only to the runtime directory, `~/.local/state/y2-remote`, `~/.cache` (GStreamer and driver caches) and
  `~/Downloads/y2-remote` (files received from devices; if the folder did not exist when the helper started, it refuses them)

  When y2-remote was installed from the package, a service with this drop-in refuses to start: `config file /etc/y2-remote/… is owned by
  uid 65534`. Inside the user namespace root's files show no owner that could be checked. Let the service read only a
  configuration file of your own:

  ```sh
  mkdir -p -m 700 ~/.config/y2-remote
  cp -n /etc/y2-remote/helper.conf /etc/y2-remote/gateway.conf ~/.config/y2-remote/
  printf '[Service]\nExecStart=\nExecStart=/usr/libexec/y2-remote/helper-linux -config %%h/.config/y2-remote/helper.conf\n' \
    > ~/.config/systemd/user/y2-remote-helper.service.d/own-config.conf
  printf '[Service]\nExecStart=\nExecStart=/usr/bin/y2-remote-gateway -config %%h/.config/y2-remote/gateway.conf\n' \
    > ~/.config/systemd/user/y2-remote-gateway.service.d/own-config.conf
  systemctl --user daemon-reload && systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
  ```

## 3. Choosing a setup

### Local setup (browser on the same machine; no configuration needed)

Start with the defaults and open `http://localhost:8443/` (because of WebAuthn, open it as localhost, not 127.0.0.1).

On a machine that other people also log in to, keep in mind that loopback ports are shared by all users of the machine. While the gateway is not running (for example before you log in, or during the second it takes to restart), another user could listen on the same port, and your browser would then talk to their program. The gateway holds the port on both 127.0.0.1 and ::1 and the systemd unit restarts it within seconds, but on a shared machine use the direct TLS setup: another user has no access to the certificate's key, so the browser refuses their program. (`tailscale serve` forwards to the same loopback port, so it has the same limit as the local setup.) If a device opened the address while another program was listening there, always delete the site's data in its browser, and do not log in or open an enrollment URL there before that: what that program left can otherwise be shown again, also after the gateway is back. If you already did, follow the steps below.

#### If you logged in on a page of another program

This also applies if you opened an enrollment URL there, even if registering failed. That program may have seen the screen, read what you typed on that page, sent input, or registered a passkey of its own.

1. Do not open the address on any device until step 4. If you use `tailscale serve`, turn it off (`tailscale serve --https=443 off`; on Linux with `sudo`)
2. Restart the gateway, and check that it is running. This ends all sessions and makes unused enrollment URLs invalid
3. On each device that opened the address, close every tab of it, and then delete the site's data. A page left open could use your next login
4. Turn `tailscale serve` on again if you use it, log in with your own admin passkey, and open `/admin`
5. Keep the passkey marked "(current)": it is the one you just logged in with. Delete every other passkey registered since that program was listening. Go by the dates, not by the names: a passkey registered with your URL carries the name you chose

If you cannot log in with an admin passkey, register one at the host (`y2-remote-gateway enroll --admin --label <a new name>`). A device that still has a passkey for this host may refuse to register another one: use a device that has none, or delete the old passkey on the device first.

Then change every password you typed or pasted through that page: that of the host's account, and those of sites and programs you used on the host. Change them from another computer that you trust, not from the host.

These steps shut that program out of y2-remote. They do not undo what it may have done: input sent to the host can do anything your user can do there. If your user is an administrator (on Linux: may use `sudo`), or if you entered an administrator's password through that page, it may have taken over the whole computer. On Windows, input also reaches the prompt for administrator rights. If you cannot rule that out, treat the account, or the computer, as taken over. Finding nothing at `/admin` or in the audit log does not prove that nothing happened.

### serve setup (TLS terminated by tailscale serve)

This setup is for when you do not provide a certificate yourself. The gateway listens on loopback, and `tailscale serve` terminates HTTPS with a certificate for the MagicDNS name.
WebRTC is received directly on the Tailscale address.

```ini
# ~/.config/y2-remote/gateway.conf
ice-ip = tailscale
rp-id = host1.tailnet-example.ts.net
allow-host = host1.tailnet-example.ts.net
```

- Configuring `tailscale serve` requires root or operator privileges (e.g. `sudo tailscale serve --bg --https=443 http://127.0.0.1:8443`).
  **Do not use tailscale funnel (exposure to the internet)**
- The certificate puts the machine's name and the tailnet's name in a public log (Certificate Transparency) for good. Getting it can make the first page take up to a minute to open
- Requests that pass through serve appear to come from 127.0.0.1, so failed login attempts are counted globally
- For machines that only you log in to: serve goes on forwarding to the loopback port while the gateway is not running (see the local setup above). On a shared machine use the direct TLS setup. If you stop using the gateway, turn serve off too (`sudo tailscale serve --https=443 off`)

### Direct TLS setup (TLS terminated by the gateway)

This setup uses a certificate you provide: for your own domain from a public certificate authority, or from an authority of your own
([Choosing a certificate](../README.md#choosing-a-certificate) compares them). To use the same passkey on multiple hosts, set the RP ID to a common parent domain (e.g. `rd.example.net`)
and name each host `<hostname>.rd.example.net`. Make each name point to that host's Tailscale address (public DNS or Tailscale DNS).

```ini
# /etc/y2-remote/gateway.conf or ~/.config/y2-remote/gateway.conf
listen = tailscale:8443
ice-ip = tailscale
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

- **Put only the host's own name in each host's `allow-host`** (adding other hosts' names breaks the assumption behind Origin binding)
- Issue and renew certificates with a mechanism outside the gateway (certbot, lego, acme.sh, or `tailscale cert`) and place them as follows

  | File | Owner and permissions |
  |---|---|
  | `/etc/y2-remote/tls/` (created by the package) | `root:y2-remote-tls` 0750 (the user of the renewal mechanism may be made the owner so that it can place new files) |
  | `fullchain.pem` | 0644 |
  | `privkey.pem` | group `y2-remote-tls`, 0640 |

- Renewal replaces files by renaming a temporary file within the same directory (key first, then certificate). The gateway detects the change and reloads
- Add the user that runs the gateway to the `y2-remote-tls` group and log in again (`sudo usermod -aG y2-remote-tls <user>`).
  From source, `Y2_RP_ID=rd.example.net ./scripts/check-tls-group.sh` checks whether the certificate can be read
- If the certificate cannot be read, has expired, or does not match the key, startup is refused with the reason

### Your own VPN (WireGuard)

Without Tailscale, the gateway can listen on a WireGuard VPN, or another VPN with a TUN interface, that you run yourself. It uses
the direct TLS setup above, with these lines instead of `tailscale`. Make the host's name point to its address in the VPN.

```ini
listen = network:8443
allow-network = 10.8.0.0/24 if:wg0
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

- **Every device in the VPN reaches the login page.** Use a VPN whose devices are all yours, not one from a provider where other customers may be in the same range
- The gateway listens only while the interface is up, is a WireGuard or TUN interface, and has exactly one address in the range. It
  checks every 2 seconds. When that is no longer so, or cannot be determined, it stops listening and ends the connections, and it
  listens again by itself when the VPN is back. `y2-remotectl status` shows the state, and the audit log has `network_open` and `network_closed`
- Only traffic that arrives through the interface, from another device's address in the range, is accepted. So the host itself cannot open the page under this name either
- While the VPN is down, the gateway does not hold its ports, and another program or user of the host could take them. It then cannot
  listen: the status is `cannot_listen`, and the audit log has `listen_conflict`. Do not use this on a host shared with others
- The range must be private (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, fc00::/7) and at most /16 (IPv4) or /48 (IPv6). Names of LAN interfaces are refused here: a LAN cannot be told apart from others by its range
- If the host has a firewall, allow TCP 8443 and TCP and UDP 8444 on the VPN interface only (with ufw: `sudo ufw allow in on wg0 to any port 8443 proto tcp`, and the same for `8444` with `proto tcp` and `proto udp`)

### Your own LAN (Wi-Fi or wired)

The gateway can also listen on a LAN, for example at home. Homes, offices and cafes use the same address ranges, so the range alone is
never enough: the network has to be recognized, and as long as it is not, the gateway does not listen. It uses the direct TLS setup above.

1. While connected to the network, run `y2-remote-gateway networks`. It prints a line for each network that can be allowed:

   ```ini
   # Wi-Fi
   allow-network = 192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666
   # wired
   allow-network = 192.168.1.0/24 nm:9a7b5c3d-1111-2222-3333-444455556666 router:02:00:5e:10:00:01
   # wired, without NetworkManager
   allow-network = 192.168.1.0/24 if:enp3s0 router:02:00:5e:10:00:01
   ```

2. Put one of them into `gateway.conf` with `listen = network:8443`, `rp-id` and `allow-host` as for a VPN. Make the host's name point to
   its address in the LAN, and let the router always give the host the same address
3. If the host has a firewall, allow TCP 8443 and TCP and UDP 8444 from the range (with ufw: `sudo ufw allow in on enp3s0 from 192.168.1.0/24 to any port 8443 proto tcp`,
   and the same for `8444` with `proto tcp` and `proto udp`)
4. Restart the gateway. If a device cannot connect, run `y2-remote-gateway doctor` on the host: it checks the settings, the network, the ports
   and the certificate, and says what to do. If the page does not open right after you changed the DNS, the device may still remember the
   old answer: on a phone or tablet, switch airplane mode on and off once

**Before you allow a LAN:**

- **Every device in it reaches the login page**, including those of guests, household appliances and any device that was broken into. Let
  guests use a separate Wi-Fi (a guest network). Without your passkey nobody gets further
- **Any device in it can also interrupt your connections**, and keep you out while it goes on, by disturbing how devices in a LAN find each
  other. It does not get in that way
- **Do not allow a Wi-Fi whose password others know**, such as that of a cafe or a hotel, or one you gave to guests. Whoever knows the password can set
  up a Wi-Fi that looks the same, and the gateway cannot tell the difference
- For wired networks, the router is recognized by its hardware address. This keeps the gateway from listening by accident on another network. It
  does not stop someone who imitates your router on purpose

How a network is recognized:

| | What has to be true |
|---|---|
| Wi-Fi | NetworkManager says that this saved connection is active, and the connection uses a password shared by the network (WPA2 or WPA3 Personal). A Wi-Fi without a password and one with a login per user (Enterprise) are refused |
| Wired | The default router answers with the hardware address in `router:`; with NetworkManager, this connection must also be active |

- In both cases the interface must have exactly one address in the range. `router:` can be added to a Wi-Fi line, too
- As with a VPN, the host itself cannot open the page under this name, and a host shared with others is not suitable
- The gateway notices when the connection changes, and checks every 2 seconds. When the network is no longer recognized, it stops
  listening and ends the connections. After the computer has slept, it accepts nothing until the network was checked again
- If the cable stays plugged in and only something behind it changes (a switch is connected to another network, for example), it takes some
  seconds until the gateway notices, or up to about a minute if your router does not answer pings. Until then, the login page can be
  reached from the other network. After the router was away, or the gateway was started, it can take as long until the gateway listens
- Not possible: a wired network without a router, bridges and other virtual interfaces, Wi-Fi without NetworkManager
- Only one network can be allowed. To use y2-remote at home and elsewhere, use a VPN, or combine the LAN with Tailscale (next section)

### Over the LAN at home, over Tailscale elsewhere

The gateway can listen on Tailscale and on an allowed network at the same time (Linux only). A device at home then connects even while its
Tailscale is off. Add two lines to the direct TLS setup above:

```ini
listen = tailscale:8443
also-listen = network
# a line from y2-remote-gateway networks
allow-network = 192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

Both use the same ports. If Tailscale stops and its address turns up in another network, the gateway closes that side
within 10 seconds, or at the first connection, which gets no answer. Leave out `ice-ip`. What to think of before you allow a LAN,
and the firewall, are as for the LAN alone.

**Keep one name.** The certificate and the passkeys then stay as they are, and bookmarks and logins are shared between home and elsewhere:

- In public DNS, the host's name points to the host's Tailscale address, as before
- Only the DNS at home (in the router, for example) answers the same name with the host's LAN address. Give it a short TTL, such as 60 seconds

| Device | How it connects |
|---|---|
| At home, Tailscale off | LAN |
| At home, Tailscale on | LAN if it asks the DNS at home, Tailscale if it asks DNS servers set in Tailscale. It connects either way |
| Elsewhere, Tailscale on | Tailscale |
| Does not use the DNS at home (private DNS, DNS over HTTPS, the provider's DNS) | Tailscale; not at all while that is off |

- If you cannot add a name to the DNS at home, point another name that the certificate covers to the LAN address, and add a line for it
  to `allow-host`. It must be `rp-id` or a name below it: with `rp-id = rd.example.net`, the same passkeys work for `host1-lan.rd.example.net`.
  Bookmarks, logins and the settings of the page are then separate for each name. In public DNS, anyone can look up the LAN address
- A wildcard certificate for `*.rd.example.net` covers names one level below only, such as `host1.rd.example.net`, not `lan.host1.rd.example.net`
- **Neither side depends on the other.** When the LAN is no longer recognized, only the LAN side closes: the Tailscale side stays open, and so do the
  connections over it. The LAN side opens without Tailscale too; the gateway tries every few seconds to listen on Tailscale until it runs
- Leave Tailscale's own firewall rules on (`--netfilter-mode=on`, the default on Linux). They keep other networks from reaching the Tailscale address.
  Leave the name of its network interface as it is, too (`tailscale0`): with another name, the gateway does not listen on Tailscale here
- If you leave home while connected, the connection breaks. If Tailscale runs on the device, the page connects again by itself, and with the same name
  you do not have to log in again
- `y2-remotectl status` shows the state, and `y2-remote-gateway doctor` what to do about problems

## 4. Registering a passkey

1. With the gateway running, issue an enrollment URL on the host (single-use, 10 minutes)

   ```sh
   y2-remote-gateway enroll --admin --label phone     # register the first one as an administrator
   y2-remote-gateway enroll --label laptop            # second and later (when not an administrator)
   ```

2. Open the displayed `https://…/enroll#token=…` in the browser of the device to register, and create a passkey
3. From then on, open `https://<name>:8443/` (the URL for your setup) and log in with the passkey
4. Listing passkeys, changing labels, and deleting are done at `/admin` while logged in as an administrator

## 5. Changing the idle-connection timeout

- The default is 30 minutes (with a warning 1 minute before). Change it with `idle-timeout` and `idle-warn`
- While the gateway is running, `y2-remotectl config set idle-timeout=2m idle-warn=1m` changes it without a restart (from the next connection; see [SETTINGS.md](SETTINGS.md))
- Example of temporarily shortening it for testing (no sudo needed; restarting disconnects connected clients):

  ```sh
  mkdir -p ~/.config/y2-remote
  printf 'idle-timeout = 2m\nidle-warn = 1m\n' >> ~/.config/y2-remote/gateway.conf
  chmod 0600 ~/.config/y2-remote/gateway.conf
  systemctl --user restart y2-remote-gateway.service
  journalctl --user -u y2-remote-gateway --since -1min | grep 'idle disconnect'   # setting="disconnect after 2m0s (warn 1m0s before)"
  ```

  After checking, remove the two added lines and run `systemctl --user restart y2-remote-gateway.service` again
- Values can be checked before startup: `y2-remote-gateway check-idle -idle-timeout 2m -idle-warn 1m`

## 6. Headless session (optional; changes system configuration)

The steps to run the helper inside a GDM headless session, without using the screen in front of the machine, are in [contrib/system/README.md](../contrib/system/README.md).
Installing the package alone does not apply them. Read the contents and run only what you need as root.

## 7. Files, updating and removing

### What is where

| Place | Contents | `apt remove` | `apt purge` |
|---|---|---|---|
| `/usr/bin/y2-remote-gateway`, `y2-remotectl`, `y2-remote-settings`, `/usr/libexec/y2-remote/`, `/usr/share/y2-remote/`, `/usr/share/doc/y2-remote/`, the user units | The programs | removed | removed |
| `/usr/share/keyrings/y2-remote.asc` (.deb only) | The public key for an apt repository that is being prepared. apt does not use it until you add the repository yourself | removed | removed |
| `/etc/y2-remote/gateway.conf`, `helper.conf` | System configuration | kept | removed |
| `/etc/y2-remote/tls/`, the system group `y2-remote-tls` | TLS certificate and private key | kept | kept |
| `~/.config/y2-remote/` | Your configuration, and the registered passkeys (`credentials/`) | kept | kept |
| `~/.local/state/y2-remote/` | Audit log, a pending settings change, and input diagnostics (only what you sent with "Save diagnostics") | kept | kept |
| `~/.config/systemd/user/y2-remote-*.service.d/` | Your drop-ins (section 2) | kept | kept |
| `~/Downloads/y2-remote/` | Files received through clipboard sharing | kept | kept |
| `$XDG_RUNTIME_DIR/y2-remote/` | Sockets, the record of crashes, and the note that a lock is due (gone after logging out) | kept | kept |

The scripts in contrib/system change more places, listed in [contrib/system/README.md](../contrib/system/README.md) with how to undo each.

### Updating

Download the .deb of the new version from this repository's Releases, check it with `gh attestation verify` and install it, all as the first time
([Installation](../README.md#installation-packages)). The running gateway and helper are not restarted, because they belong to your user session. Restart them yourself
(connected devices are disconnected). Until then the old gateway goes on running with the new web page, and the page may show a notice instead of the screen:

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service
```

`y2-remote-shell.service` opens [terminals](TERMINAL.md); nothing happens to it if you do not use them. What runs in a terminal with tmux goes on.

This does not start a service that had stopped (after a wrong setting or too many crashes): start it with `systemctl --user start`.

If you copied a whole unit to `~/.config/systemd/user/`, your copy goes on being used after an update: make it again from the new one in
`/usr/lib/systemd/user/`. Drop-ins that you wrote need nothing. If you use the optional file system sandboxing with its two drop-ins from 0.1.0 or older,
copy both again: only the new ones make the log say so when the sandboxing has no effect. With a unit of 0.1.0-rc.5 or older, a service is not started again after a crash,
and says so in its log (`the user unit is from an older version`); the exit code is then 2 wherever this document says 78.

In a unit that you wrote or changed yourself, keep the lines `RestartPreventExitStatus=78` and `Environment=Y2_REMOTE_NO_RESTART_ON=78` together, and do not
clear `Environment=` in a drop-in. With only the first line, nothing stops the service: it is started again and again with a wrong setting, and after 5 crashes, too.
Its log then has the same line, which also names the missing one, and `daemon-reload` does not help: add the second line.

### Going back to the previous version

If a new version does not work for you, you can install the .deb of the version you used before. Download it from its
[release](https://github.com/jyz002xyz/y2-remote/releases) and check it in the same way as before.

1. Run `y2-remotectl status`. If a change of the settings is pending, keep it (`y2-remotectl config confirm`) or undo it
   (`y2-remotectl config revert`) first. If the gateway is not running, run `y2-remotectl recover` instead: it undoes a pending change, and
   does nothing if there is none. Otherwise the older gateway may put the settings of step 2 back later, and then not start
2. Remove the settings that only the new version knows from `gateway.conf` and `helper.conf` (the changelog names them). A gateway or helper
   that finds a setting it does not know refuses to start, and says which one in its log. If you used `lock-after-use`, lock the session
   yourself when you have finished: 0.1.0-rc.4 and older do not do it. If you used [terminals](TERMINAL.md), which 0.1.0 and older do not have,
   end them with `systemctl --user disable --now y2-remote-shell.service` and `systemctl --user stop y2-remote-terminal.service`:
   the second one ends what runs in them
3. Install the older package, and restart the services. Connected devices are disconnected

   ```sh
   sudo apt install --allow-downgrades ./y2-remote_<version>_amd64.deb
   systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service
   ```

If a service refused to start because of a setting that step 2 left behind, `journalctl --user -u y2-remote-gateway -u y2-remote-helper` names
the setting. Remove it, and start the service with `systemctl --user start`: `try-restart` does nothing for a service that is not running.

Your passkeys, the other settings and a headless session stay. Go back by one version only: more has not been tried. The older version does not have
the fixes of the newer one, so update again when the problem is solved.

### Removing

```sh
# 1. As your own user: stop the services
systemctl --user disable --now y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service
systemctl --user stop y2-remote-terminal.service   # only if you used terminals: this ends what runs in them
# 2. Undo what you set up outside the package (only what you used; before removing the package, which contains the scripts)
sudo tailscale serve --https=443 off
sudo bash /usr/share/y2-remote/contrib/system/teardown-headless-session.sh "$USER"
sudo bash /usr/share/y2-remote/contrib/system/headless-static-user.sh --restore "$USER"
sudo bash /usr/share/y2-remote/contrib/system/lid-ignore.sh --restore
sudo bash /usr/share/y2-remote/contrib/system/disable-system-rdp.sh --restore
loginctl disable-linger            # if nothing else of yours needs it
# 3. Remove the package (purge also removes /etc/y2-remote/*.conf)
sudo apt purge y2-remote
# 4. Remove your data. This deletes the registered passkeys and the audit log for good
rm -r ~/.config/y2-remote ~/.local/state/y2-remote
rm -rf ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d ~/.config/systemd/user/y2-remote-shell.service.d
# 5. Remove the certificate directory and its group, which the package created and purge keeps (also if you placed no certificate)
sudo rm -r /etc/y2-remote && sudo groupdel y2-remote-tls
```

The passkeys saved on your devices stay there: delete them in each device's password manager. Per-device settings and learned words are kept in
the device's browser: delete them with the browser's data for the page.
