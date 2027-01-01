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

It is designed to be used by the single owner of the host, inside a closed network.

## How devices reach the host

- **The idea**: y2-remote concentrates on the remote desktop itself. Making a device able to reach the host over the network is left to
  other software made for that, of which Tailscale is the best-known example. Where devices can already reach the host directly,
  y2-remote alone should be enough
- **By default** the gateway listens only on the machine itself (loopback) or on its Tailscale address. Nothing else can reach it

There are two ways:

| | Through Tailscale (the standard way) | On your own network |
|---|---|---|
| For whom | Most people. Works from anywhere | People who do not want to use Tailscale: at home on the LAN, or from outside through a WireGuard VPN they run |
| Certificate | Tailscale can provide it | [Your own](#choosing-a-certificate) |
| Who reaches the login page | The devices of your tailnet | **Every device in the network** |
| How to set it up | The steps below | [Your own VPN](docs/CONFIGURATION.md#your-own-vpn-wireguard), [Your own LAN](docs/CONFIGURATION.md#your-own-lan-wi-fi-or-wired) (Linux only) |

If you are not sure, use Tailscale. On Linux you can also use both at once:
[over the LAN at home, over Tailscale elsewhere](docs/CONFIGURATION.md#over-the-lan-at-home-over-tailscale-elsewhere).

Languages: the browser client, the settings app and `y2-remotectl` are shown in English by default and in Japanese for a Japanese
browser or locale (the browser client can also be switched in the Settings tab of the HUD; see [docs/SETTINGS.md](docs/SETTINGS.md)).
Logs and the audit log are always in English.

## Security notes

- **Do not expose it to the public internet.** Use it inside a closed network such as a Tailscale tailnet
- The security boundary is passkeys (WebAuthn) and TLS. There is no password login, and TLS is mandatory when listening on anything other than loopback
- **Any process running on the host as the same user can capture the screen and inject input** (the helper's IPC socket is accessible to that user only, and same-user processes are inside the trust boundary). Do not run untrusted programs as that user
- What can go wrong (a lost device, a name that becomes public, someone in your tailnet, and so on) and what you can do about it: [Risks when you use it](SECURITY.md#risks-when-you-use-it-and-what-you-can-do)
- See [SECURITY.md](SECURITY.md) for the threat model and how to report vulnerabilities privately

## Supported environments

| | Status |
|---|---|
| Ubuntu 26.04 LTS (GNOME 50, GDM 50, PipeWire 1.6, GStreamer 1.28) | **Supported** — verified; this is the development and test environment. A .deb is provided |
| Debian 13 (GNOME 48, GDM 48, PipeWire 1.4, GStreamer 1.26) | The same .deb installs and works (tried in one virtual machine: video with x264, input, text). GDM 48 has no headless session, so only the regular desktop can be shared. In Chromium, Japanese and other committed text sometimes did not arrive; pasting through the clipboard worked every time ("Text" in the Input tab) |
| Current Fedora (GNOME) | **Unverified**, and no package is provided. `make rpm` builds an .rpm from source, but nobody has tested it. H.264 requires RPM Fusion: Fedora's official repositories have no H.264 encoder, so you need `gstreamer1-plugin-x264` from RPM Fusion or a VA-API driver with H.264 encoding |
| Other GNOME (Wayland) distributions | Expected to work when built from source (unverified). Uses the Mutter ScreenCast / RemoteDesktop APIs, PipeWire, and GStreamer |
| Headless session | Requires GDM's `gnome-headless-session@.service` (verified with GDM 50). Not available on GDM versions without this unit; sharing the regular desktop still works |
| Non-GNOME desktops (KDE Plasma, wlroots-based, etc.), X11 sessions | **Not supported** (the Mutter APIs are used directly) |
| macOS hosts | Works on the one Mac it was tried on (macOS 27.3). No package is provided yet |
| Windows hosts | Trial version for Windows 11 (x64), through Tailscale only. The installer is not signed: read [docs/WINDOWS.md](docs/WINDOWS.md) first |
| Clients | Chrome, Edge, Firefox (desktop); Safari on iPhone/iPad. Passkey support is required |

## Installation (packages)

Download the .deb (Ubuntu 26.04) from [Releases](https://github.com/jyz002xyz/y2-remote/releases) and install it:

```sh
sha256sum --check --ignore-missing SHA256SUMS   # the download is complete
# built by this repository's release workflow (this is the check that finds an exchanged file).
# gh is GitHub's command-line tool (then: gh auth login). The one in Ubuntu 26.04 (2.46) is too old for this; install
# it from GitHub: https://github.com/cli/cli/blob/trunk/docs/install_linux.md
gh attestation verify y2-remote_<version>_amd64.deb --repo jyz002xyz/y2-remote \
  --signer-workflow jyz002xyz/y2-remote/.github/workflows/release.yml --source-ref refs/tags/v<version>
sudo apt install ./y2-remote_<version>_amd64.deb
```

What gets installed:

- `/usr/bin/y2-remote-gateway` (the gateway) and `/usr/libexec/y2-remote/` (helper-linux, y2-capture)
- User units `/usr/lib/systemd/user/y2-remote-{gateway,helper,shell}.service` (**not enabled**)
- Sample configuration `/etc/y2-remote/gateway.conf` and `helper.conf` (all lines commented out)
- The system group `y2-remote-tls` and the certificate directory `/etc/y2-remote/tls/` (0750)
- The public key for an apt repository that is being prepared, `/usr/share/keyrings/y2-remote.asc` (**not used** until you add the repository yourself)
- Optional scripts that change system settings, in `/usr/share/y2-remote/contrib/system/` (**not run**)

To update, install the .deb of the new version the same way, then restart the services as your own user (connected devices are disconnected):

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service
```

What y2-remote keeps where, and how to remove it: [docs/CONFIGURATION.md, section 7](docs/CONFIGURATION.md#7-files-updating-and-removing).

## First steps

**With a guide:** after installing the package, open "y2-remote Settings" and press "Set Up y2-remote", or run `y2-remote-settings --guide`. It
checks what is missing, shows every file before it writes it, and ends with a QR code for your device. It never runs a command as root: it
shows the command to you instead. The steps below do the same by hand.

The shortest way to operate the desktop you normally use from a phone or another computer. You need Tailscale on this machine and on the device
([how to install it](https://tailscale.com/download); log in on both before you start), with [MagicDNS and HTTPS certificates](https://tailscale.com/kb/1153/enabling-https) enabled in your tailnet.

**The HTTPS certificate makes this machine's name and your tailnet's name public**: every certificate is recorded in a public log (Certificate Transparency), and an entry cannot be removed.
If the name says something you do not want others to read, rename the machine in Tailscale before you start, or [choose another certificate](#choosing-a-certificate).

**If other people have accounts on this machine too, do not use the setup below as it is.** Use the [direct TLS setup](docs/CONFIGURATION.md#direct-tls-setup-tls-terminated-by-the-gateway),
with a certificate of your own: its settings replace those in step 1, step 4 is left out, and the address you open ends in `:8443`.

Run everything as your own user, not as root. Replace `host1.tailnet-example.ts.net` with this machine's name, shown by `tailscale status --peers=false --json | grep DNSName` (without the final dot).

1. Create the configuration file. The gateway refuses a file that others can write to, so make it private

   ```sh
   mkdir -p ~/.config/y2-remote && touch ~/.config/y2-remote/gateway.conf
   chmod 0700 ~/.config/y2-remote && chmod 0600 ~/.config/y2-remote/gateway.conf
   ```

   Write this in it:

   ```ini
   ice-ip = tailscale
   rp-id = host1.tailnet-example.ts.net
   allow-host = host1.tailnet-example.ts.net
   ```

2. Decide which screen to share. Without this step the helper runs only inside a GDM headless session, and you would see no picture
   - **The desktop you normally use**: what you do remotely is visible on the machine's own screen. **While that screen is locked, GNOME
     does not share it**: there is no picture, and you cannot unlock it from the device. GNOME locks it by itself after a few minutes
     without activity (Settings → Privacy & Security → Screen Lock). If it is locked while you are connected, sharing ends and stays off:
     after unlocking it, press "Reconnect" in the status panel on the device (loading the page again is not enough). To use the machine while you are away from it, choose the headless session

     ```sh
     mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
     printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
     systemctl --user daemon-reload
     ```

   - **A headless session**, which nobody sees on the machine's screen and which can be unlocked from the device: leave the helper as it is and follow [contrib/system/README.md](contrib/system/README.md)
3. Start the services

   ```sh
   systemctl --user enable --now y2-remote-gateway.service y2-remote-helper.service
   ```

4. Let Tailscale provide HTTPS, inside your tailnet only (do not use `tailscale funnel`, which exposes it to the internet)

   ```sh
   sudo tailscale serve --bg --https=443 http://127.0.0.1:8443
   ```

5. Register a passkey

   ```sh
   y2-remote-gateway enroll --admin --label phone
   ```

   Open the printed `https://…/enroll#token=…` URL (single use, valid for 10 minutes) in the browser of the device you want to register, and create a passkey.
   The first time, the page can take up to a minute to open, while Tailscale gets the certificate
6. From then on, open `https://host1.tailnet-example.ts.net/` and log in. Administrators can list and delete passkeys at `/admin`

If it does not work, look at `journalctl --user -u y2-remote-gateway -u y2-remote-helper`.
Logs and the output of the commands contain names and addresses of your network. Replace them before you show them to others.
To keep the gateway running while you are logged out, run `loginctl enable-linger`.

## Choosing a certificate

Browsers allow passkeys and clipboard access only on HTTPS pages, so the page needs a certificate that the device trusts. This is separate
from Tailscale's encryption, which the browser does not know about. The exception is `localhost`: a browser on the host itself needs no certificate.

| Method | For whom | Setup on each device | Names in the public log |
|---|---|---|---|
| Tailscale's certificate (the standard way, used above) | Most people | None | The machine's and the tailnet's name |
| Your own domain and a public certificate authority | People who have a domain | None | The names in the certificate. With a wildcard certificate (`*.rd.example.net`) only the domain, not the machine's name; but whoever gets its key can pose as every host under it |
| Your own certificate authority | People who want no name published and can manage it themselves | **Every device must be set to trust it** | None |

- An entry in the public log (Certificate Transparency) cannot be removed. Choose a machine name without your name, your company or its purpose
- The certificate does not change who can reach the gateway: that is decided by where it listens ([How devices reach the host](#how-devices-reach-the-host))
- For the last two, see [Direct TLS setup](docs/CONFIGURATION.md#direct-tls-setup-tls-terminated-by-the-gateway): the names, files and permissions needed, and how a renewal is picked up

### Your own certificate authority

Tried with Chrome 159 on Linux: registering, logging in, video and clipboard sharing work. **Not tried on iPhone or iPad**, nor with other browsers.
Where the authority is not trusted, Chrome refuses passkeys even if you click through its warning, so clicking through is not a way to use y2-remote.

- **Whoever has the authority's key can pose as any other site towards the devices that trust it.** Do not keep the key on the host; store it offline
  when you are not using it. If your tool can, limit the names the authority may issue for (name constraints)
- For the same reason, do not make devices trust a self-signed certificate: its key has to be on the host, and usual ways to make one
  (such as `openssl req -x509`) produce a certificate that is itself an authority
- The name in the certificate must be the name in the URL you open, and the RP ID must be that name or a parent domain of it. If you change the RP ID later, passkeys must be registered again
- You keep track of the expiry yourself: the gateway does not start with an expired certificate
- To make the certificates, follow the documentation of a tool such as [OpenSSL](https://docs.openssl.org/), [step-ca](https://smallstep.com/docs/step-ca/) or [mkcert](https://github.com/FiloSottile/mkcert)

## Other setups and settings

Other setups (such as a browser on the same machine without Tailscale) and all settings are in [docs/CONFIGURATION.md](docs/CONFIGURATION.md).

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

Packages: `make deb VERSION=0.1.0` (requires [nfpm](https://nfpm.goreleaser.com/)). The .deb of a release is built by GitHub Actions
inside an Ubuntu container ([release.yml](https://github.com/jyz002xyz/y2-remote/blob/main/.github/workflows/release.yml)).

## Documentation

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): design
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md): configuration and usage
- [docs/SETTINGS.md](docs/SETTINGS.md): changing settings while running (`y2-remotectl` CLI and `y2-remote-settings` GUI)
- [docs/TERMINAL.md](docs/TERMINAL.md): a terminal on the host (an experiment, off by default)
- [docs/IPC.md](docs/IPC.md): specification of the IPC between the gateway and the helper
- [docs/WINDOWS.md](docs/WINDOWS.md): Windows hosts (trial version): checking the installer, setup, update and removal
- macOS (in progress, no package yet) and Windows: [docs/PLATFORMS.md](docs/PLATFORMS.md) (decisions and
  differences), [docs/HELPER-MACOS.md](docs/HELPER-MACOS.md), [docs/HELPER-WINDOWS.md](docs/HELPER-WINDOWS.md)
- [docs/CLIPBOARD.md](docs/CLIPBOARD.md): clipboard sharing (Linux, macOS; text and images on Windows)
- [docs/SECURE-INPUT.md](docs/SECURE-INPUT.md): secure input on the lock screen and in password fields
- [SECURITY.md](SECURITY.md): threat model and how to report vulnerabilities
- [CHANGELOG.md](CHANGELOG.md): changes in each version, and known limitations
- [contrib/system/README.md](contrib/system/README.md): optional procedures that change system settings, such as the headless session

## License

Apache License 2.0 ([LICENSE](LICENSE)). Licenses of dependencies are listed in [NOTICE](NOTICE) and [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).
