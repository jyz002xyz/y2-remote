# Security

[日本語版](SECURITY.ja.md)

## Reporting a vulnerability

If you find a vulnerability, **do not open a public issue**. Report it through GitHub's private vulnerability reporting
(the "Security" tab → "Report a vulnerability" of https://github.com/jyz002xyz/y2-remote). Include reproduction steps, impact, and the version you tested.
Reports will be verified and a response decided. Their contents will not be disclosed until a fix is published.

Supported versions: the latest release of this repository and the main branch.

## Threat model

y2-remote sends the host's screen and injects input into the host. Injecting input is equivalent to being able to do anything as that user.
It is therefore designed to be **used by the single owner of the host inside a closed network (such as a Tailscale tailnet)**.
Exposing it to the internet (tailscale funnel, port forwarding, etc.) is not supported: use it only inside a closed network such as a Tailscale tailnet.
Against requests arriving over the network, the security boundary is passkeys (WebAuthn) and TLS.

### Assets

1. Contents of the host's screen (sensitive information on display, notifications, password managers, etc.)
2. Input injection into the host (equivalent to arbitrary actions with that user's privileges)
3. Authentication credentials (passkeys) and the privilege to perform administrative operations
4. Typed characters (passwords may be typed)

### Attackers and mitigations

| Attacker | Example | Main mitigations |
|---|---|---|
| A1: Third party on the internet | Scanning, brute force | Listens only on loopback and the Tailscale address range (startup is refused otherwise); on a Tailscale address, accepts only peers with a Tailscale address |
| A2: Another device in the tailnet | A compromised device | WebAuthn (user verification required), TLS required except on loopback, DTLS fingerprint binding, rate limiting of failed attempts |
| A3: Malicious site opened in the browser | Cross-site WebSocket, DNS rebinding | Exact match checks on Origin and Host, SameSite=Strict cookies, sessions bound to their Origin with a second secret kept per Origin, CSP, fixed RP ID |
| A4: Another user on the host | Another account on the same machine | IPC and admin sockets are 0600 and the peer UID is checked. Credentials and the audit log are 0600. Requests from loopback also require WebAuthn. On loopback the port is held on both 127.0.0.1 and ::1. Loopback ports are shared by all users, so on shared machines the direct TLS setup is recommended ([CONFIGURATION.md](docs/CONFIGURATION.md)) |
| A5: Another process of the same user on the host | A compromised application | **Out of scope** (see below). The only goal is not to weaken the boundary |
| A6: Stolen or lost device | A lost smartphone | User verification (biometrics or PIN) is required. Passkeys can be deleted individually, and sessions of a deleted passkey are revoked immediately |

### Privilege boundaries on GNOME (about A5)

- On GNOME (Mutter), any process of the same user can call `org.gnome.Mutter.ScreenCast` and `org.gnome.Mutter.RemoteDesktop` on the session bus
  without approval (confirmed at least with Mutter 50). In other words, processes running as the same user can capture the screen and inject input even without y2-remote
- It cannot be done silently, however. While the screen is shared, GNOME shows an indicator in the top bar (a means of detection, not of prevention)
- Any process of the same user can also connect to the IBus private bus and register or switch engines
- Therefore, the effective boundaries on GNOME are **OS user separation** and **the gateway's WebAuthn**
- y2-remote does not give the gateway screen or input privileges (only the helper has them), and does not use mechanisms such as uinput that can inject input across sessions
  (because permissions via the input group or udev rules would allow injecting input into every session, including the login screen and the lock screen)

### Input and logging

- Logs and the audit log do not record input contents (key types, committed text) or per-event timestamps. The audit log records only per-connection counts per input path
- For the key-input field (a field sent as key presses; meant for passwords), contents, character counts, and key counts are never recorded. Only the number of submissions is recorded
- Content written to the clipboard for committed text is cleared a few seconds after the last such text and on disconnect (on Linux; elsewhere on disconnect), if y2-remote still owns the clipboard
- Text being composed (pre-edit) is shown only on the client screen and is not sent to the gateway. The exception is the on-screen keyboard's Japanese conversion: the reading is sent to the gateway to be converted, and is not logged or kept
- Idle connections are closed after 30 minutes by default (so that a tab left open does not keep exposing the screen)

### Operational risks accepted (for the user to judge)

- **tailnet access control**: Restricting which devices can reach the y2-remote ports (by default 8443/TCP and 8444/UDP and TCP) with tailnet ACLs is recommended.
  Host firewalls (ufw, etc.) may not apply to traffic from tailscale0 because of rules added by tailscaled
- **Wildcard certificates in the direct TLS setup**: If multiple hosts use the same RP ID and the same wildcard certificate, then when one host's private key leaks,
  an attacker who can hijack DNS or routing can impersonate another host. Passkey signatures are bound to the Origin, so authentication for one host cannot be reused on another
- **TLS private key**: It is readable by the user that runs the gateway, so any process of that user (A5) can read it too
- **Scripts that run as root** ([contrib/system](contrib/system/README.md); optional): To avoid having root execute files in locations the user can modify,
  they are copied to a root-owned location before use

## Dependencies

- Go modules are pinned with `go.sum`. Bundled modules and their licenses are listed in [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)
- y2-capture (C) is built with hardening options (stack protection, `_FORTIFY_SOURCE=3`, PIE, RELRO with immediate binding, warnings as errors),
  and the parts that handle received data are tested with AddressSanitizer, UndefinedBehaviorSanitizer, and fuzzing (`make -C capture check`)
