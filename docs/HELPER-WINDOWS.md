# helper-windows: design of the Windows version

[日本語版](HELPER-WINDOWS.ja.md)

**Status: reviewed by the owner (2026-12-19); implemented as a trial version.** How to use it is in
[WINDOWS.md](WINDOWS.md). Decisions common to macOS and Windows are in [PLATFORMS.md](PLATFORMS.md).
Items marked **(verify)** are assumptions to be checked in the test virtual machine.
Target: Windows 11 (x64). The lock screen and the UAC prompt (the secure desktop) are handled from the first version.

## 1. Components and privileges

```
                          (no channel between the gateway and the launcher)
 Browser ── WebRTC ── gateway service ─────────── named pipes (IPC v1) ───────────┐
                      NT SERVICE\y2-remote-gateway                                  │
                                                                                    ▼
                      launcher service (LocalSystem) ── starts/stops ──► per console session:
                      session events only                                 ├ helper (user)   : Default desktop, runs as the logged-in user
                                                                          └ helper (secure) : Winlogon desktop, runs as SYSTEM in that session
```

| Component | Account | Role | Talks to |
|---|---|---|---|
| **gateway** (service `y2-remote-gateway`) | Virtual account `NT SERVICE\y2-remote-gateway` (not an administrator, not SYSTEM) | WebRTC, WebAuthn, sessions, audit log; the same Go code as on Linux | Browsers (network), helpers (connects to their pipes) |
| **launcher** (service `y2-remote-launcher`) | LocalSystem | Only: follow the console session (`SERVICE_CONTROL_SESSIONCHANGE`, `WTSGetActiveConsoleSessionId`) and start/stop the two helpers of that session with fixed command lines from the installation directory; restart them if they exit | Nobody. It has no pipe, no socket, no configuration it reads from the gateway |
| **helper (user)** | The interactive user of the console session (`WTSQueryUserToken`) | Capture and input on `winsta0\Default`, committed text, clipboard, cursor | The gateway (it creates its pipe) |
| **helper (secure)** | SYSTEM in the console session (the launcher's token duplicated, `TokenSessionId` set), privileges reduced (section 6) | Capture and input on `winsta0\Winlogon` only while it is the input desktop: lock screen, sign-in screen, UAC prompt, Ctrl+Alt+Del screen. Input on the normal desktop only while an elevated program's window is in front or under the mouse cursor (D25, section 4) | The gateway (it creates its pipe) |

- Why two helpers: the secure desktop is accessible only to SYSTEM (and Winlogon), but most of the work (encoding,
  clipboard, text input, the user's applications) does not need SYSTEM. Splitting keeps SYSTEM code small and lets the
  user helper run with the user's own rights. An alternative is a single helper running as SYSTEM that follows the input
  desktop (the common approach of VNC-type tools); it is simpler but runs everything as SYSTEM. **Decision (D6): two
  helpers**; the SYSTEM helper, with a restricted token, handles only the secure desktop.
- When no user is signed in (after a reboot), only the secure helper runs (the sign-in screen is on the Winlogon
  desktop), so the machine can be signed in to remotely
- The gateway runs whether or not anyone is signed in. The installation directory (`%ProgramFiles%\y2-remote`) is
  writable only by administrators, so the launcher starts only executables an administrator installed

### Switching between the desktops

- The secure helper polls the input desktop (`OpenInputDesktop` + `GetUserObjectInformation(UOI_NAME)`, every 100 ms)
  and reports it with a new CONTROL message `desktop` (`{"type":"desktop","active":true|false}`)
- The gateway keeps both helper links of the session. Video and input go to the helper whose desktop is active; the
  other one is told `capture_stop`. Held keys and buttons are released (`release_all`) on every switch
- `set_video`, `keyframe_request` and the client's settings are forwarded to whichever helper becomes active; the
  client sees one continuous stream (a keyframe follows each switch)
- New IPC items (to be added to IPC.md when implemented): HELLO capability `secure_desktop`; CONTROL `desktop`
  (helper → gateway)

## 2. IPC over named pipes

- Pipe names: `\\.\pipe\y2-remote-<session id>-user` and
  `\\.\pipe\ProtectedPrefix\Administrators\y2-remote-<session id>-secure`. Windows lets only administrators and SYSTEM
  create names below `ProtectedPrefix\Administrators`, so no other account can take the secure helper's name. Each
  helper creates its pipe with `FILE_FLAG_FIRST_PIPE_INSTANCE` (fails if someone created the name first),
  `PIPE_REJECT_REMOTE_CLIENTS`, one connection at a time (a second instance waits, so that the name is never free), and
  a DACL that allows only the gateway service SID (`S-1-5-80-…` of `NT SERVICE\y2-remote-gateway`), SYSTEM and the
  helper's own account
- The user helper is not an administrator and cannot create a protected name. If another account has taken its name, the
  helper logs a warning and waits until the name is free. Accepted limit: meanwhile the normal desktop cannot be used
  remotely; the other account receives nothing, because the gateway checks the helper (below)
- **The helper checks the gateway**: it impersonates the client at the identification level and reads its token; the
  token user must be the gateway service SID, otherwise it disconnects
- **The gateway checks the helper** without opening the helper's process (the gateway service's account has no access
  to the processes of the signed-in user, and may not ask which user is signed in to a session): the session must be
  the active console session (nothing is accepted during a session switch or from other sessions, such as Remote
  Desktop sessions), the owner of the pipe object must be the expected kind of account (a person's user account for
  `-user`, SYSTEM for `-secure`; the helper sets the owner to its own user explicitly),
  `GetNamedPipeServerSessionId` must be that session, and the image path of `GetNamedPipeServerProcessId` (read with
  `SystemProcessIdInformation`, which needs no process handle) must be inside the installation directory. This
  defeats pipe-name squatting by another local user, who could otherwise receive the owner's keystrokes: such a
  process runs outside the console session or from outside the installation directory. Accepted limit: the user helper
  is recognised by its session and executable, not by its account, so a person at the console who starts the helper's
  executable as another account in their own session is not told apart. The gateway logs a refused helper endpoint as
  a warning
- Framing, HELLO, limits and strict parsing are exactly IPC v1. The IPC parser in the secure helper is the main attack
  surface that runs as SYSTEM, so it gets fuzz tests (`go test -fuzz`) in CI
- The admin pipe of the gateway (enrollment, settings), `\\.\pipe\y2-remote-admin`: only an elevated administrator may
  use it. The DACL lets only Administrators open it, and the gateway checks the same on the client's token;
  `y2-remotectl` checks that the pipe is owned by the gateway service.
  Details in [PLATFORMS.md](PLATFORMS.md) section 3.1 (D17)

## 3. Capture and encoding

- **DXGI Desktop Duplication** (`IDXGIOutput1::DuplicateOutput`) for both helpers: it works on the secure desktop when
  the process runs as SYSTEM in the session and has switched its thread to that desktop, and it also delivers the
  pointer shape and position (`GetFramePointerShape`) for cursor metadata. `DXGI_ERROR_ACCESS_LOST` (desktop switch,
  mode change, full-screen app) is handled by re-creating the duplication
- Windows.Graphics.Capture is not used: it cannot capture the secure desktop and is harder to call without a WinRT runtime
- Colour conversion BGRA → NV12 on the GPU (`ID3D11VideoProcessor`), then **Media Foundation** H.264 encoder MFT
  (hardware MFT if present, otherwise the Microsoft software encoder): Baseline profile, low-latency mode
  (`CODECAPI_AVLowLatencyMode`), no B-frames, forced keyframes on `keyframe_request`. Output converted to Annex-B with
  SPS/PPS before every IDR if needed **(verify what the MFT emits)**
- Virtual machines without a GPU use WARP (software Direct3D) and the software encoder: slower, enough for tests

### Display off

While the display is off (the power plan's display timeout), Windows draws nothing new: Desktop Duplication returns no
frame and y2-wincap, which encodes only real frames, sends nothing, so the client sees no picture at all.

- During every screen sharing period the user helper keeps the display on and the computer awake
  (`SetThreadExecutionState(ES_CONTINUOUS | ES_DISPLAY_REQUIRED | ES_SYSTEM_REQUIRED)` on a locked thread, withdrawn
  at the end)
- At the start of sharing it turns the display on if it is off: `SetThreadExecutionState(ES_DISPLAY_REQUIRED)` (on a
  Windows 11 VM the system log records the display coming on with this as the reason), then a relative mouse move by
  zero with `SendInput` (no pointer movement, nothing an application acts on). Not while the lock screen or a UAC
  prompt is in front (the user helper's input does not reach it)
- The frame taken while the display is coming on can be black, and a still screen gives no new frame (on a Windows 11
  VM the client stayed black until something on the screen changed). So after a wake the helper asks y2-wincap to take
  the whole screen again 1 and 3 seconds after the start (the `refresh` command: the duplication is re-created, and its
  first frame is the whole current screen)
- The client shows "No picture from the computer: its screen may be off, …" when the
  WebRTC connection has been up for 3 seconds without one decoded frame (all hosts: the client decides it from its own
  statistics, so it also covers a Linux or macOS host that sends no picture). When the helper told the reason
  (`no_picture`, IPC.md section 9.4; on Windows: capturing or encoding failed), it shows that instead. The Linux helper
  does not turn the display on, but it tells that it is off. When the gateway reports the helper as not connected, it shows "No picture: y2-remote is not
  running on the computer (its helper is not connected)" instead (also when a picture came before: it is
  covered, see IPC.md section 9.3)
- Locking (Win+L, or the policy to lock after inactivity) is not held off: the lock screen comes as before

## 4. Input

- `SendInput`: mouse with `MOUSEEVENTF_ABSOLUTE | MOUSEEVENTF_VIRTUALDESK` (0–65535 over the virtual desktop; the
  helper maps the normalized coordinates of the captured monitor into it), buttons including X1/X2, wheel
  `MOUSEEVENTF_WHEEL` / `MOUSEEVENTF_HWHEEL` (120 per notch, the same unit as IPC)
- Keys by **scan code** (`KEYEVENTF_SCANCODE`, with `KEYEVENTF_EXTENDEDKEY` for E0 keys): W3C `code` is a physical
  position, so a scan code table is layout-independent. JIS keys: `IntlYen` 0x7D, `IntlRo` 0x73, `Lang1`/`Lang2`,
  `Convert` 0x79, `NonConvert` 0x7B, `KanaMode` 0x70
- The secure helper sets its thread desktop to the input desktop before injecting (`SetThreadDesktop`)
- **Ctrl+Alt+Del** cannot be synthesized with `SendInput`. **Not implemented.** Design: when the client sends
  Ctrl+Alt+Delete, the secure helper calls `SendSAS(FALSE)` (sas.dll), which needs the policy "Disable or enable software Secure Attention Sequence"
  (`SoftwareSASGeneration` = 1, services) set by the installer **(verify)**
- **Elevated windows** on the normal desktop: a medium-integrity process cannot send input to a high-integrity window
  (UIPI). Options: (a) mark the user helper `uiAccess="true"` (requires an Authenticode signature trusted by the
  machine and installation under `%ProgramFiles%`), (b) accept the limitation (the UAC prompt itself is on the secure
  desktop and works), (c) let the secure helper also handle the Default desktop (more code as SYSTEM).
  **Decision (D9): (b)**, documented for users; later replaced by D25 (below)
  - **Scope (checked on a Windows 11 VM, 2026-12-20)**: the limitation is wider than "elevated windows do not get
    input". **While an elevated window is in the foreground, Windows drops everything the user helper injects,
    wherever it is aimed**: clicks on the taskbar or on other windows and pointer moves included. `SendInput` still
    reports that all events were inserted, so the helper cannot tell from it. The remote user cannot even move the
    elevated window to the back; someone at the computer has to close it or bring another window to the front
  - **Notice (2026-12-20)**: the user helper checks every 500 ms during screen sharing whether the foreground window
    belongs to a process with a higher integrity level than its own (`GetForegroundWindow` → process →
    `TokenIntegrityLevel`; a process it cannot query counts as not blocked), and reports changes with CONTROL
    `input_blocked` ([IPC.md](IPC.md) section 9.4). The client shows "A window running as administrator is in front,
    so the mouse and keys cannot reach the computer. Close or minimize that window at the computer" while it lasts. Neither the window nor the program is named, in the client or in any log. Polling was chosen over a
    foreground event hook: it costs microseconds, needs no message loop thread, and also sees changes no window event
    reports (such as returning from the secure desktop)
  - For users (only while the secure helper is not running, see below): "While a program running as administrator is
    in front, the mouse and keys do not reach the computer at all; close or minimize its window at the computer.
    UAC prompts themselves work (secure desktop)"
  - **Decision (D25, 2026-12-21): (c), the secure helper also injects into the normal desktop while an elevated
    program's window is in front**
    - The secure helper (System integrity, which UIPI does not stop) checks every 100 ms on its injection thread,
      attached to the input desktop, whether the input desktop is not the secure one and the foreground window's
      process has an integrity level above medium (`foreground.AboveMedium`), and reports changes with CONTROL
      `elevated_front` ([IPC.md](IPC.md) section 9.4). It accepts input on the normal desktop only while that holds,
      and its injection thread checks it again right before every `SendInput`; a foreground it cannot query counts as
      not elevated
    - The gateway (Pair) then sends pointer, keys, committed text and `release_all` to the secure helper, keeps the
      user helper's video, cursor and scenes, and holds back the user helper's `input_blocked` notice. The secure helper
      captures as well meanwhile (its injection maps coordinates to the monitor its y2-wincap reports); that video is
      not used. There is no 1-second drop (both are the user's windows on the same desktop); the drop of D23 still
      applies to switches of the desktop (for example a UAC prompt over the elevated window)
    - Held keys: once the elevated window is in front, UIPI also drops the user helper's key releases. The gateway
      remembers the keys pressed through the user helper and releases them through the secure helper, which injects
      releases even of keys it did not press
    - The other way round: input that moves the foreground away from the elevated window (Win+R, Alt+Tab, a click on
      the taskbar) is followed by the releases of its keys and buttons, and `release_all` when the gateway switches
      back. The secure helper injects releases (key ups, button ups and the move to where they happen) whatever is in
      front, and nothing else; a release presses nothing the user helper could not (found 2026-12-21: Win stayed down)
    - Under the cursor (2026-12-21): a click goes to the window under the cursor, so a click on an elevated window
      behind an ordinary one is dropped by UIPI as well, and the elevated window could not be brought to the front by
      clicking it. An elevated window under the cursor therefore counts as well (`foreground.Target`): moving the
      pointer onto it sends the input to the secure helper, which injects the click. While a mouse button or a modifier
      key is held the decision stays, so a press and its release go through the same helper: drags are not cut, and
      Alt held for Alt+Tab from an elevated window is not released when the task switcher (an ordinary window) comes to
      the front (found 2026-12-21: the switch ended at the first Tab)
    - Committed text is typed as Unicode key events, as the user helper does (decision of 2026-12-21). The secure
      helper's sender refuses Unicode key events on the secure desktop, and typing stops if that desktop comes to the
      front. The scene is `normal`; password fields in elevated windows are not detected (no UI Automation in the
      secure helper)
    - The clipboard stays with the user helper: text sent to the host can be pasted into the elevated window with
      Ctrl+V **(verify)**; whether the user helper can read what an elevated window copies is **(verify)**
    - Nothing is logged about it (like the desktop switches, D23), and nothing names the window or the program
    - Considered and not chosen: `uiAccess`, either through the manifest (a trusted signature and `%ProgramFiles%`)
      or by the launcher setting `TokenUIAccess` on the user helper's token (needs `SeTcbPrivilege`, which the
      launcher has; not documented by Microsoft for this). It would avoid the switch, but makes the user helper a way
      for other programs of the same user to drive elevated windows (around UAC). Not used (decision, 2026-12-23)
- Keyboard layout: the user helper reports `host_layout` from the foreground thread's layout (`GetKeyboardLayout`,
  language 0x0411 with the Japanese keyboard type → `jp`, otherwise `us` or the layout name). A layout named neither
  way is checked by what its keys type (`ToUnicodeEx`, without changing the keyboard state): if every letter, digit
  and symbol of the `us` or `jp` table types as the table says, that name is reported (decision D24)

## 5. Committed text (Japanese)

| Option | How | Notes |
|---|---|---|
| A. Unicode input | `SendInput` with `KEYEVENTF_UNICODE` (arrives as `VK_PACKET`/`WM_CHAR`; surrogate pairs as two events) | No installation; works in most apps whether or not the Microsoft IME is on **(verify with the IME in Japanese mode, and in Windows Terminal, Office, browsers)** |
| B. Clipboard and Ctrl+V | The existing `clipboard` method | Fallback; the clipboard is restored afterwards (CLIPBOARD.md) |
| C. A TSF text service | An own input processor that commits text, like the IBus engine on Linux | A COM DLL loaded into every application; large and risky. Not planned |

Proposal: A (IPC method name `keyevent`, shared with macOS) with B as the fallback.

With A, each character is sent in its own `SendInput` call, 40 ms apart (both halves of a surrogate pair together).
The Windows 11 Notepad reads the character of a Unicode key event later than it handles the event: when the events
of several characters came at once, the ones still waiting all became the last character sent (measured 2026-12-20:
20 ms apart still lost a character now and then, 30 ms did not). If the input desktop changes while typing (lock
screen or UAC prompt), the rest is dropped.

Known issue (not a y2-remote bug): on an English Windows without the Japanese supplemental fonts, Japanese text
typed into an application whose font has no Japanese glyphs (the Notepad's default font, Consolas) shows as boxes.
The text itself is correct (the Notepad tab title, drawn with the UI font, shows it, and UI Automation reads the right
code points). Install the optional feature "Japanese Supplemental Fonts"
(`Add-WindowsCapability -Online -Name Language.Fonts.Jpan~~~und-JPAN~0.0.1.0`, elevated), or choose a font with
Japanese glyphs in that application (for example Yu Gothic UI or MS Gothic).
Even with the Japanese features installed, an English Windows still shows boxes in applications whose font has no
font substitution (FontLink) entry, such as Consolas: change that application's font to Yu Gothic UI or the like.

### Secure input ([SECURE-INPUT.md](SECURE-INPUT.md))

- **Secure desktop** (lock screen, sign-in screen, UAC prompt): handled by the secure helper, which never uses Unicode
  input or the clipboard: committed text is converted with the shared table `ipc/keychars` into scan codes for the
  host's layout (JIS/US) and typed with `SendInput`; untypable characters are refused with `secure_input_refused`.
  Scene `locked`
- **Password fields on the normal desktop**: the user helper asks UI Automation for the focused element
  (`IUIAutomation::GetFocusedElement`, `get_CurrentIsPassword`; nothing else about it is read); when it is a password
  field, the scene is `password` and the same conversion is used, and nothing new is exchanged through the clipboard. It
  asks again before each committed text, and with each key and every half second during screen sharing (these use the
  answer of the time before, so the scene can follow the focus up to about a second late). Checked on a Windows 11 VM with
  Windows Forms, WPF and Edge. Not detected: programs that do not tell UI Automation about their password fields (for
  example, a prompt in a terminal; the scene is then `normal`), and elevated windows (`normal`, or `unknown` if UI
  Automation gives no answer about them). The key-input field is the fallback
- **When there is no answer about the field**: the program that has the focus answers, so a query runs on a thread of its
  own, and committed text waits at most 150 ms for it. If a password field was seen in the last 2 seconds, the text is
  treated as text for one. Otherwise it is not known: the text is typed with Unicode input, never through the clipboard, and
  is neither logged nor counted. If there is no answer for 2 seconds, the scene is `unknown`: clipboard sharing stops,
  and the client shows "Cannot tell password fields at the moment: use the key-input field for passwords"
- **Switching between the helpers** (decisions D22 and D23): the gateway service connects to both helpers of the
  console session (`auto` and `auto-secure`) and shows them to the rest of the gateway as one connection. While the
  secure helper reports (CONTROL `desktop`) that its desktop is the input desktop, video, input, the cursor and the
  scene go to and come from it; otherwise the user helper's. The clipboard stays with the user helper. At each switch
  the gateway releases what is held on the old helper, moves screen capture and asks for a keyframe, and for 1 second
  drops key presses and committed text, so that text typed for one desktop does not reach the other; the client
  empties its key-input field when the scene changes. Switches are not logged (they would tell when the host was
  locked). A gateway run by hand with an explicit `-socket` keeps a single connection. While an elevated program's
  window is in front of the normal desktop, input goes to the secure helper and video stays with the user helper
  (decision D25, section 4)
- **While the secure helper is not connected** (it is not running): the user helper cannot reach the
  secure desktop. While the input desktop is not `Default` (or cannot be read), it reports the scene `locked`, drops
  key presses and committed text (key releases still go out, so that nothing stays pressed), and stops clipboard
  sharing. The client shows "Lock screen or administrator prompt: input cannot be sent (use the Windows computer)"
  when the helper does not declare `secure_desktop`; with it, the usual "Lock screen: sent as keystrokes". y2-wincap cannot capture
  that desktop either (`DuplicateOutput` is denied): such failures do not count towards giving up the capture, and the
  helper waits for the `Default` desktop and starts y2-wincap again, keeping the connection (the client keeps the last
  picture). When the `Default` desktop comes back, the helper asks y2-wincap to take the whole screen again 1 and 3
  seconds later (`refresh`), as the picture can stay black after unlocking otherwise
- Counting and logging follow SECURE-INPUT.md (no content, no counts of characters or keys)
- The event log can be read by the other users of the machine. The gateway and the helpers therefore write there nothing
  that comes with a switch to the lock screen, a UAC prompt or an elevated window and back (starting and stopping screen
  sharing on a helper, releasing keys, input that was refused in that moment); these records are at Debug

## 6. The secure helper's token

The secure helper is the only code that runs as SYSTEM besides the launcher. To reduce what it can do:

- The launcher starts it with a SYSTEM token from which all privileges except `SeChangeNotifyPrivilege` are removed
  (`CreateRestrictedToken` with `DISABLE_MAX_PRIVILEGE`), at System integrity (needed for the Winlogon desktop).
  DXGI duplication and `SendInput` on the Winlogon desktop work with it. Limit: the token is still that of SYSTEM, which
  owns or may write many objects of the system; removing privileges does not take that away
- A job object: at most two processes (the helper and its y2-wincap), kill on job close, memory limit
- Process mitigation policies (as for the gateway, section 9), set by the launcher for both helpers. y2-wincap gets only
  the restrictions on where DLLs come from: the graphics drivers it loads might not work with the others
- It reads no files besides its executable and system DLLs, writes none, and opens no network sockets
- Alternative to investigate: run it as a dedicated low-privileged account and have the launcher add that account to
  the DACLs of `winsta0` and the Winlogon desktop for the session. This removes SYSTEM from the helper but changes
  desktop security, so it is not the first choice

## 7. Threat model (additions for Windows)

| Threat | What it can do | Mitigation |
|---|---|---|
| W1: the gateway is compromised (remote code execution in the gateway) | Everything the gateway service account can do: read its own data (passkey public keys, audit log), use the network. Through the pipes: send input to the console session, **including the secure desktop** | The gateway has no channel to the launcher, so it cannot start anything or choose what runs. It cannot read the helpers' memory or files. The helpers accept only IPC v1 messages, parsed strictly (fuzzed). The user's desktop is captured for it only with the sign on the screen (section 11). The result is the same as on Linux: a compromised gateway is equivalent to an authenticated remote user |
| W2: another local account (not an administrator) | Squat the pipe names, connect to the pipes, bind the gateway's ports, read the gateway's files | `FILE_FLAG_FIRST_PIPE_INSTANCE`, a protected name for the secure helper and the gateway's server-process check (taking the user helper's name can only keep it from being used, section 2); pipe DACLs; `SO_EXCLUSIVEADDRUSE`; `%ProgramData%\y2-remote` DACLs |
| W3: another process of the same user | As on Linux, out of scope: it can already read the screen and send input as that user. The secure helper and the launcher are not reachable from it | Not weakening the boundary: the user helper has only the user's rights |
| W4: an attacker who can start or replace files in the installation directory | Already an administrator | Out of scope |
| W5: bugs in the secure helper | Code running as SYSTEM | Small scope, restricted token, job object, no file or network access, fuzzed parser. On the normal desktop it injects only while an elevated program's window is in front or under the mouse cursor (releases of keys and buttons excepted), checked on its injection thread before every injection, and it never types Unicode on the secure desktop (D25) |

**Intended behaviour (explicit):** a person who has passed passkey authentication controls the console session,
including the secure desktop. If the signed-in user is an administrator, they can press **Yes** on UAC prompts and so
obtain administrator rights; if the user is a standard user, they can type an administrator's credentials into the UAC
prompt if they know them. They can also sign in at the sign-in screen with credentials they know, and use the windows
of programs that were elevated (D25), as the person at the computer could. This is the purpose of
the secure desktop support, not a vulnerability. The owner should treat passkeys for a Windows host as administrator
credentials when the account is an administrator.

## 8. Go without cgo

| Area | Feasibility |
|---|---|
| Services, events, recovery | `golang.org/x/sys/windows/svc`, `svc/mgr`, `svc/eventlog` |
| Tokens, sessions, processes | `x/sys/windows`: `WTSQueryUserToken`, `DuplicateTokenEx`, `SetTokenInformation`, `CreateProcessAsUser`, job objects |
| Named pipes and checks | `CreateNamedPipe`, `ConnectNamedPipe` are in `x/sys/windows`; `GetNamedPipeClientProcessId` / `ServerProcessId`, `CreateRestrictedToken`, `SendSAS` through `windows.NewLazySystemDLL(...).NewProc` |
| `SendInput`, desktops | user32 through `NewLazySystemDLL` (no cgo) |
| DXGI, D3D11, Media Foundation (COM) | Possible from Go by calling COM vtables with `syscall.SyscallN`, but a large amount of hand-written binding code with manual reference counting |

**Decision (D7)**: keep the gateway, launcher and helpers in Go without cgo, and put capture + encoding into a small
C++ program `y2-wincap.exe` started by the helper (the same structure as Linux, where the Go helper drives
`gst-launch-1.0` and `y2-capture`). It writes Annex-B frames and cursor metadata to a pipe inherited from the helper.
Conditions (the same rules as `y2-capture`):

- Everything it reads from the helper (commands on its standard input) is validated strictly; the helper validates its
  output in turn (frame lengths, start codes, cursor sizes) as it does for `y2-capture`
- Compiler and linker hardening with MSVC: `/GS`, `/guard:cf`, `/Qspectre`, `/sdl`, `/W4 /WX`, `/DYNAMICBASE`,
  `/HIGHENTROPYVA`, `/NXCOMPAT`, `/CETCOMPAT` (CET shadow stack), `/guard:ehcont`; checked on the built binary in CI
  (e.g. with `dumpbin /headers /loadconfig`)
- Tests under AddressSanitizer (`/fsanitize=address`) in CI, and fuzzing of its parsers (libFuzzer with
  `/fsanitize=fuzzer`)
- It runs with the helper's token (and, under the secure helper, the restricted SYSTEM token and job object of
  section 6)

