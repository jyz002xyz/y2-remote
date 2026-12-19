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
| Peer check | `SO_PEERCRED` (UID) | `LOCAL_PEERCRED` / `getpeereid` (UID). Optionally also the peer's code signature (audit token → `SecCode`) | Pipe peer process → token: the helper accepts only the gateway service SID; the gateway accepts only the expected account (the session's user or SYSTEM) **and** a helper executable inside the installation directory |
| Admin socket | Unix socket, same rules | Unix socket, same rules | Named pipe; DACL: Administrators and the interactive user of the console session |
| Settings, passkeys | `~/.config/y2-remote` (0700) | `~/Library/Application Support/y2-remote` (0700) | `%ProgramData%\y2-remote\gateway` (DACL: SYSTEM, Administrators, the gateway service SID; inheritance off) |
| State, audit log | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
| Logs | journal (stderr) | stderr to a file given by the LaunchAgent (`~/Library/Logs/y2-remote/`) | Windows Event Log (Application, source `y2-remote`) |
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
  `SECURITY_IDENTIFICATION` and accepts the server only if it runs as the user signed in to that session
  (`WTSQuerySessionInformation` and `LookupAccountName`), in that session, from an executable in the directory of the
  gateway's own executable (the installation directory). An explicit helper pipe name may be given; for a `…-secure`
  pipe the server must be SYSTEM. Choosing between the user and the secure helper by the input desktop is not implemented yet
- **Admin endpoint, Windows**: the named pipe `\\.\pipe\y2-remote-u-<user SID>-admin`, created with
  `FILE_FLAG_FIRST_PIPE_INSTANCE`, `PIPE_REJECT_REMOTE_CLIENTS` and a protected DACL that denies network logons and
  allows only the gateway's own user; both ends check that the other end runs as that user (the rule of the Unix admin
  socket). **This differs from the design above** (Administrators and the console user): it works when the gateway and
  `y2-remotectl` run as the same user, but not yet with the gateway as a service account (open)
- **Same-user endpoints on Windows**: any other `-socket` or `-admin-socket` value (for example a path, as on Unix)
  stands for a same-user pipe named after a hash of the path. When `$XDG_RUNTIME_DIR` is set, the defaults become
  `$XDG_RUNTIME_DIR\y2-remote\helper.sock` and `admin.sock` as on Unix, so tests never reach the pipes of a running
  gateway
- **Default directories** (`$XDG_CONFIG_HOME`, `$XDG_STATE_HOME` and `$XDG_RUNTIME_DIR` override them on every
  operating system; the test guard `Y2_TEST_SANDBOX` works the same everywhere):

  | | Linux | macOS | Windows |
  |---|---|---|---|
  | Configuration, passkeys | `~/.config/y2-remote` | `~/Library/Application Support/y2-remote` | `%APPDATA%\y2-remote` |
  | State, audit log | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%LOCALAPPDATA%\y2-remote` |
  | System configuration | `/etc/y2-remote` | `/etc/y2-remote` | `%ProgramData%\y2-remote` |

  On Windows these are the per-user defaults for a gateway run as a user. The service layout of the design
  (`%ProgramData%\y2-remote\gateway`) is set with `-cred-dir` and `-audit-log` until the service mode exists (open)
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

Not implemented yet: the Windows service mode (Service Control Manager, Event Log, the `%ProgramData%` layout and the
admin pipe DACL of the design), the switch to the secure helper's pipe, the code-signature check on macOS, the
Tailscale address without the CLI, and TLS default paths for macOS and Windows (`/etc/y2-remote/tls` is used
everywhere; give `-tls-cert` and `-tls-key`). Restarting after a settings change re-executes the gateway on Linux and
macOS; on Windows it exits with code 75 so that the service manager starts it again.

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
| D8 | Windows code signing for releases | **Deferred**: decided by the owner before the first Windows release |
| D9 | Input to elevated windows on the normal desktop | **Accepted as a limitation and documented**; `uiAccess` is considered after D8 |
| D10 | Physical screen | **Accepted and documented** |
| D11 | Clipboard limits | **The defaults in CLIPBOARD.md section 3** (text 1 MiB, image 32 MiB, file 256 MiB, 20 files and 1 GiB per transfer, 8 MiB/s) |
| D12 | Shared content after disconnect | **Cleared only if y2-remote wrote it and is still the clipboard owner**; if something else was copied on the host since, it is left alone |
| D13 | Host → client files | **Downloaded after a tap (click)** |
| D14 | Folder for received files | **`~/Downloads/y2-remote`** (directory 0700, files 0600) |
| D15 | Images | **PNG passed through** |

Secure input (typing on the lock screen and into password fields without the input method) is designed in
[SECURE-INPUT.md](SECURE-INPUT.md).
