# macOS and Windows: decisions and differences between operating systems (design)

[日本語版](PLATFORMS.ja.md)

**Status: reviewed by the owner (2026-12-19); implementation in progress.** The macOS and Windows versions are designed
in [HELPER-MACOS.md](HELPER-MACOS.md) and [HELPER-WINDOWS.md](HELPER-WINDOWS.md), and clipboard sharing (all operating
systems) in [CLIPBOARD.md](CLIPBOARD.md). The open questions were decided as listed in section 5.

## 1. Decisions (2026-12-19)

- The macOS and Windows versions are developed at the same time. The designs are reviewed by the owner before implementation
- macOS is tested on a Mac that is otherwise used by other people, under a dedicated **standard (non-administrator) test
  account**. Only that account may log in over SSH (public key only). The Mac does not join the tailnet: it is reached
  over the local network through an SSH tunnel. Nothing is installed for the Mac's other accounts, and after testing
  Remote Login can be turned off and the test account deleted (HELPER-MACOS.md, section 9)
- Windows is tested in a Windows 11 Enterprise evaluation virtual machine on the Linux development host, on its own
  virtual network, separated from any other virtual machines
- The Windows version handles the lock screen and the UAC prompt (the secure desktop) from the start
- GitHub Actions also builds and runs the unit tests on macOS and Windows runners
- Clipboard: text, images and files are exchanged in both directions (client to host, host to client). Both directions
  are on by default. The exchange is automatic as far as the browser allows; where automation is restricted (Safari on
  iPhone and iPad, etc.) buttons in the HUD fill the gap. Linux, macOS and Windows use the same mechanism
  (implemented on Linux; on Windows text and images, files planned; not implemented yet on macOS; see
  [CLIPBOARD.md](CLIPBOARD.md))

## 2. What stays the same on every operating system

- The browser client, WebRTC (H.264 + DataChannels), WebAuthn and the login sessions: the gateway code is shared
- IPC v1 ([IPC.md](IPC.md)) and the DataChannel messages do not depend on the operating system. A new helper implements
  the same messages; per-OS details stay inside the helper (key codes, coordinates, text injection)
- Two processes with separated privileges: the gateway has no screen or input privileges; only the helper has them.
  The gateway authenticates; the helper trusts only its authenticated IPC peer
- The rules from the security review (SR-01 to SR-25) apply on every operating system. Each design document has a
  section that maps them to that platform

## 3. Gateway: differences between operating systems

