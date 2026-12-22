#!/bin/sh
# Post-install step of the y2-remote package. It does not change system settings (enabling the headless session and
# so on is done by the user choosing and running the scripts in /usr/share/y2-remote/contrib/system/). It only does
# these two things, and says so if a script installed earlier from contrib/system is out of date:
#   1. create the system group y2-remote-tls, which may read the TLS private key (only if it does not exist)
#   2. create the certificate directory /etc/y2-remote/tls (root:y2-remote-tls, 0750; only if it does not exist)
# User units are not enabled (the user enables them with systemctl --user enable).
set -e
if ! getent group y2-remote-tls >/dev/null 2>&1; then
  if command -v groupadd >/dev/null 2>&1; then
    groupadd --system y2-remote-tls
  else
    addgroup --system y2-remote-tls
  fi
fi
if [ ! -d /etc/y2-remote/tls ]; then
  install -d -m 0750 -o root -g y2-remote-tls /etc/y2-remote/tls
fi
# setup-headless-session.sh --auto-resume copies this script outside the package; an update does not reach the copy
resume=/usr/local/libexec/y2-remote/headless-resume
if [ -f "$resume" ] && ! cmp -s "$resume" /usr/share/y2-remote/contrib/system/headless-resume.sh; then
  echo "y2-remote: $resume is from another version. To update it, run again:"
  echo "  sudo bash /usr/share/y2-remote/contrib/system/setup-headless-session.sh --auto-resume"
fi
exit 0