## 9. Hardening (the SR rules on Windows)

| Rule | On Windows |
|---|---|
| SR-01 loopback on both addresses | Shared code, plus `SO_EXCLUSIVEADDRUSE` on every listening socket (set through `net.ListenConfig.Control`), so that no other account can bind the same address and port |
| SR-02, 04, 05, 07, 08, 11, 25 | Shared gateway and client code |
| SR-03 pinned Go, govulncheck | The CI Windows job uses the same Go version and runs govulncheck on the Windows modules |
| SR-06 port taken while stopped | Service recovery: restart after 1 s; a conflict is logged and audited as on Linux |
| SR-09 safe file handling | `%ProgramData%\y2-remote` created by the installer with explicit DACLs and inheritance off; at run time the gateway checks owner and DACL (`GetSecurityInfo`), refuses reparse points (`FILE_FLAG_OPEN_REPARSE_POINT` + attribute check), creates files with an explicit security descriptor, replaces atomically with `MoveFileEx(MOVEFILE_REPLACE_EXISTING \| MOVEFILE_WRITE_THROUGH)` |
| SR-13 provenance | Build provenance attestations; Authenticode signatures on releases |
| SR-14 service hardening | Gateway: virtual account; required-privileges list with only `SeChangeNotifyPrivilege`; service SID type restricted **(verify)**; mitigation policies (`ProcessDynamicCodePolicy`, `ProcessSignaturePolicy` Microsoft-signed only, `ProcessImageLoadPolicy` no remote / low-label images, extension points disabled). Child processes are not forbidden: the gateway runs the `tailscale` command. Launcher: no network, no IPC, the same mitigations |
| SR-19 no markup | Applies to a future settings GUI |