The gateway (Go, no cgo), `y2-remotectl` and the `ipc` module build for macOS and Windows, and their unit tests run on
the macOS and Windows CI runners. The table is the design; what is implemented so far, and where it differs, is in
[3.1](#31-implementation-status-of-the-gateway-2026-12-19).

| Item | Linux (now) | macOS (design) | Windows (design) |
|---|---|---|---|
| IPC transport | Unix socket `$XDG_RUNTIME_DIR/y2-remote/helper.sock` (0600, directory 0700) | Unix socket in the per-user temporary directory (`confstr(_CS_DARWIN_USER_TEMP_DIR)`, 0700): `…/T/y2-remote/helper.sock`. `sun_path` is limited to 104 bytes, so the path is checked at startup | Named pipe `\\.\pipe\y2-remote-<session>-<role>` with an explicit DACL, `PIPE_REJECT_REMOTE_CLIENTS` and `FILE_FLAG_FIRST_PIPE_INSTANCE` |
| Who listens | The helper | The helper (as on Linux) | The helper creates the pipe; the gateway connects |
| Peer check | `SO_PEERCRED` (UID) | `LOCAL_PEERCRED` / `getpeereid` (UID). Optionally also the peer's code signature (audit token → `SecCode`) | The helper reads the client's token by impersonating it (identification level) and accepts only the gateway service SID; the gateway accepts only the expected kind of account (a person's account or SYSTEM) in the active console session **and** a helper executable inside the installation directory |
| Admin socket | Unix socket, same rules | Unix socket, same rules | Named pipe; elevated administrators and the person at the console session |
| Settings, passkeys | `~/.config/y2-remote` (0700) | `~/Library/Application Support/y2-remote` (0700) | `%ProgramData%\y2-remote\gateway` (DACL: SYSTEM, Administrators, the gateway service SID; inheritance off) |
| State, audit log | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
| Logs | journal (stderr) | stderr to a file given by the LaunchAgent (`~/Library/Logs/y2-remote/`) | Windows Event Log (Application, sources `y2-remote-gateway` and `y2-remote-helper`) |
| Service manager | systemd user units | launchd LaunchAgents (per user, `gui/<uid>` domain) | Service Control Manager (gateway and launcher services) |
| Restart after failure (SR-06) | `RestartSec=1` | `KeepAlive` with `ThrottleInterval` 1 (launchd waits 10 s by default) | Recovery actions: restart after 1 s |
| Loopback listening (SR-01) | 127.0.0.1 and ::1 on the same port | Same (shared code) | Same, plus `SO_EXCLUSIVEADDRUSE` on every listening socket so that no other account can bind the same port |
| Tailscale address (`listen = tailscale`) | `tailscale ip -4` | The Tailscale CLI inside the app bundle, or the interface address in 100.64.0.0/10 | The interface address in 100.64.0.0/10 (no child process, so that the gateway can forbid child processes) |
| File safety (SR-09) | `O_NOFOLLOW`, checks on the open descriptor, atomic rename | Same code (darwin has the same calls) | `CreateFile` with `FILE_FLAG_OPEN_REPARSE_POINT` and a reparse-point check, owner and DACL checks with `GetSecurityInfo`, files created with an explicit security descriptor, `MoveFileEx` for atomic replacement |
| Process hardening (SR-14) | `NoNewPrivileges`, seccomp, `UMask=0077`, optional `ProtectSystem`… | Hardened Runtime, `Umask` 0077 in the LaunchAgent, no entitlements beyond what is needed; App Sandbox for the gateway to be evaluated | Virtual service account, a minimal required-privileges list, restricted service SID (to be verified), process mitigation policies (no dynamic code, no child processes, Microsoft-signed DLLs only, no remote images) |

### 3.1 Implementation status of the gateway (2026-12-19)

Implemented in the gateway and the `ipc` module (unit tests on Linux, macOS and Windows):

- **Helper connection, Linux and macOS**: Unix socket with the peer UID check (`SO_PEERCRED`; on macOS
  `LOCAL_PEERCRED`, the source of `getpeereid`). The default socket on macOS is
  `<per-user temporary directory>/y2-remote/helper.sock`, the same as the helper's. Go without cgo cannot call
  `confstr(3)` and `golang.org/x/sys/unix` does not wrap it, so the gateway runs `/usr/bin/getconf
  DARWIN_USER_TEMP_DIR` once (absolute path, never looked up in `PATH`) and accepts the result only if it is a
  directory owned by the user, not a symbolic link, with no group or other access. `$TMPDIR` is not used. A socket path
  that does not fit in `sun_path` (103 bytes on macOS, 108 on Linux) is refused with a clear message
- **Helper connection, Windows**: `-socket auto` (the default) means the user helper of the active console session,
  looked up again on every connection attempt. The gateway opens `\\.\pipe\y2-remote-<session>-user` with
  `SECURITY_IDENTIFICATION` and accepts the server only if the pipe is owned by a person's user account, the server
  runs in that session, and its executable is in the directory of the gateway's own executable (the installation
  directory). The gateway service may not ask which user is signed in to a session, so the user helper is recognised
  by its session and executable (details in [HELPER-WINDOWS.md](HELPER-WINDOWS.md) section 2). An explicit helper pipe
  name of the active console session may be given; for a `…-secure` pipe the owner must be SYSTEM. Nothing is accepted
  during a session switch or from a session other than the console's. Choosing between the user and the secure helper
  by the input desktop is not implemented yet
- **Admin endpoint, Windows, gateway service** (decided 2026-12-19): when the gateway runs as
  `NT SERVICE\y2-remote-gateway`, or when that service is installed (for `y2-remotectl`), the admin endpoint is
  `\\.\pipe\y2-remote-admin`:
  - created with `FILE_FLAG_FIRST_PIPE_INSTANCE` (if the name exists, the gateway starts without the pipe, logs it and keeps trying) and
    `PIPE_REJECT_REMOTE_CLIENTS`; the gateway keeps one instance waiting at all times, so the name is never free while
    it runs
  - explicit, protected DACL: network logons denied; SYSTEM and the service account full access; Administrators and
    `INTERACTIVE` read and write, without the right to create instances of the pipe. `INTERACTIVE` only lets a client open the pipe; the next point decides (the service
    account may not ask which user is signed in to the console, so the DACL cannot name that user)
  - the gateway identifies each client by impersonating it at the identification level (the client opens the pipe
    with `SECURITY_IDENTIFICATION`) and accepts it only if its token has the Administrators group enabled (an elevated
    administrator), or if the token belongs to the active console session (`WTSGetActiveConsoleSessionId`; nobody
    during a session switch), is an interactive logon that is not a Remote Desktop logon, and its user is a person's
    account. The person at the console is recognised by the session: one who starts a client as another account in
    the console session is not told apart (an accepted limit)
  - `y2-remotectl` accepts the pipe only if the pipe object is owned by `NT SERVICE\y2-remote-gateway` (its SID is
    derived from the service name, so it is known even before the service has run); a pipe created first by another
    account is refused
  - consequence, accepted by the owner: a **standard user signed in at the console can create enrollment tokens**,
    including administrator ones. In the supported setups the person at the console is the owner of the machine
- **Admin endpoint, Windows, gateway run by hand** (development): the named pipe
  `\\.\pipe\y2-remote-u-<user SID>-admin` with the rules of the Unix admin socket: `FILE_FLAG_FIRST_PIPE_INSTANCE`,
  `PIPE_REJECT_REMOTE_CLIENTS`, a protected DACL that denies network logons and allows only the gateway's own user,
  and both ends check that the other end runs as that user
- **Same-user endpoints on Windows**: any other `-socket` or `-admin-socket` value (for example a path, as on Unix)
  stands for a same-user pipe named after a hash of the path. When `$XDG_RUNTIME_DIR` is set, the defaults become
  `$XDG_RUNTIME_DIR\y2-remote\helper.sock` and `admin.sock` as on Unix, so tests never reach the pipes of a running
  gateway
- **Default directories** (`$XDG_CONFIG_HOME`, `$XDG_STATE_HOME` and `$XDG_RUNTIME_DIR` override them on every
  operating system; the test guard `Y2_TEST_SANDBOX` works the same everywhere):

  | | Linux | macOS | Windows |
  |---|---|---|---|
  | Configuration, passkeys | `~/.config/y2-remote` | `~/Library/Application Support/y2-remote` | `%ProgramData%\y2-remote\gateway` |
  | State, audit log | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
  | System configuration | `/etc/y2-remote` | `/etc/y2-remote` | `%ProgramData%\y2-remote` |

- **Service layout, Windows** (decided 2026-12-19): `%ProgramData%` lets every user create folders, so another
  account could create `%ProgramData%\y2-remote` or `...\gateway` before the installer does (squatting). These two
  directories are therefore handled apart from the rest of the private-file rules:
  - they are created only by SYSTEM or an elevated administrator (the installer, or the gateway run once as an
    administrator), with inheritance turned off and an explicit DACL: full access for SYSTEM, Administrators and
    `NT SERVICE\y2-remote-gateway`; no entry for Users, Everyone, Authenticated Users or CREATOR OWNER. Anyone else gets
    an error that asks for the installer
  - an existing one is used only if it is a directory (not a symbolic link or junction), its owner is SYSTEM or the
    Administrators group, its DACL is protected, and every allow entry is for SYSTEM, Administrators or the gateway's
    account. Otherwise the gateway refuses to start and **does not repair it** (an administrator removes it and
    reinstalls). They are checked every time the gateway prepares a directory inside them
  - everything inside them (`credentials`, `state`, the audit log, settings written by the gateway) is created by the
    gateway with the private rules: owned by the service account, with a protected DACL for that account only
  - `%ProgramData%\y2-remote\gateway.conf` (the system configuration) keeps the configuration-file rules: owned by
    SYSTEM, Administrators or TrustedInstaller, and writable by no one else
- **File safety (SR-09), Windows**: every file and directory is opened with `FILE_FLAG_OPEN_REPARSE_POINT` and checked on
  the handle (`GetFileInformationByHandle`: no reparse point, the expected kind; `GetFileType`: a disk file). The owner
  (`GetSecurityInfo`) must be the current user, or the token's default owner (the Administrators group for an elevated
  administrator). "0700/0600" is a protected DACL that allows only the current user; a looser DACL is replaced with it
  (as `chmod` does on Unix), new files and directories are created with it (and with the user as owner), and a rewrite is
  a temporary file replaced with `MoveFileEx(MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH)`
