# Changelog

[日本語版](CHANGELOG.ja.md)

Versions follow [Semantic Versioning](https://semver.org/). Until 1.0.0, settings and behavior may change between versions.

## Unreleased

- The big keyboard: after a slide on the keys there is more time for the tap that clicks (2.5 seconds instead of 0.7; you choose it in the
  Settings tab), and the strip above the keys shows large buttons for a left and a right click, one to go back to typing at once, and the time
  left. After a click the keys type at once. The second tap of a double click may come within 0.35 seconds, at the same place. While the
  finger that slid rests on the keys, a tap of another one on the keys clicks. "Save diagnostics" keeps the kinds of the first touches after a slide
  ([Changing server settings](docs/SETTINGS.md))
- The own keyboard has its special keys where a Mac has them, also on a phone, where the letters are big. You can swap Control and Caps Lock
  with one press, and choose what each special key does ("Special keys…" in the Settings tab). The keyboard of earlier versions is still
  there: choose "Full keyboard" for "Keys" in the Settings tab. If you chose the full keyboard or the big keys before, nothing changes
- A touch bar above the own keyboard: buttons with pictures for copy, paste, the previous app, all windows, play or pause and the volume of
  the host, where the suggested words are while you type. You choose what is in it, or switch it off, under "Buttons…" in the Settings tab
  ([Changing server settings](docs/SETTINGS.md))
- The low trackpad bar under the own keyboard is gone, and the keys are taller. Where a slide on the keys does not move the pointer, the strip above
  them is a trackpad (a password field, a lock screen), or you hold Space (a modifier is on). To have the bar back, choose "Low bar" for
  "Trackpad" in the Settings tab. If you chose something there before, nothing changes ([Changing server settings](docs/SETTINGS.md))
- On a slow or busy phone, two quick taps on a modifier (Ctrl, Shift …) lock it, a short tap is not taken for a long press (which could
  enter Enter twice), and a slide on the keys is not taken for a drag: what counts is when the finger touched, not when the page got to
  it. The same goes for the trackpad of the own keyboard, and a drag on the video no longer becomes a right click this way.
  In the terminal, two quick taps on Ctrl, Alt or Shift, a short tap on Space and a tap on the text are taken for what they are as well
- In a window of 720 px and wider, the status line and the buttons between the video and the own keyboard share one line
- Your own tmux works in the terminal: `tmux new -s name` is no longer refused with "sessions should be nested with care", and the
  sessions are the same as over SSH. A terminal that is open during the update has this only after you end it with `exit`
  ([Terminals](docs/TERMINAL.md#your-own-tmux))
- "Save diagnostics" has a field for a note. It is kept with the diagnostics on the host, and is not sent anywhere else
- The marks of the status line (input blocked, a password field, the sound that is on) are no longer cut off by a long notice there, and "…" is
  seen also where the buttons beside it do not fit
- While the browser has zoomed the whole page: a screen in the shape of the device is not asked for in the size of the zoomed page, the
  pointer stays where it was for the next click of the trackpad, and you are told when composed text is not sent

## 0.2.0-rc.1

The first pre-release of 0.2.0. It lists everything that has changed since 0.1.0-rc.5, also the fixes that 0.1.0, which is still being
prepared, contains too. The limits of 0.1.0-rc.5 still apply. To update on Linux, install the new .deb in the same way and restart the services as your user
([Updating](docs/CONFIGURATION.md#updating)). On Windows, open the new installer ([Update](docs/WINDOWS.md#4-update)). Settings and passkeys are kept.

- An experiment: a terminal on the host, in the same page. It is off until you switch it on, on the host, and allow each passkey there; every
  time, the device asks for the passkey again. It also works on a server without a desktop, with a package that you build yourself for now
  ([A server without a desktop](docs/TERMINAL.md#a-server-without-a-desktop)). Read [Terminals](docs/TERMINAL.md) first. Linux only.
  The new settings in `gateway.conf` are `shell`, `shell-when-locked` and `shell-socket`; remove them before you go back to an older version
- "Set Up y2-remote" in the settings window (or `y2-remote-settings --guide`) is a guide for the first setup: it looks for what is
  missing, shows every file before writing it, and ends with a QR code for your device. It shows commands that need root and never runs
  them ([Installation](README.md#installation-packages))
- The settings window in Japanese no longer shows "、" and "。" in the middle of their squares on a system without a Japanese locale
- The gateway and the helper are started again after a crash. The user units took a crash for a mistake in the configuration, after which
  they do not restart: the computer could then not be reached until someone restarted the service. A mistake in the configuration now ends
  with exit code 78 instead of 2. After 5 crashes within 10 minutes they stay stopped
  ([Configuration files](docs/CONFIGURATION.md#1-configuration-files)). The change needs `systemctl --user daemon-reload` after the update, as in the instructions,
  and if you copied a whole unit to `~/.config/systemd/user/`, make your copy again ([Updating](docs/CONFIGURATION.md#updating))
- A value in `gateway.conf` that the gateway cannot use now stops the service (exit code 78). Before, the user unit tried again and again
- `lock-after-use`: if you are logged in at the machine and have a headless session as well, neither is locked, because it is not certain which
  of them would be. The device now shows a notice when the session will not be locked, or could not be. The lock that is due no longer gets
  lost if `helper.conf` puts `socket` in another directory and cannot be read ([Locking after use](docs/CONFIGURATION.md#locking-after-use))
- The optional file system sandboxing: the log now says so when it has no effect. Copy the two drop-ins again for this
- The helper goes on running if the system ends its encoder because memory has run out
- The audit log says when the gateway gives up after too many crashes, and is where `audit-log` says also when the configuration file cannot
  be used ([Audit log](docs/SETTINGS.md#5-audit-log))
- Fixed: on iPhone and iPad, the whole page could get zoomed when one finger was in the panel (for example in the Status tab) and others touched
  the keys or something else, and it could not be zoomed out again. If the page gets zoomed all the same, "Reset page size" appears at the top.
  It opens the page again and connects again: the sound is off afterwards, and a transfer in progress stops.
  An open terminal closes; without `tmux` on the computer it ends, and the button asks for a second press first.
  While the page is zoomed, the pointer, the keys and text are not sent, neither to the screen nor to the terminal: a click could land in the
  wrong place
- Fixed: where the panel does not fit, such as on a phone held sideways or with the keyboard open, it jumped back to its top while you were
  scrolling in it, for example when something in the status line changed. The status line and the warning now stay in sight there (where
  there is room for one of them only, the warning)
- While the sound is paused because the connection is too slow, the status line says "Sound paused". Before, nothing showed there that
  the computer goes on recording its sound
- A tablet whose keyboard was taken off after the page was opened now stops the sound in the background, like any other tablet
- With `also-listen`, the gateway looks at the owner of its Tailscale address at every connection, not only every 10 seconds
- A settings change on trial: if you write the previous settings back into the file yourself and then choose to keep the change, the status
  now says that the file was edited. It said "reverted" while the new settings were still in use
- Your own buttons show the keys they send below their name
- Right after the keyboard has opened or closed by itself, or the buttons of the bar have moved because of the host's clipboard, a tap does
  nothing for 0.4 seconds: it was aimed at what was there before
- Windows: `gateway.exe`, run by hand, does not start with the service's settings, and its `check-config` and `doctor` open only files on
  this computer for them ([Configuration](docs/CONFIGURATION.md))
- The .deb contains the public key for an apt repository that is being prepared (`/usr/share/keyrings/y2-remote.asc`). Nothing uses it until you
  add that repository yourself
- Corrected in the documents: the optional file system sandboxing has no effect with the default settings of Ubuntu 26.04, and nothing says
  so. If you use it, check it with the new command in [Configuration and usage](docs/CONFIGURATION.md)

## 0.1.0-rc.5

The fifth trial version. The limits of 0.1.0-rc.1 still apply, except that Linux hosts do not need Tailscale and can send their sound,
and that there is a package for Windows. To update on Linux, install the new .deb in the same way and restart the services as your user
([Updating](docs/CONFIGURATION.md#updating)). Settings and passkeys are kept.

- `also-listen = network` listens on Tailscale and on your LAN or VPN at the same time, so that a device at home connects without Tailscale
  ([Over the LAN at home](docs/CONFIGURATION.md#over-the-lan-at-home-over-tailscale-elsewhere)). Linux only
- "Listen to the computer" in the Settings tab: a device can hear what the host plays. It is off until you switch it on, each time you
  open the page. The microphone is never recorded. `sound = false` turns it off for all devices ([Sound](docs/ARCHITECTURE.md#sound)).
  Linux only
- **The own keyboard behaves differently.** A slide on the keys now moves the pointer, and a tap right after it clicks. The trackpad below the
  keys is a low bar, and the keys are taller ([Client](docs/SETTINGS.md#8-client)). To have it as it was, set "Slide on the keys" to "Types
  English words" and "Trackpad" to "Full height" in the Settings tab. Swipe typing now works only with that choice
- "Fit to this device" in the Settings tab gives a headless session a screen in the shape of your phone, tablet or window, with
  text that can be read, also after turning the device. Off by default. Windows that had to shrink do not grow back
  ([The size of the screen](docs/ARCHITECTURE.md#the-size-of-the-screen)). Linux only
- `lock-after-use = headless` in `helper.conf` locks a headless session a minute after the last device has left; you unlock it from a device.
  It is off by default, and never locks the desktop in front of the machine
  ([Locking after use](docs/CONFIGURATION.md#locking-after-use)). Linux only
- "Buttons…" in the Settings tab puts your own buttons for shortcuts under the bar's buttons, for each operating system of the host
  ([Client](docs/SETTINGS.md#8-client))
- "Open by itself" in the Settings tab: the page's own keyboard opens when you tap into a text field of the host, and closes when you
  leave it. Off unless you switch it on ([Client](docs/SETTINGS.md#8-client)). Linux only
- "Practice" in the Settings tab, and "Log in and practice first" on the login page: seven short exercises for the touch gestures and the
  keyboard, with a computer that exists only in the browser. Your own computer is not used ([Client](docs/SETTINGS.md#8-client))
- When there is no picture, the page says why if the computer can tell: its screen is off (Linux), screen recording is not allowed
  (macOS), or capturing failed
- When a touch device's clipboard could not be read twice, a box appears: hold a finger on it and choose "Paste" to send text,
  pictures or files ([Clipboard](docs/CLIPBOARD.md))
- Headless sessions: the first tap after connecting now arrives. It was always lost before
- A configuration file that you edited after a change of the settings is no longer overwritten when that change is undone
- The check that a Tailscale address in `listen` belongs to Tailscale is stricter. The gateway now refuses to start with an address of the
  virtual machines of ChromeOS (`100.115.92.0/23`), or of an interface that is not a tunnel and not named `tailscale…`
- When undoing a change of the settings was interrupted, "Keep these settings" no longer reports success although the previous settings are in use
- When the allowed network comes and goes all the time, the audit log no longer fills up with it
- With `helper-trust = low` and a `clipboard-rate` below 2 MiB/s, large images and texts always timed out. They now arrive
- On wide screens the settings of the page are in two columns. In one column they did not all fit on a half folded phone with the keyboard open
- On a phone held sideways, some lists and buttons of the Settings tab were hidden behind "…" (the language among them), and the last ones
  were under the home indicator of an iPhone. The same happened with larger text
- On a phone held sideways, the buttons of the bar moved when the frame rate changed between one and two digits, so a tap could press the wrong one
- When the page was busy, a long press on the picture could become a left click instead of a right click, and two slow taps a double click
- Windows: the installer and the list of installed apps now say "trial version"
- Windows: `tailscale` in the settings now runs only the program in Tailscale's own directory, not one found through `PATH`
- Windows: `gateway check-config` works for an administrator. It always refused the configuration of the installed service
- Windows: the gateway starts again 1 second after a change of the settings that needs a restart, instead of 5
- The Japanese wording of the pages, the settings app and the commands has been revised
- Documentation: [how to go back to the previous version](docs/CONFIGURATION.md#going-back-to-the-previous-version)

## 0.1.0-rc.4

The fourth trial version. The limits of 0.1.0-rc.1 still apply, except that Linux hosts do not need Tailscale and that there is a
package for Windows. To update on Linux, install the new .deb in the same way and restart the services as your user
([Updating](docs/CONFIGURATION.md#updating)). Settings and passkeys are kept.

- `helper-trust = low` is for a host that may be taken over, such as a virtual machine used to open untrusted files: nothing copied
  there reaches your device's clipboard without a tap ([Configuration](docs/CONFIGURATION.md))
- "Gestures…" in the Settings tab chooses what a long press, a three-finger tap and four-finger swipes do, and the speed and direction
  of scrolling. The choices are kept for your passkey, so your other browsers get them too ([Client](docs/SETTINGS.md#8-client))
- Text from an input method no longer goes through the clipboard for a whole connection now and then, because switching to the direct
  method had failed once at the start
- When IBus is restarted on the host, text from an input method arrives again a few seconds later. You had to reconnect before
- What you typed or clicked while the connection was interrupted for more than about 5 seconds no longer reaches the host late, when the
  connection is back. The page says that it was not sent
- Documentation: the .deb also works on Debian 13, and how to use the optional sandbox drop-ins with the package's configuration files
- Windows 11 (x64) hosts: a trial version, through Tailscale only. The installer is not signed: read
  [docs/WINDOWS.md](docs/WINDOWS.md) before opening it
- Windows: a sign at the top of the screen says that it is being shared, and its button stops that. The screen is not shared
  without the sign; the exceptions, such as Task View and the lock screen, are in
  [The sign on the screen](docs/WINDOWS.md#the-sign-on-the-screen)
- Windows and macOS: the gateway refuses to start with `listen = network:…`, which is implemented on Linux only. It ran without
  listening before
- Windows: `gateway enroll` and `y2-remotectl` now have to be run as administrator
- Windows: password fields on the normal desktop are recognized. Text for them is typed as keystrokes, and the clipboard is not
  exchanged meanwhile. While it cannot be told whether a field is one for passwords, text does not go through the clipboard either
- Windows: connecting no longer sends what was copied on the computer before
- Windows: the event log, which other users of the computer can read, no longer shows when the screen was locked or a UAC prompt was open
- Windows: the services and helpers run with more of the restrictions that Windows offers, and another account can no longer take the
  name of the secure helper's pipe

## 0.1.0-rc.3

The third pre-release. The limitations of 0.1.0-rc.1 still apply, except that Tailscale is no longer the only way to connect. To
update, install the new .deb the same way and restart the services as your own user ([Updating](docs/CONFIGURATION.md#updating)).
Settings and passkeys are kept, and nothing changes in where the gateway listens unless you set `allow-network`.

- The gateway can listen on your own WireGuard (or TUN) VPN instead of Tailscale: `listen = network:8443` with `allow-network`.
  It listens only while the VPN is up ([Your own VPN](docs/CONFIGURATION.md#your-own-vpn-wireguard)). Linux only
- It can also listen on your own LAN, only while it recognizes that network. Every device in the LAN then reaches the login page: read
  [Your own LAN](docs/CONFIGURATION.md#your-own-lan-wi-fi-or-wired) first. Linux only
- `y2-remote-gateway networks` prints the settings for the networks the host is connected to, and `y2-remote-gateway doctor` looks for
  what keeps devices from connecting and says what to do
- "Learn words": the words learned so far are forgotten once, because older versions learned them by looser rules. "Forget learned
  words" and the switch now also apply to other tabs of the same browser, and a word next to a punctuation mark without a space is
  not learned
- Many sources that hold a few connections each no longer push out the connections of your own browser while it loads the page
- Japanese and other text from an input method now also arrives right after you went to another text field on the host. It was sometimes
  lost before, mostly noticed in Chrome and Chromium
- Text committed into a password field of an application is now typed as keys, as documented, and is refused if it cannot be typed.
  Password fields were not recognized before; what is still not covered is in
  [When the scene cannot be determined](docs/SECURE-INPUT.md#when-the-scene-cannot-be-determined)
- Headless sessions: the first letter you type after connecting now arrives. It was usually lost before
- Sharing could go on when a device connected again right after the stop button was pressed on the host. It now stays stopped until
  "Reconnect" is pressed
- Keeping new settings after the gateway got halfway through reverting them really keeps them
- The audit log names the sources with the most failures also when their lines are left out
- Documentation: do not make devices trust a self-signed certificate
- Not tried on real hardware yet: that the gateway recognizes the network again after the computer slept. It was tried in virtual
  machines only

## 0.1.0-rc.2

The second pre-release. The limitations of 0.1.0-rc.1 still apply. To update, install the new .deb the same way and restart the
services as your own user ([Updating](docs/CONFIGURATION.md#updating)). Settings and passkeys are kept.

- When the screen is locked while a device is connected, the notice on the device now says that the lock ended screen sharing. As
  before, sharing starts again only with "Reconnect", after unlocking
- Windows (not packaged yet): a renewed TLS certificate is noticed also when its files have the same time and size as the old ones
- Connections are now limited per source as well as in total, and the lines about failures in the audit log have a limit, so that many
  attempts from elsewhere get less in the way of your own login, a connection in use and older records
- When a settings change cannot be reverted because the previous settings cannot be written back, the browser, the settings app and
  `y2-remotectl status` say so while the gateway tries again
- "Learn words" (off by default) learns a word only as part of a sentence
- On a phone, long labels on the Settings tab no longer run into the control next to them. How the cursor is drawn is
  shown there only while it differs from the setting
- Plainer wording on the page, mostly in Japanese. "Save diagnostics" now also keeps the technical steps of connecting
- Documentation: corrections where the documents on settings, the clipboard and secure input differed from what the program does
- Documentation: how to install Tailscale, that the HTTPS certificate makes the machine's name public, the wait when the page is
  opened for the first time, what to do after the screen was locked, and removing everything the package created
- Documentation: which certificates can be used, including one from your own certificate authority, and the risks when you use
  y2-remote with what you can do about them. The Japanese documents for users were rewritten to read naturally

## 0.1.0-rc.1

The first pre-release, for trying it out. The .deb is for Ubuntu 26.04 (GNOME, amd64).

What it does:

- Shows and operates a GNOME (Wayland) desktop from Chrome, Edge, Firefox, or Safari on iPhone/iPad, with no app to install
- H.264 video over WebRTC, with hardware encoding when VA-API is available
- Login with passkeys only
- Text input through the device's own keyboard or IME, and an on-screen keyboard
- Clipboard sharing in both directions (text, images, files)
- Shares either the desktop you normally use or a GDM headless session
- Settings that can be changed while running, with `y2-remotectl` or the settings app

Known limitations:

- From another device it can be used only through Tailscale. A plain LAN or another VPN does not work in this version
- While the screen of the desktop you normally use is locked, GNOME does not share it: there is no picture, and it cannot be
  unlocked from the device. A headless session can be unlocked from the device
- Safari asks for each paste: press "Paste" in its bubble when you send the device's clipboard to the host
- No sound, and one owner per host: it is not made for sharing a host between people
- There is no package for Windows, macOS, or other Linux distributions
