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
5. What the host plays (calls, notification sounds, videos), when a device listens to it

### Attackers and mitigations

| Attacker | Example | Main mitigations |
|---|---|---|
| A1: Third party on the internet | Scanning, brute force | Listens only on loopback, the Tailscale address range, and the VPN or LAN named in `allow-network` if you set one (startup is refused otherwise); on a Tailscale address, accepts only peers with a Tailscale address; on a VPN or LAN, only peers in its range that arrive through its interface, and on a LAN only while it is recognized as the allowed one |
| A2: Another device in the tailnet | A compromised device | WebAuthn (user verification required), TLS required except on loopback, DTLS fingerprint binding, rate limiting of failed attempts |
| A3: Malicious site opened in the browser | Cross-site WebSocket, DNS rebinding | Exact match checks on Origin and Host, SameSite=Strict cookies, sessions bound to their Origin with a second secret kept per Origin, CSP, fixed RP ID |
| A4: Another user on the host | Another account on the same machine | IPC and admin sockets are 0600 and the peer UID is checked. Credentials and the audit log are 0600. Requests from loopback also require WebAuthn. On loopback the port is held on both 127.0.0.1 and ::1. Loopback ports are shared by all users, so on shared machines the direct TLS setup is recommended ([CONFIGURATION.md](docs/CONFIGURATION.md)) |
| A5: Another process of the same user on the host | A compromised application | **Out of scope** (see below). The only goal is not to weaken the boundary |
| A6: Stolen or lost device | A lost smartphone | User verification (biometrics or PIN) is required. Passkeys can be deleted individually, and sessions of a deleted passkey are revoked immediately |

### Risks when you use it, and what you can do

What can happen in normal use. Nothing here makes it impossible: "Less likely" lists what makes it happen less often,
"Less damage" what limits the effect once it has happened. The lines "On your own network" matter only if the gateway listens on
a VPN or LAN that you allowed (`allow-network`): instead of Tailscale with `listen = network:<port>`, or in addition to it with
`also-listen = network`. In the second case, what is said about Tailscale applies as well.

