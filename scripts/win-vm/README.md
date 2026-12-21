# End-to-end checks on a Windows test machine

[日本語版](README.ja.md)

Tools for checking the Windows version from a Linux host the way a person would use it: a browser connects to the
gateway on a Windows test machine (a virtual machine), and every key, click and committed text goes through the web
client and its DataChannels. The machine's state is read over ssh, without typing or clicking there.

| File | Runs on | What it does |
|---|---|---|
| `e2e-start.sh DIR` | Linux host | Copies the two PowerShell scripts to the machine, makes a one-time enrollment URL there, and starts `e2e-client.mjs` in the background with its command socket `DIR/client.sock` |
| `e2e-client.mjs` | Linux host (Node 22, Chrome) | Headless Chrome with a temporary profile and a virtual authenticator: registers the test passkey `auto-e2e`, connects, and then takes commands (below) |
| `vm-enroll.ps1` | Test machine, elevated | `gateway enroll --admin --label auto-e2e`; the URL goes to a file only |
| `vm-probe.ps1` | Test machine, over ssh | Reads the input desktop, the foreground window (process, integrity level), the IME of that window, held modifier keys and buttons, and the text of Notepad windows; prints the y2-remote lines of the event log; closes the Notepad, regedit and cmd windows started since a given time |

## Before

- The gateway and the launcher run as services on the machine (`scripts/windows/install-services.ps1`).
- The gateway listens on 127.0.0.1:28443 (HTTP) and 28444 (ICE) of the machine, with RP ID `localhost`; an ssh tunnel
  carries both ports to 127.0.0.1 of the host.
- The machine's work folder (`%USERPROFILE%\y2work` by default) holds `run-as-task.ps1`, which runs a script of that
  folder as an elevated scheduled task of the test administrator and prints its output.
- Environment: `Y2_VM` (user@address), `Y2_VM_KEY` (the ssh key for it).

## Use

```sh
scripts/win-vm/e2e-start.sh "$DIR"
c() { curl -s --unix-socket "$DIR/client.sock" -d "$1" http://x/do; }
c '{"op":"key","code":"KeyR","mods":["MetaLeft"]}'      # Win+R
c '{"op":"type","text":"notepad"}'                      # letters, digits and spaces as keys
c '{"op":"key","code":"Enter","mods":["ControlLeft","ShiftLeft"]}'
c '{"op":"click","x":538,"y":564}'                      # host pixels; "button", "to":[x,y] (drag), "hold"
c '{"op":"text","text":"あいう"}'                        # committed text; "compose" first goes through composition
c '{"op":"status"}'                                     # connection, video frames, notices
c '{"op":"trace"}'                                      # what the page sent since the last trace (text as its length)
c '{"op":"keyrow"}'                                     # show the key row (also without the keyboard) and list its buttons
c '{"op":"row","id":"meta","hold":700}'                 # press a key row button: a long press of Win opens the Start menu
c '{"op":"shot","path":"/somewhere/private.png"}'       # a screenshot of the page; remove it after looking
ssh … 'powershell -File %USERPROFILE%\y2work\vm-probe.ps1 state'
c '{"op":"quit"}'                                       # removes the passkey auto-e2e and ends
```

Other ops: `down`, `up` (one key), `move`, `wheel`, `focus`, `release`, `sleep`.

## Secrets and cleanup

- The enrollment URL carries a one-time token. It is never printed: it is written to a file on the machine, copied
  into a private local file and removed on the machine at once, and the local file is removed once the client has read
  it.
- `quit` (and SIGTERM) removes every passkey labeled `auto-e2e` through the logged-in session. If the client dies
  before that, remove it from the `/admin` page of another administrator's session.
- The client's Chrome profile is a temporary folder, removed when the client ends.
- Screenshots and the probe's Notepad text are test input only; keep screenshots outside the repository and remove
  them after the check.