## 10. Distribution and signing

- **MSI** (`packaging/windows/`, built with WiX Toolset 5 by `build-msi.ps1`):
  - installs to `%ProgramFiles%\y2-remote` and registers the two services, with recovery actions, and for the gateway
    its own account, the required-privileges list and the restricted service SID
  - creates `%ProgramData%\y2-remote` with its access rights (`gateway.exe service-layout`). An existing directory that
    does not pass the checks is refused, and the installation is rolled back
  - adds two firewall rules (inbound UDP and TCP) for the gateway executable, from the addresses of the tailnet only
  - an update replaces the programs and starts the services again; if it fails, the old version is put back
  - removing y2-remote keeps `%ProgramData%\y2-remote` (configuration, passkeys, audit log). To remove these too, delete
    the directory as an administrator
  - settings go into `%ProgramData%\y2-remote\gateway.conf`, written by an administrator
    ([CONFIGURATION.md](CONFIGURATION.md)); the only option on the service's command line is the web directory
  - it does not set the SAS policy: Ctrl+Alt+Del is not implemented
  - it does not check the Windows version; only Windows 11 (x64) is supported
  - CI builds it, and installs, updates and removes it on the runner (`test-msi.ps1`)
- **Code signing**: the first version is an unsigned trial version (**decision D8, 2026-12-23**), so Windows warns that
  it does not know the publisher. How to check the download is in [WINDOWS.md](WINDOWS.md#2-check-the-file). `build-msi.ps1` calls a signing
  script for the executables and the installer if one is given (`Y2_SIGN_SCRIPT`)
- `uiAccess` is not used (**decision, 2026-12-23**)

## 11. The physical screen

Everything done remotely is visible on the host's monitor, and anyone at the host can type at the same time.

| Option | Scale |
|---|---|
| Accept and document it (**decision D10**) | None |
| Blank the monitor while connected (turn the display off with `SC_MONITORPOWER`) | Small, but capture of a powered-off output may stop **(verify)**; not reliable |
| An Indirect Display Driver (virtual monitor) and capture of that monitor while the physical one is off | Large: a user-mode driver (UMDF), its own signing (attestation signing through the Windows hardware program), installation and support |
| Use a separate session (as Remote Desktop does) | Not possible on Windows client editions (one interactive session) |

### The sign and the stop button

While the screen is shared, the user helper shows a small window on the user's desktop: "This screen is being shared" and "Stop
sharing" (`internal/indicator`). It is the counterpart of the indicator in GNOME's top bar.

- **A window of the user helper itself**, not a program of its own. It has the rights of the signed-in user and never those of
  SYSTEM. The program that captures the screen is the one that shows the sign, so ending one ends the other, and there is no
  channel between the two that another program could use. Considered and not chosen: a separate program (a way to end only the
  sign), a window of the secure helper (a window of SYSTEM on a desktop that the user's programs share), a notification icon
  (Windows hides new ones)
- **Not shared without the sign**: `capture_start` first opens it. If that fails, nothing is captured and `capture_closed` is sent.
  Every 0.5 seconds the helper puts the window back (hidden, minimized, made transparent or cut, no longer topmost, the button
  disabled or renamed). If no look finds it as it should be for about 3 seconds, because it cannot be shown or because it had to be
  put back every time, sharing stops. The price is that sharing can stop without need; "Reconnect" starts it again
- **All the button can do is stop.** Any program of the same user can press it, which costs a "Reconnect". Starting to share or
  changing a setting is not possible from there. After it, the video, clipboard and input of the period end at once, also in the
  middle of a long text, and the gateway stops the secure helper too, also when a UAC prompt comes up in the same moment
- **After a stop** it is as on Linux ([IPC.md](IPC.md) section 9.3): it stays stopped until "Reconnect" is pressed on a device, and
  after the third stop within 5 minutes sharing cannot be started for 5 minutes. The helper and the gateway both count
- **The secure desktop** (lock screen, sign-in screen, UAC prompt) shows no sign: that would be a window of SYSTEM next to the
  password box. Sharing goes on there, as it is needed for signing in from a device. The time does not count towards the 3
  seconds, and the sign is back with the user's desktop. When another user signs in, the helper of that session shows its own
- **The secure helper sends pictures and the cursor only while the secure desktop is the input desktop.** It checks that itself for
  every frame, whatever the gateway asks for. If it was capturing already when the desktop switched, it starts with a new
  keyframe about 0.2 seconds later. The user's desktop is captured for the gateway by the user helper alone, and so only with the
  sign. What Windows itself puts on the secure desktop is sent: behind a UAC prompt, that is a dimmed picture of the user's desktop
- The window does not take the focus (`WS_EX_NOACTIVATE`), is not in the taskbar, ignores `WM_CLOSE`, and can be dragged within the
  primary monitor: every move is limited to it before it happens (`WM_WINDOWPOSCHANGING`). It is part of the captured picture, so it
  can also be moved and pressed from the device
- Not covered: the sign tells the person at the computer, it does not hold back whoever has a passkey and wants to hide it. The
  device moves the same pointer and can make the button hard to press (what helps then: Ctrl+Alt+Del at the computer, or
  unplugging the network). Another topmost window or an application that fills the screen can be over it, a program can show a
  false sign, and a program of the same user can do more than that anyway
- **(verify)** on a real desktop: the looks at different scales, cloaking on virtual desktops, full-screen applications, several
  monitors

## 12. Test environment

A Windows 11 Enterprise evaluation VM (libvirt, UEFI with Secure Boot, TPM 2.0 emulated by swtpm) on the Linux
development host, on its own NAT network that cannot reach other virtual networks or the local network, with the
OpenSSH server enabled for key-based login. The evaluation period (90 days) is enough for development; the VM is rebuilt
from the script when it expires.

The executables used for the tests (gateway.exe, y2-remotectl.exe, helper-windows.exe, y2-remote-launcher.exe and the
hardened y2-wincap.exe) are uploaded by the CI windows job as the artifact `y2-remote-windows` (kept for 7 days), with
SHA256SUMS and BUILDINFO (Go version and commit); the same values are printed in the job log. The Go parts are built
with `-trimpath -buildvcs=false` as in the Makefile, and `.gitattributes` keeps LF line endings in a Windows
checkout (embedded files and the Go build IDs depend on the source bytes), so a build of the same commit with the same Go on another machine
gives the same bytes.