- **Configuration files, Windows**: "root" is SYSTEM, Administrators or TrustedInstaller; a file is refused if another
  account is granted write access by its DACL or if it is owned by an untrusted account; a writable directory gives a
  warning, as on Unix
- **Loopback listening (SR-01)**: the same code holds 127.0.0.1 and ::1 on every operating system. On Windows every
  listening socket of the gateway (HTTP, ICE TCP and UDP) gets `SO_EXCLUSIVEADDRUSE` before `bind` (Go sets no option
  there by default), and `WSAEADDRINUSE` / `WSAEACCES` count as "port in use". On Linux and macOS nothing changed (Go sets
  `SO_REUSEADDR`, which there only allows reuse of ports in `TIME_WAIT`)
- **`y2-remotectl` terminal check**: `TCGETS` on Linux, `TIOCGETA` on macOS, `GetConsoleMode` on Windows

The Windows service mode: gateway.exe runs as the service `y2-remote-gateway` (a stop request stops it, logs go to the
Event Log, source `y2-remote-gateway`), and `gateway service-layout` creates the `%ProgramData%` layout as an elevated
administrator. The launcher writes its own records and each helper's standard error to the Event Log (source
`y2-remote-helper`; one record per line, starting with `component=launcher` or `role=user|secure session=N`; at most
60 lines per helper every 10 seconds, the rest counted). Other users of the machine can read the Application log, so
nothing there tells when the desktop was locked or an elevated program was in front. The installer (`packaging/windows/`) registers both services;
on a development machine `scripts/windows/install-services.ps1` does the same without it.

