# Windows hosts: the trial version

[日本語版](WINDOWS.ja.md)

How to install, use, update and remove y2-remote on a Windows computer. The design is in
[HELPER-WINDOWS.md](HELPER-WINDOWS.md).

**This is a trial version. The installer is not signed.** Windows therefore cannot tell you who made it, and says so
when you open it ([The warnings](#the-warnings)). Install it only after [checking the file](#2-check-the-file), and only
on a computer that you manage yourself.

**While the screen is shared, a small sign says so at the top of the computer's screen**, with a button that
[stops sharing](#the-sign-on-the-screen). It is not shown on the lock screen, the sign-in screen and administrator prompts, and an
application that fills the screen can cover it. Everything on the screen can be seen from the device. If other people use the
computer, tell them, and [stop y2-remote](#stop-y2-remote) while they do.

**It is not meant for a computer on which people you do not trust have an account.** The device shows whatever is on the
screen of the computer, whoever is signed in there. The other accounts can read in the event log when devices connected, and
can take the port or the names that y2-remote uses while it is not running. It then does not work, or your devices open a page
of theirs under the address they trust.

## What works

- Windows 11 (x64). Nothing else has been tried
- **Tailscale only.** Devices reach the computer through your tailnet. Your own VPN and your own LAN
  (`listen = network:…`) are implemented on Linux only, and the firewall rules of the installer let in addresses of the
  tailnet only
- The picture, mouse, keyboard, Japanese text, touch gestures, and the clipboard for text and images. Not the clipboard
  for files, and no sound
- The lock screen and administrator prompts (UAC). Ctrl+Alt+Del is not sent
- The session at the computer itself. Remote Desktop sessions are not shared

Everything you do from a device is visible on the computer's screen, and anyone there can use the mouse and the keyboard
at the same time.

## 1. Before you start

- An administrator account on the computer
- Tailscale on the computer and on the device ([how to install it](https://tailscale.com/download)), logged in on both, with
  [MagicDNS and HTTPS certificates](https://tailscale.com/kb/1153/enabling-https) enabled in your tailnet.
  **The certificate makes the computer's name and your tailnet's name public for good.** Read
  [Choosing a certificate](../README.md#choosing-a-certificate) first
- GitHub's command-line tool, for the check below: `winget install --id GitHub.cli`, then `gh auth login` in a new terminal

## 2. Check the file

Download `y2-remote_<version>_amd64.msi` and `SHA256SUMS` from
[Releases](https://github.com/jyz002xyz/y2-remote/releases), and from nowhere else. **Do not open the installer yet.**
In PowerShell, in the folder with the two files:

```powershell
$msi = 'y2-remote_<version>_amd64.msi'

# 1. The download is complete: this must print True
(Get-FileHash -Algorithm SHA256 $msi).Hash -eq ((Select-String -Path SHA256SUMS -SimpleMatch $msi).Line -split '\s+')[0]

# 2. The file was built by this repository's release workflow: this must end without an error
gh attestation verify $msi --repo jyz002xyz/y2-remote `
  --signer-workflow jyz002xyz/y2-remote/.github/workflows/release.yml --source-ref refs/tags/v<version>
```

The second check is the one that finds an exchanged file: whoever can exchange the installer can exchange `SHA256SUMS`
too. It proves that GitHub built the file from the public source code of that version. It does not prove that the program has no
faults, and it is no judgement by Microsoft or anyone else.

**If either check fails, do not open the file.** Delete it, download it again, and if it fails again,
[report it](../SECURITY.md).

## The warnings

Because the installer is not signed, Windows cannot check where it comes from. You may see:

| What you see | What it means |
|---|---|
| The browser says that the file is not commonly downloaded | Few people have downloaded it so far. It says nothing about the contents |
| "Windows protected your PC" (SmartScreen), "Unknown publisher" | Windows knows neither the file nor who made it |
| "Do you want to allow this app from an unknown publisher to make changes to your device?" | The installer asks for administrator rights, and has no signature with a name |

These warnings are right: Windows really does not know. They look the same for a file that someone has exchanged. So they are
no reason to go on, and no reason to look for a way around them. What tells the two apart is the check in section 2,
for this very file. If you have not done it, or are not sure about it, choose not to run the installer.

- If the names in a warning are not those of the file you checked, stop
- If your antivirus program reports the file, stop and [report it](../SECURITY.md)
- If Windows does not offer to run the file at all (Smart App Control, or the rules of your organization), this version
  cannot be used on that computer. **Do not turn off Smart App Control, SmartScreen or your antivirus program for y2-remote.**
  Wait for a signed version
- On a computer that belongs to your employer or school, ask those who manage it first

## 3. Install and set up

Open the installer. It registers two services, `y2-remote-gateway` and `y2-remote-launcher`, which start with
Windows, and two firewall rules for addresses of the tailnet.

Then open **Terminal as administrator** (right-click Start → Terminal (Admin)). Everything below runs there: other
programs of the computer cannot change these settings.

1. Look up the computer's name and address in the tailnet. The name is without the final dot

   ```powershell
   (tailscale status --peers=false --json | ConvertFrom-Json).Self.DNSName
   tailscale ip -4
   ```

2. Write the configuration with `notepad "$env:ProgramData\y2-remote\gateway.conf"`, with your values:

   ```ini
   ice-ip = 100.101.102.103
   rp-id = host1.tailnet-example.ts.net
   allow-host = host1.tailnet-example.ts.net
   ```

   All settings are in [CONFIGURATION.md](CONFIGURATION.md)

3. Restart the gateway, and let Tailscale provide HTTPS, inside your tailnet only (do not use `tailscale funnel`, which exposes
   it to the internet)

   ```powershell
   Restart-Service y2-remote-gateway
   tailscale serve --bg --https=443 http://127.0.0.1:8443
   ```

4. Register a passkey. Open the printed address (single use, valid for 10 minutes) on the device

   ```powershell
   & "$env:ProgramFiles\y2-remote\gateway.exe" enroll --admin --label phone
   ```

5. From then on, open `https://host1.tailnet-example.ts.net/` on the device and log in

To connect after a restart before anybody has signed in, also turn on "Run unattended" in Tailscale's preferences. Without
it, Tailscale connects only once somebody signs in.

### Typing from a device

- **Japanese shows as boxes (□)**: on an English Windows this happens in programs whose font has no Japanese characters, such as
  Notepad with its default font, Consolas. The text itself is correct. In the program's settings, choose a font that has them, such
  as Yu Gothic UI or MS Gothic
- **Passwords**: type them straight into the password field with the keyboard of y2-remote ("Keyboard + trackpad" in the Settings
  tab), or send them from the "As keys" field in the Input tab. Do not type them into the host's password field with the device's own
  keyboard: the device may suggest or learn them ([Secure input](SECURE-INPUT.md#what-to-know-when-typing-a-password))

### The sign on the screen

"This screen is being shared" and the button "Stop sharing" are shown while a device sees the screen. Drag the sign away if it
covers something; it stays on the main monitor. It is part of the picture on the device too, and can be moved and pressed from there.

- Anyone at the computer can press the button. Sharing ends at once, and stays stopped until somebody presses "Reconnect" on a
  registered device. Restarting the gateway or signing in as another user does not start it again
- After the third time within 5 minutes, sharing cannot be started again for 5 minutes
- The button does not stop y2-remote: a registered device can start sharing again. To prevent that, [stop y2-remote](#stop-y2-remote)
- The device moves the same mouse pointer. If it keeps you from pressing the button, press Ctrl+Alt+Del and lock the computer or
  sign out. A registered device still sees the lock screen then; to end that too, [stop y2-remote](#stop-y2-remote) or unplug the
  network
- y2-remote does not share your desktop without the sign. If the sign cannot be shown for about 3 seconds, or something hides it
  again and again for that long, sharing stops, and the device says that it was stopped on the host. Press "Reconnect" there
- One exception: while Task View (Windows key + Tab) is open, the sign cannot be seen, but sharing goes on. The sign is back when
  Task View is closed
- The lock screen, the sign-in screen and the prompts of User Account Control are shared without a sign. Behind such a prompt
  Windows shows a dimmed picture of the desktop
- The sign tells the person at the computer. It does not hold back whoever has a registered passkey and wants to hide it, for
  example behind another window, nor programs: one that runs as the same user can cover it, press the button, or show a sign of its
  own

### Stop y2-remote

Stop y2-remote when somebody else is going to use the computer. In a terminal as administrator:

```powershell
tailscale serve --https=443 off
Stop-Service y2-remote-gateway, y2-remote-launcher
```

- Connected devices are disconnected at once, and nobody can connect
- The first line matters as much as the second. Without it, Tailscale goes on forwarding to a port that any program on the computer
  can use while y2-remote is stopped, and your devices would open that program's page under the address they trust.
  If a device opened the address meanwhile, always delete the data of this site in its browser, and **do not log in or open an
  enrollment URL there before that**, even if y2-remote seems to be back: y2-remote removes what the other page may have left
  there, but cannot do so in every case. If you already did, follow
  [these steps](CONFIGURATION.md#if-you-logged-in-on-a-page-of-another-program). On Windows, restart the gateway with
  `Restart-Service y2-remote-gateway`, and register a passkey as in section 3.
  To use y2-remote again, start the services first, and then run `tailscale serve --bg --https=443 http://127.0.0.1:8443`
- They stay stopped until you start them with `Start-Service y2-remote-gateway, y2-remote-launcher`, or **until Windows
  restarts: then they start again by themselves**
- To keep them stopped after a restart too, also run
  `'y2-remote-gateway', 'y2-remote-launcher' | Set-Service -StartupType Disabled`. To use y2-remote again, set `Automatic` in the same
  way and start them. Installing an update also starts them again

This needs administrator rights. Somebody without them cannot stop y2-remote: ending its programs in Task Manager does not help,
because they are started again. They can disconnect the computer from the network, or shut it down.

### If it does not work

If it does not work, look at the records of both programs. They contain names and addresses of your network: replace
them before you show them to others.

```powershell
Get-WinEvent -MaxEvents 50 -FilterHashtable @{ LogName = 'Application'; ProviderName = 'y2-remote-gateway', 'y2-remote-helper' } |
  Format-List TimeCreated, ProviderName, Message
```

## 4. Update

Download and check the new version as in section 2, and open it. Settings and passkeys stay. Connected devices are
disconnected. If the update fails, the old version is put back.

**Look at the version in the file name before you open it.** Windows does not tell the pre-releases of one version (such as 0.1.0-rc.4 and
0.1.0-rc.5) and that version itself apart: an older one is installed over a newer one without a warning, and the list of installed
apps shows 0.1.0 for all of them.

y2-remote is stopped while it is updated. If other people have an account on the computer, turn the forwarding off before, and on
again afterwards, as in [Stop y2-remote](#stop-y2-remote).

There are no automatic updates. Look at [Releases](https://github.com/jyz002xyz/y2-remote/releases), or choose Watch → Custom →
Releases on the repository's page.

## 5. Remove

1. `tailscale serve --https=443 off`, if nothing else of yours uses it. Otherwise Tailscale goes on forwarding to a port that
   any program on the computer could then use
2. Settings → Apps → Installed apps → y2-remote (trial version) → Uninstall. This removes the programs, the services and the firewall rules
3. Your settings, the registered passkeys and the audit log stay in `%ProgramData%\y2-remote`. Part of it is open to the gateway's
   service only, so an administrator has to take it over before deleting it. To delete all of it for good, in PowerShell as
   administrator:

   ```powershell
   takeown /F "$env:ProgramData\y2-remote" /R /A /D Y
   icacls "$env:ProgramData\y2-remote" /reset /T /C /Q
   Remove-Item -Recurse -Force "$env:ProgramData\y2-remote"
   ```
4. Delete the passkey on your devices too
