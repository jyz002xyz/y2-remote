# Secure input: the lock screen and password fields

[日本語版](SECURE-INPUT.ja.md)

**Status: decided by the owner (2026-12-19); implemented on Linux, macOS and Windows.**

## What to know when typing a password

On a phone or tablet, use one of these:

- **The keyboard of y2-remote** ("Keyboard + trackpad" in the Settings tab), straight into the host's password field. It is part of
  the page, so nothing typed on it reaches the learning or the predictions of the device's keyboard. While the HUD
  says "Lock screen" or "Password field", y2-remote's own suggestions and "Learn words" stop too
- **The "As keys" field** in the Input tab. It is a password field for the device as well

**Do not type a password straight into the host's password field with the device's own keyboard.** The device does not know what the
field on the host is for: it takes the characters for ordinary text and may suggest or learn them, and a third-party keyboard sees
them.

The host cannot always recognize a password field, for example a password prompt in a terminal, or a program that runs as
administrator on Windows. On GNOME this can happen in any password field of a program, because GNOME changes the input source there by
itself. While the host recognizes the field, the HUD says "Password field" or "Lock screen". When it does not, use the "As keys" field.
If you use the keyboard of y2-remote there, keep "Learn words" off, as it is by default: when it is on, words of the password may be
kept on the device.

## 1. Problem

Committed text (TEXT) is entered through the input method (the IBus engine `y2-remote-commit`) or by pasting from the
clipboard. Neither works in a password field: GNOME's lock screen and password fields in applications do not use the
input method, so the text does not arrive or arrives as different characters. The soft keyboard of a phone sends
characters as TEXT, so passwords could not be typed there. The key-input field of the HUD (`web/keyinput.js`) works
around this, but the user should be able to type directly.

## 2. Approach

The helper decides whether input goes to a **secure input scene**:

| Scene | Linux (GNOME) |
|---|---|
| `locked` | The session is locked: `org.gnome.ScreenSaver` `GetActive` / `ActiveChanged` (session bus), or the logind session's `LockedHint` (system bus) |
| `password` | The focused field is a password or PIN field: the `y2-remote-commit` engine has focus and the purpose in its `ContentType` property is `IBUS_INPUT_PURPOSE_PASSWORD` (8) or `IBUS_INPUT_PURPOSE_PIN` (9) |
| `normal` | Neither |

In a secure input scene the helper:

- converts each committed text into **keystrokes on the host's keyboard layout** (the gateway's `host-layout`, sent to
  the helper as CONTROL `host_layout`; the detected layout if none was sent), with Shift when needed, using the same
  character table as the key-input field (`ipc/keychars`; `web/keychars.js` is generated from it). Newline and tab
  become Enter and Tab
- **refuses text it cannot type** on that layout (kana, kanji, other symbols): nothing of that TEXT is typed, and the
  client is told "this field cannot take these characters" (CONTROL `secure_input_refused`, without content or
  count). Someone who forgot to turn off the device's Japanese keyboard notices at once
- never uses the clipboard: the clipboard text method is not used and clipboard sharing is paused (offers are refused
  with `locked`, nothing is announced)
- keeps **nothing** of the input: no content, no number of characters, no number of keys, in the log, the audit log or
  the debug log (the helper writes no per-input debug line at all in these scenes). The audit log only gets
  `secure_input_sends`: the number of secure input scenes in which something was typed

When the scene changes (unlocking, moving the focus), the next input uses the normal path at once. The client shows the
scene quietly in the HUD ("Password field: sent as keystrokes", "Lock screen: sent as keystrokes"). The key-input field
stays as a fallback.

### When the scene cannot be determined

