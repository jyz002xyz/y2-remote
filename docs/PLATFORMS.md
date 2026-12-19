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

The gateway (Go, no cgo) already builds for macOS except for one terminal check in `y2-remotectl` (`TCGETS`).
For Windows, the IPC transport and `ipc/safefile` have no Windows implementation yet.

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
