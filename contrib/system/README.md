# Procedures that change system settings (optional)

[日本語版](README.ja.md)

The scripts here **change system settings**. Installing the package does not run them
(the package only places them in `/usr/share/y2-remote/contrib/system/`). Read them, pick only the ones you need, and run them as root.
All of them are idempotent (safe to run repeatedly) and can be undone.

The y2-remote core (gateway and helper) works without them: on your regular desktop (after removing the helper's condition with a drop-in),
or in the local setup.

| Script | What it changes | Undo |
|---|---|---|
| `setup-headless-session.sh [--auto-resume] <user>` | Enables the GDM headless session (`gnome-headless-session@<user>.service`). `--auto-resume` installs a mechanism that resumes the headless session when the local session ends (`/usr/local/libexec/y2-remote/headless-resume`, `/etc/systemd/system/y2-remote-headless-resume@.{path,service}`) | `teardown-headless-session.sh <user>` |
| `headless-static-user.sh <user>` | Installs a drop-in that runs the headless session unit as a dedicated system user `y2-headless` (primary group gdm, no login) instead of DynamicUser | `headless-static-user.sh --restore <user>` |
| `lid-ignore.sh` | Makes logind ignore the laptop lid switch (`/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf`) | `lid-ignore.sh --restore` |
| `disable-system-rdp.sh [--clear-credentials]` | Disables gnome-remote-desktop's system RDP (3389/tcp), closing the RDP password entry point | `disable-system-rdp.sh --restore` (cleared credentials are not restored) |

## About the headless session

- The helper runs inside a GNOME session with no physical monitor, instead of the machine's own screen (seat0). Remote operation does not appear on the machine's screen
- Verified with GDM 50's `gnome-headless-session@.service`. GDM versions without this unit cannot use it
- On Ubuntu, the system bus (dbus-daemon) may fail to resolve DynamicUser's transient UID to a name, and the unit fails to start with
  "Failed: The connection is closed". In that case, run `headless-static-user.sh` first
- The headless session starts with automatic login, so the GNOME login keyring is not unlocked. Unlocking the screen lock requires the user's password
  (you can use the "As keys" field in y2-remote's HUD details)
- A local login and a headless session for the same user cannot be used at the same time (GDM refuses)

## Example (Ubuntu 26.04)

```sh
cd /usr/share/y2-remote/contrib/system      # contrib/system when working from source
sudo bash ./headless-static-user.sh "$USER"
sudo bash ./setup-headless-session.sh --auto-resume "$USER"
# once verified (optional)
sudo bash ./lid-ignore.sh
sudo bash ./disable-system-rdp.sh
```

For `--auto-resume`, the decision script is copied to root-owned `/usr/local/libexec/y2-remote/` before use, so that it is never run from a location the user can modify.
After updating the scripts, run `setup-headless-session.sh` again to refresh the copy.

## Tests (no root required)

```sh
./contrib/system/test-root-scripts.sh       # tests lid-ignore.sh and disable-system-rdp.sh inside a namespace
./contrib/system/test-headless-resume.sh    # tests the resume decision and is-headless-session.sh with fake commands
```