Not implemented yet: the code-signature check on macOS, the
Tailscale address without the CLI, and TLS default paths for macOS and Windows (`/etc/y2-remote/tls` is used
everywhere; give `-tls-cert` and `-tls-key`). Restarting after a settings change re-executes the gateway on Linux and
macOS; on Windows it exits with code 75 so that the service manager starts it again.

Until the switch to the secure helper exists, the gateway service on Windows works with the user helper only: the
lock screen's sign-in, a UAC prompt (Yes or No, or the credentials it asks for) and anything else that needs it (for
example signing out another user) must be done at the Windows computer. The picture of the secure desktop is not
shared either. The switch is planned to cover unlocking and UAC prompts (decided 2026-12-20); Ctrl+Alt+Del will not be
sent.

## 4. Order of work (proposal)

1. Clipboard on Linux first ([CLIPBOARD.md](CLIPBOARD.md)): the DataChannel, IPC messages, gateway policy and client
   UI are shared by every operating system, and Linux can be tested end to end today (selftest)
2. In parallel: the gateway's portability layer (IPC transport, admin socket, file safety and paths for darwin and
   windows) with unit tests on the macOS and Windows CI runners
3. macOS helper and Windows helper/launcher, each in the order: video only → input → committed text → cursor →
   clipboard → packaging
4. Windows secure desktop (lock screen, UAC) right after input works, because it shapes the process structure

## 5. Decisions on the open questions (2026-12-19, second review)