| Situation | Handling |
|---|---|
| Neither `org.gnome.ScreenSaver` nor logind answers | Lock state `unknown`: input uses the normal path, but the **clipboard is never used** (no clipboard text method, no clipboard sharing), so that a password can never end up on the clipboard. The HUD says "Lock state unknown: use the key-input field for passwords" |
| IBus is not usable (clipboard text method only) | Password fields in applications cannot be detected (the lock screen still can). The HUD says so once; the key-input field is the fallback |
| The application does not set the purpose of its password field | Not detected; same fallback. GTK, GNOME Shell (St) and Chromium/Firefox set it |
| Another input source is selected on the host. GNOME Shell does this by itself while a password field has the focus | The helper cannot see the field. Right before each committed text it switches back and looks again, so committed text is handled as described above (with the clipboard method too, so the input source is switched back there as well). An application may take a moment to say what the field is for: after switching back, and right after a click, Tab or Enter, the helper waits up to 150 ms for that. An application that takes longer gets the text as for an ordinary field. If IBus is gone or does not answer within 2 seconds, the text is handled as for a password field: only characters on the host's keyboard can then be entered, until IBus answers again. After a restart of IBus, the next text makes the helper connect again; 2 seconds later all text arrives as before. Whether or not IBus was restarted, the scene can stay `normal` although the committed text is treated as above: keys are then counted, clipboard sharing is not paused, and the HUD does not show the password field. Use the key-input field for passwords |

### Order of decisions

- The decision is made **in the helper, at the time of injection**, for every KEY and TEXT, under the lock that guards
  the scene. Scene changes come from D-Bus (IBus sets the engine's `ContentType` and calls its `FocusIn`/`FocusOut` in the
  helper's own process; ScreenSaver and logind send signals), and for TEXT the lock state is also read synchronously
  when the cached state is `normal`
- Counting is done by the helper for the same reason: a helper that declares the `input_counts` capability counts keys
  and committed text itself and reports them when the gateway asks (CONTROL `input_counts_request` → `input_counts`,
  counts since the previous request). The gateway then does not count keys or text, and does not write its per-input
  debug line for keys and text. So input typed just after a scene change can never be counted or logged by the gateway
  before the helper has decided

## 3. Messages

| Message | Direction | Fields |
|---|---|---|
| CONTROL `input_scene` | helper → gateway → client | `scene`: `normal` / `locked` / `password` / `unknown` (lock state unknown; from the Windows helper: it cannot be told whether a password field has the focus). Sent when screen sharing starts and on every change |
| CONTROL `secure_input_refused` | helper → gateway → client | none (no content, no count) |
| CONTROL `host_layout` | gateway → helper | `layout`: `us` / `jp` (sent at `capture_start` and when the setting changes) |
| CONTROL `input_counts_request` | gateway → helper | none |
| CONTROL `input_counts` | helper → gateway | `counts`: `keys`, `text_ibus`, `text_ibus_chars`, `text_clipboard`, `text_clipboard_chars`, `secure_input_sends` (since the previous request) |

Capabilities: `secure_input` (the helper detects scenes and sends `input_scene`), `input_counts`.

## 4. macOS and Windows

| | macOS | Windows |
|---|---|---|
| `locked` | `CGSessionCopyCurrentDictionary` → `CGSSessionScreenIsLocked` (D5: the lock screen itself is not handled in the first version, so input is refused while locked) | The secure desktop (Winlogon: lock screen, UAC) is active: handled by the secure helper, which only ever types keystrokes. While the secure helper is not in use, the user helper reports `locked` for any input desktop other than `Default` and refuses input there (the client asks to unlock it at the computer when `secure_desktop` is not declared) |
| `password` | `IsSecureEventInputEnabled()` (password fields turn on Secure Event Input) | UI Automation: the focused element's `IsPassword` property (user helper) |
| Keystrokes | `CGEvent` key codes for the host's layout (JIS/US) instead of Unicode string events | `SendInput` scan codes for the host's layout instead of `KEYEVENTF_UNICODE` |
| Clipboard | Not used in these scenes | Not used in these scenes (the secure desktop has its own clipboard anyway) |

See [HELPER-MACOS.md](HELPER-MACOS.md) section 6 and [HELPER-WINDOWS.md](HELPER-WINDOWS.md) section 5.

## 5. Testing

- Unit tests: scene decisions, the character table (JIS and US, symbols), refusal, the order of scene changes against
  input, counts and logs (no content, characters or keys)
- With a temporary helper against a headless session: reading the lock state and detecting a password field
- Typing into the real lock screen is not automated (it would try to unlock the session): the owner checks it on a real
  device with the checklist in the report
