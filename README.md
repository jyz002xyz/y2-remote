# y2-remote

[日本語版](README.ja.md)

A remote desktop for GNOME (Wayland) that you operate from nothing but a web browser.

- Clients: Chrome, Firefox, and Safari on iPhone/iPad (no dedicated app needed)
- Video over WebRTC (H.264), input over DataChannels; hardware encoding when VA-API is available
- Login with passkeys (WebAuthn) only — there are no passwords
- Text such as Japanese is composed and committed with the client's own IME or software keyboard, then inserted on the host through IBus
- The host cursor is drawn on the client side (low-latency pointer), with touch gestures, zoom, and a HUD
- Only the helper holds screen-capture and input privileges; the network-facing gateway does not
- Can run inside a GDM headless session, so nothing shows on the machine's physical screen (optional)
- Idle connections are disconnected automatically (30 minutes by default)

It is designed to be used by the single owner of the host, inside a closed network such as Tailscale.

Languages: the browser client, the settings app and `y2-remotectl` are shown in English by default and in Japanese for a Japanese
browser or locale (the browser client can also be switched in the Settings tab of the HUD; see [docs/SETTINGS.md](docs/SETTINGS.md)).
Logs and the audit log are always in English.

## Security notes

- **Do not expose it to the public internet.** Use it inside a closed network such as a Tailscale tailnet
- The security boundary is passkeys (WebAuthn) and TLS. There is no password login, and TLS is mandatory when listening on anything other than loopback
- **Any process running on the host as the same user can capture the screen and inject input** (the helper's IPC socket is accessible to that user only, and same-user processes are inside the trust boundary). Do not run untrusted programs as that user
- See [SECURITY.md](SECURITY.md) for the threat model and how to report vulnerabilities privately

## Supported environments

| | Status |
|---|---|
| Ubuntu 26.04 LTS (GNOME 50, GDM 50, PipeWire 1.6, GStreamer 1.28) | **Supported** — verified; this is the development and test environment. A .deb is provided |
| Current Fedora (GNOME) | **Testing (unverified)** — an .rpm is built but has not been tested. H.264 requires RPM Fusion: Fedora's official repositories have no H.264 encoder, so you need `gstreamer1-plugin-x264` from RPM Fusion or a VA-API driver with H.264 encoding |
| Other GNOME (Wayland) distributions | Expected to work when built from source (unverified). Uses the Mutter ScreenCast / RemoteDesktop APIs, PipeWire, and GStreamer |
| Headless session | Requires GDM's `gnome-headless-session@.service` (verified with GDM 50). Not available on GDM versions without this unit; sharing the regular desktop still works |
| Non-GNOME desktops (KDE Plasma, wlroots-based, etc.), X11 sessions | **Not supported** (the Mutter APIs are used directly) |
| macOS host | Not implemented |
| Clients | Chrome, Edge, Firefox (desktop); Safari on iPhone/iPad. Passkey support is required |

## Installation (packages)

Download the .deb (Ubuntu 26.04) from [Releases](https://github.com/jyz002xyz/y2-remote/releases) and install it:

```sh
sha256sum --check --ignore-missing SHA256SUMS                     # the checksums published with the release
gh attestation verify y2-remote_<version>_amd64.deb --repo jyz002xyz/y2-remote   # built by this repository's release workflow
sudo apt install ./y2-remote_<version>_amd64.deb
```

What gets installed:

- `/usr/bin/y2-remote-gateway` (the gateway) and `/usr/libexec/y2-remote/` (helper-linux, y2-capture)
- User units `/usr/lib/systemd/user/y2-remote-{gateway,helper}.service` (**not enabled**)
- Sample configuration `/etc/y2-remote/gateway.conf` and `helper.conf` (all lines commented out)
- The system group `y2-remote-tls` and the certificate directory `/etc/y2-remote/tls/` (0750)
- Optional scripts that change system settings, in `/usr/share/y2-remote/contrib/system/` (**not run**)

A signed apt/dnf repository for updates is planned. Until then, reinstall from Releases to update.

## Initial setup

See [docs/CONFIGURATION.md](docs/CONFIGURATION.md) for details.

1. Choose a setup and, if needed, write it to `~/.config/y2-remote/gateway.conf` (or `/etc/y2-remote/gateway.conf`)
   - **Local** (a browser on the same machine): no configuration needed. Open `http://localhost:8443/`
   - **serve**: `tailscale serve` terminates TLS. Put the MagicDNS name in `rp-id` and `allow-host`
   - **Direct TLS**: set `listen = tailscale:8443` and place a certificate for your own domain in `/etc/y2-remote/tls/`
2. Enable the user units

   ```sh
   systemctl --user enable --now y2-remote-gateway.service
   systemctl --user enable --now y2-remote-helper.service
   loginctl enable-linger      # to keep them running while you are logged out
   ```

   By default the helper runs only inside a GDM headless session. To use it on your regular desktop,
   remove that condition as described in [docs/CONFIGURATION.md](docs/CONFIGURATION.md)

## Registering a passkey

```sh
y2-remote-gateway enroll --admin --label phone
```

Open the printed `https://…/enroll#token=…` URL (single use, valid for 10 minutes) in the browser of the device you want to register, and create a passkey.
From then on, open that URL's host to log in. Administrators can list and delete passkeys at `/admin`.

## Building from source

Go 1.26 or later is required. y2-capture (the path that draws the cursor on the client) needs C development packages; without them, everything works except that path.

```sh
# Ubuntu 26.04
sudo apt install golang-go gcc make pkg-config libpipewire-0.3-dev libspa-0.2-dev \
  libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev \
  gstreamer1.0-tools gstreamer1.0-plugins-base gstreamer1.0-plugins-bad gstreamer1.0-pipewire gstreamer1.0-plugins-ugly ibus
make                    # builds into bin/
./scripts/run-dev.sh    # try it with the mock helper (http://localhost:8443/)
./scripts/install-user-units.sh   # run it as resident user units
./scripts/check-deployed.sh       # after updating the sources: whether bin/ needs a rebuild (read only)
```

The resident gateway serves `web/` as it is, but serves only the files it knows: after updating the sources, run
`check-deployed.sh`, and rebuild with `install-user-units.sh` when it says so. A gateway older than the web page shows
a notice instead of the screen.

Tests:

```sh
make test               # Go (-race), web (node), capture (sanitizers, fuzz), scripts
make selftest           # end-to-end test with headless Chrome and the mock helper (needs Chrome or Chromium, and ffmpeg)
./scripts/selftest-helper-linux.sh   # tests helper-linux in a real GNOME session (sends no input)
```

Packages: `make deb VERSION=0.1.0` (requires [nfpm](https://nfpm.goreleaser.com/)). Release .deb and .rpm files are built by GitHub Actions,
each inside a container of its distribution ([.github/workflows/release.yml](.github/workflows/release.yml)).

## Documentation

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): design
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md): configuration and usage
- [docs/SETTINGS.md](docs/SETTINGS.md): changing settings while running (`y2-remotectl` CLI and `y2-remote-settings` GUI)
- [docs/IPC.md](docs/IPC.md): specification of the IPC between the gateway and the helper
- macOS and Windows (in progress, not usable yet): [docs/PLATFORMS.md](docs/PLATFORMS.md) (decisions and
  differences), [docs/HELPER-MACOS.md](docs/HELPER-MACOS.md), [docs/HELPER-WINDOWS.md](docs/HELPER-WINDOWS.md)
- [docs/CLIPBOARD.md](docs/CLIPBOARD.md): clipboard sharing (implemented on Linux, designed for macOS and Windows)
- [docs/SECURE-INPUT.md](docs/SECURE-INPUT.md): secure input on the lock screen and in password fields (implemented on
  Linux, designed for macOS and Windows)
- [SECURITY.md](SECURITY.md): threat model and how to report vulnerabilities
- [contrib/system/README.md](contrib/system/README.md): optional procedures that change system settings, such as the headless session

## License

Apache License 2.0 ([LICENSE](LICENSE)). Licenses of dependencies are listed in [NOTICE](NOTICE) and [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).