| ID | Question | Decision |
|---|---|---|
| D1 | Minimum macOS version | **macOS 14** |
| D2 | macOS committed text | **Unicode key events, with the clipboard as the fallback** |
| D3 | Apple Developer Program (Developer ID, notarization) | **Deferred**: decided by the owner before the first macOS release |
| D4 | Building for the test Mac | **CI artifact, re-signed ad hoc on the Mac with `codesign`** (no Command Line Tools on the test Mac) |
| D5 | macOS lock screen | **Not in the first version** |
| D6 | Windows process structure | **Two helpers**; the SYSTEM helper with a restricted token handles only the secure desktop |
| D7 | Windows capture and encoding | **Small C++ child program**, under the same rules as `y2-capture`: input from the other process is validated, compiler hardening (`/GS`, `/guard:cf`, `/Qspectre`, CET shadow stack `/CETCOMPAT`, `/DYNAMICBASE`, `/HIGHENTROPYVA`, `/NXCOMPAT`), tests under AddressSanitizer, fuzzing |
| D8 | Windows code signing for releases | **No paid certificate; the first version is an unsigned trial version** (2026-12-23). `uiAccess` is not used, and the launcher's token flag is not tried |
| D9 | Input to elevated windows on the normal desktop | **Accepted as a limitation and documented**. While an elevated window is in the foreground, no injected input reaches anything (checked 2026-12-20); the client shows a notice while it lasts (CONTROL `input_blocked`). `uiAccess` and the secure helper on the normal desktop are compared again with D8. **Superseded by D25** (2026-12-21) while the secure helper is connected; the notice remains for when it is not |
| D10 | Physical screen | **Accepted and documented** |
| D11 | Clipboard limits | **The defaults in CLIPBOARD.md section 3** (text 1 MiB, image 32 MiB, file 256 MiB, 20 files and 1 GiB per transfer, 8 MiB/s) |
| D12 | Shared content after disconnect | **Cleared only if y2-remote wrote it and is still the clipboard owner**; if something else was copied on the host since, it is left alone |
| D13 | Host → client files | **Downloaded after a tap (click)** |
| D14 | Folder for received files | **`~/Downloads/y2-remote`** (directory 0700, files 0600) |
| D15 | Images | **PNG passed through** |
| D16 | Windows: where the gateway keeps its configuration and state (third review) | **`%ProgramData%\y2-remote\gateway`**, created by the installer with an explicit DACL; an existing directory with another owner or a looser DACL is refused, not repaired (section 3.1) |
| D17 | Windows: who may use the admin pipe (third review) | **Elevated administrators and the person at the console** (an interactive, non-Remote-Desktop logon in the active console session; recognised by the session, since the service may not ask for the console user); a standard user at the console can therefore create enrollment tokens (section 3.1) |
| D18 | macOS and Windows: screen sharing stopped from outside (third review) | **As on Linux** (the helper keeps running, tells the client, and starts again on the next connection; at most 3 times in 5 minutes), implemented after the devices have been tested. On macOS a withdrawn Screen Recording permission gets its own message. Implemented on macOS on 2026-12-24 (the stop button in the menu bar), except for that message; not implemented on Windows yet |
| D19 | CI (third review) | **Also** run the y2-wincap parser checks on Linux (`make -C capture-win check`) and govulncheck for the macOS and Windows builds of the gateway and `ipc` |
| D20 | Windows: scope of clipboard sharing (2026-12-20) | **Text and PNG images in both directions first**, through the clipboard sharing component shared with Linux (`ipc/clipshare`); files later. Images in other formats only (CF_DIB from Paint or Print Screen) are not offered |
| D21 | Windows: display off and the lock screen (2026-12-20) | **Keep the display on during sharing and wake it at the start**; the client says when no picture has come for 3 seconds (all hosts). Until the secure helper is in use, the lock screen is reported as `locked` and the client asks to unlock it at the computer, as on macOS (HELPER-WINDOWS.md section 3, "Display off") |
| D22 | Windows: what the secure desktop helper is used for (2026-12-20) | **Unlocking from the lock screen and answering UAC prompts** (Yes or No, and the credentials a prompt asks for). **Ctrl+Alt+Del is not sent** (no change to the system's settings). Implemented 2026-12-21 (HELPER-WINDOWS.md section 5) |
| D23 | Windows: switching between the user and the secure helper (2026-12-20) | For **1 second** after each switch, committed text and key presses are dropped, and the client clears its key-input field when the scene changes, so that text meant for one desktop does not reach the other. While the secure helper cannot be reached, the notice says that input cannot be sent to the lock screen or an administrator prompt. Implemented 2026-12-21; switches are not logged |
| D24 | Windows: naming a layout that the language and keyboard type do not name (2026-12-21) | The user helper **checks what the layout's keys type** (`ToUnicodeEx`): if every letter, digit and symbol of the `us` or `jp` table (`ipc/keychars`) is typed by the key the table gives, it reports that name; otherwise the layout name (`klid-…`) as before. Found on a test machine whose Japanese layout runs on the 101-key layer and types like US, which was reported as `klid-04110409` with a warning |
| D25 | Windows: input to elevated windows on the normal desktop (2026-12-21, replaces D9's limitation) | **The secure desktop helper injects into the normal desktop while an elevated program's window is in front** (its integrity level above medium), checked by the secure helper itself every 100 ms and again on its injection thread right before every injection. The gateway then sends input there and keeps the user helper's video; keys pressed through the user helper are released through the secure helper. Committed text is typed as Unicode key events there, as by the user helper (never on the secure desktop). No switch is logged and nothing names the window. `uiAccess` (the user helper with the UIAccess flag) was not chosen: it needs a trusted signature, or a token flag set by the launcher that is not documented by Microsoft, and makes the user helper a way around UAC for other programs of the user. Whether the launcher can set that flag is to be tried on the test machine when D8 is decided (HELPER-WINDOWS.md section 4) |

Secure input (typing on the lock screen and into password fields without the input method) is designed in
[SECURE-INPUT.md](SECURE-INPUT.md).
