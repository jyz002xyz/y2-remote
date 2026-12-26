# A helper on another machine, through ssh

[日本語版](README.ja.md)

These user units let a gateway on one machine use the helper of another machine (for example a virtual machine that
the gateway's host can reach with ssh). The gateway is not changed: it connects to its usual helper socket
(`$XDG_RUNTIME_DIR/y2-remote/helper.sock`), where systemd starts one ssh per connection, and ssh joins the connection
to the helper's socket on the other machine. No ssh forwarding is used, so the key can be limited to that one command.

Run the gateway for this as its own user (a second instance next to the usual one: its own port, certificate and
settings), and do not run a local helper for that user (both would use the same socket).

## On the machine that runs the helper

1. Run the helper as usual for the user whose desktop is shared (`y2-remote-helper.service`).
2. Install `socat`.
3. In that user's `~/.ssh/authorized_keys`, allow the gateway's key only to reach the helper's socket:

   ```
   from="<gateway host address>",restrict,command="/usr/bin/socat - UNIX-CONNECT:/run/user/<uid>/y2-remote/helper.sock" ssh-ed25519 AAAA... <comment>
   ```

   - `restrict` turns off forwarding, the agent, X11 and the terminal; `command=` replaces whatever the client asks
     to run (also `sftp`)
   - Do not use `permitopen`/`permitlisten` to try to allow only a Unix socket forward: OpenSSH applies the
     destination list to Unix socket forwards too, so they are refused, and without such a list every TCP destination
     is open
   - Keep `PermitTunnel no` (the default) in `sshd_config`: some OpenSSH versions before 10.5 do not apply `restrict`
     to tunnel forwarding

## On the gateway's machine (as the gateway's user)

1. Create a key for this alone (`ssh-keygen -t ed25519 -f ~/.ssh/id_y2_helper -N ''`) and add its public half on the
   other machine as above.
2. Put the other machine's host key alone into a known_hosts file (compare its fingerprint with the one shown on the
   other machine; no trust on first use).
3. Copy `ssh-helper.env.example` to `~/.config/y2-remote/ssh-helper.env` (mode 0600) and fill it in.
4. Copy `y2-remote-ssh-helper.socket` and `y2-remote-ssh-helper@.service` to `~/.config/systemd/user/`, then:

   ```
   systemctl --user daemon-reload
   systemctl --user enable --now y2-remote-ssh-helper.socket
   ```

5. Start the gateway for this user (`y2-remote-gateway.service`, with its own settings). To keep both running without
   a login, enable lingering for the user (`loginctl enable-linger <user>`, as root).

## Behaviour

- The gateway connects when it starts and after every disconnect. Each connection is one ssh process; it ends when
  either side closes
- When the helper on the other machine is not running, ssh connects and ends at once. The gateway then waits longer
  each time (up to 30 seconds; [IPC.md](../../docs/IPC.md) section 3), so this does not become an ssh start every
  second
- The gateway checks only that the socket's peer runs as its own user (here: systemd, then ssh). That the other end is
  the right machine and the right helper rests on the pinned host key and on the restricted key
- Treat the helper of another machine as less trusted than a local one if that machine is exposed (for example a
  machine used to visit untrusted sites): set `helper-trust = low` and `host-layout` in this gateway's settings
  ([CONFIGURATION.md](../../docs/CONFIGURATION.md)), and turn clipboard sharing off until you need it
