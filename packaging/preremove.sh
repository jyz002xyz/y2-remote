#!/bin/sh
# Pre-remove step of the y2-remote package. It changes nothing. When the package is removed (not updated), it says what
# goes on without it: the running services, and what the scripts in /usr/share/y2-remote/contrib/system/ have set up
# (those scripts also undo it, and are removed with the package).
case "$1" in
  remove | 0) ;; # deb: remove; rpm: 0 (the last version is removed)
  *) exit 0 ;;
esac
echo "y2-remote: services that are running go on until you stop them. As each user who uses it:"
echo "  systemctl --user disable --now y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service"
echo "  systemctl --user stop y2-remote-terminal.service   # if terminals are open: this ends what runs in them"
echo "y2-remote: if you use tailscale serve for it, turn that off: sudo tailscale serve --https=443 off"
left=
for f in /usr/local/libexec/y2-remote/headless-resume /etc/systemd/system/y2-remote-headless-resume@.path \
  /etc/systemd/system/multi-user.target.wants/gnome-headless-session@*.service \
  /etc/systemd/system/graphical.target.wants/gnome-headless-session@*.service \
  /etc/systemd/system/gnome-headless-session@*.service.d/y2-remote-static-user.conf \
  /etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf; do
  if [ -e "$f" ] || [ -L "$f" ]; then left="$left  $f
"; fi
done
if [ -n "$left" ]; then
  echo "y2-remote: these system settings stay (a headless session goes on starting at every boot):"
  printf '%s' "$left"
  echo "To undo them, install the package again and follow \"Removing\" in /usr/share/doc/y2-remote/docs/CONFIGURATION.md"
fi
exit 0