1. **Your computer's name becomes public.** A certificate from Tailscale or a public certificate authority is recorded in a public log
   (Certificate Transparency). The name can tell others who you are or what the computer is for. The name alone lets nobody
   connect: the gateway listens only on loopback and the Tailscale address
   - Less likely: use a name without your name, your company or its purpose. With your own domain, a wildcard certificate shows only
     the domain; with your own certificate authority, nothing is recorded ([Choosing a certificate](README.md#choosing-a-certificate))
   - What remains: a recorded name cannot be removed
   - On your own network: the name may also tell others the host's address in the LAN or VPN. That address cannot be reached from outside
2. **Someone gets into your tailnet**, through your Tailscale account, one of its devices, or a sharing mistake. They reach the login page
   - Less likely: multi-factor authentication on the account you log in to Tailscale with; remove devices you no longer use
   - Less damage: they still need a passkey, and failed attempts are limited. Let only your own devices reach the ports, with Tailscale's access controls
   - On your own network: every device in it reaches the login page
     - VPN: whoever gets a device's VPN key is in it. Remove the key of a lost device from the VPN, and use no VPN that you share with others
     - LAN: this includes the devices of guests, household appliances and any device that was broken into. Let guests use a separate Wi-Fi
     - Wi-Fi: a false Wi-Fi with the same name and password cannot be told apart. Do not allow a Wi-Fi whose password you gave to others
3. **You lose a device that has a passkey, or someone takes over the account that syncs your passkeys**
   - Less likely: a screen lock on the device; multi-factor authentication on the account
   - Less damage: using the passkey needs the device's PIN or biometrics. Delete the lost passkey at `/admin`: its logins and
     connections end at once. For that, register a second administrator passkey on another device beforehand (or run `y2-remote-gateway enroll --admin` at the host)
4. **Someone sees the enrollment URL or a QR code of it.** Until it is used or 10 minutes have passed, they can register their own passkey, if they can reach the host
   - Less likely: do not show or send it to anyone
   - Less damage: it works only once, so your own registration then fails. If it does, or after registering in any case, look at `/admin` for passkeys you do not know. Go by the number and the dates: theirs carries the name you chose for yours
   - On your own network: every device in it can reach the host. Register your devices while nobody else is in the network
5. **A malicious program runs on the host as your user.** It can see the screen and send input, with or without y2-remote (next section)
   - Less likely: install only software you trust, and keep the system updated
   - What remains: y2-remote cannot prevent this
6. **Someone looks at or uses the device you connected from**: over your shoulder, or because you walked away. What you copied can also stay in the device's clipboard
   - Less likely: lock the device or close the page when you leave it; turn off the clipboard directions and types you do not need
   - Less damage: a connection without activity is closed after 30 minutes by default
7. **Someone at the host watches what you do.** When you share the desktop you normally use, everything also shows on the host's own screen, and the person there can use its keyboard and mouse
   - Less likely: use a headless session
8. **A flaw is found in y2-remote, Tailscale, or a component they use.** y2-remote has not been audited by an independent third party
   - Less likely: keep y2-remote, Tailscale, the operating system and the browser updated
   - Less damage: only devices in the tailnet can reach the gateway, and the part that faces the network has no direct access to the screen or input
   - On your own network: more devices can reach the gateway, so a flaw matters more. Install updates soon
9. **The key of your own certificate authority leaks.** Whoever has it can pose as other sites towards every device that trusts the authority
   - Less likely, less damage: see [Your own certificate authority](README.md#your-own-certificate-authority)
10. **You install a fake package**
    - Less likely: download only from this repository's Releases, and check the file with `gh attestation verify` ([Installation](README.md#installation-packages)). `SHA256SUMS` alone does not show a fake
11. **It is used in a way it is not made for**: on the public internet, or one host shared by several people. The protections above assume neither
12. **Whoever is connected hears what the host plays**: the calls, notification sounds and videos of the person in front of it. Only after switching the sound on, but the host shows little of it, and it works while the host is locked, too ([ARCHITECTURE.md](docs/ARCHITECTURE.md#sound))
    - Less likely: if other people use the host, turn the sound off for good with `sound = false`
    - Less damage: the microphone is never recorded, and the audit log records when a device listened

The protections come in this order:

1. Others cannot reach it: it listens only on loopback, the Tailscale address, and the VPN or LAN you allowed. In a LAN this
   protection is weaker: it limits where it can be reached from, but not which devices there reach it. The next two then matter more
2. Whoever reaches it cannot log in without a passkey
3. Flaws in both are reduced by review and by updates, never to zero

### Privilege boundaries on GNOME (about A5)

- On GNOME (Mutter), any process of the same user can call `org.gnome.Mutter.ScreenCast` and `org.gnome.Mutter.RemoteDesktop` on the session bus
  without approval (confirmed at least with Mutter 50). In other words, processes running as the same user can capture the screen and inject input even without y2-remote
- It cannot be done silently, however. While the screen is shared, GNOME shows an indicator in the top bar (a means of detection, not of prevention)
- Any process of the same user can also connect to the IBus private bus and register or switch engines
- Therefore, the effective boundaries on GNOME are **OS user separation** and **the gateway's WebAuthn**
- y2-remote does not give the gateway screen or input privileges (only the helper has them), and does not use mechanisms such as uinput that can inject input across sessions
  (because permissions via the input group or udev rules would allow injecting input into every session, including the login screen and the lock screen)

### Terminals (an experiment, off by default)

A terminal is worth more to an attacker than the screen: it is quick, and little of it can be seen on the host. What has to go wrong before
somebody else gets one ([docs/TERMINAL.md](docs/TERMINAL.md)):

- `shell = true`, the running service `y2-remote-shell.service`, and a permission for the passkey. All three are given on the host only
- An answer of that passkey, with user verification, to a challenge that the service itself made and checks. A stolen login session of the
  page (its cookies) is not enough
- An unlocked desktop, unless `shell-when-locked = true` or the computer has no desktop

What remains: a gateway that has been taken over can use an answer that you give for a terminal of your own. An unlocked device in the hands
of somebody who knows its PIN opens a terminal, as it opens the screen. Programs of the same user (A5) can give themselves the permission.

### Input and logging

- Logs and the audit log do not record input contents (key types, committed text) or per-event timestamps. The audit log records only per-connection counts per input path
- For the key-input field (a field sent as key presses; meant for passwords), contents, character counts, and key counts are never recorded. Only the number of submissions is recorded
- "Save diagnostics" is the exception, and only when you press it: it keeps the kinds of the last keyboard events and of the touches after a slide
  on the keys on the host, never which character, with times in steps of 100 ms, and the note if you wrote one beside the button ([what it keeps](docs/SETTINGS.md))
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
- The page uses no external libraries, except for the terminal: unchanged copies of xterm.js, whose checksums the tests compare. They are served
  only while terminals are switched on, and loaded when one is opened
- y2-capture (C) is built with hardening options (stack protection, `_FORTIFY_SOURCE=3`, PIE, RELRO with immediate binding, warnings as errors),
  and the parts that handle received data are tested with AddressSanitizer, UndefinedBehaviorSanitizer, and fuzzing (`make -C capture check`)
