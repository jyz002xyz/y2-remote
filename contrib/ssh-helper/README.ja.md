# ほかのマシンの helper を ssh で使う

[English](README.md)

このユーザーユニットで、あるマシンのゲートウェイが、ほかのマシン（たとえば、ゲートウェイのホストから ssh で届く
仮想マシン）の helper を使えます。ゲートウェイは変えません：いつもの helper のソケット
（`$XDG_RUNTIME_DIR/y2-remote/helper.sock`）につなぐと、systemd が接続ごとに ssh を 1 本起動し、ssh がその接続を
ほかのマシンの helper のソケットにつなぎます。ssh の転送は使わないので、鍵をこの一つのコマンドだけに絞れます。

このためのゲートウェイは、専用の利用者で動かします（いつものゲートウェイと並ぶ 2 つ目のインスタンス：ポート、証明書、
設定は別）。その利用者では、手元の helper を動かさないでください（同じソケットを使います）。

## helper を動かすマシンで

1. 画面を共有する利用者で、いつもどおり helper を動かします（`y2-remote-helper.service`）。
2. `socat` を入れます。
3. その利用者の `~/.ssh/authorized_keys` で、ゲートウェイの鍵には helper のソケットに届くことだけを許します：

   ```
   from="<ゲートウェイのホストのアドレス>",restrict,command="/usr/bin/socat - UNIX-CONNECT:/run/user/<uid>/y2-remote/helper.sock" ssh-ed25519 AAAA... <コメント>
   ```

   - `restrict` は、転送・エージェント・X11・端末を切ります。`command=` は、クライアントが求めたもの（`sftp` も）を
     置き換えます
   - Unix ソケットの転送だけを許すつもりで `permitopen`・`permitlisten` を使わないでください：OpenSSH は行き先の一覧を
     Unix ソケットの転送にも当てるので断られ、一覧がなければ TCP のどの行き先にも開きます
   - `sshd_config` の `PermitTunnel no`（既定）を保ちます：10.5 より前の OpenSSH の一部の版では、`restrict` が
     トンネルの転送に効きません

## ゲートウェイのマシンで（ゲートウェイの利用者で）

1. このためだけの鍵を作り（`ssh-keygen -t ed25519 -f ~/.ssh/id_y2_helper -N ''`）、公開鍵を上のとおりほかのマシンに
   足します。
2. ほかのマシンのホスト鍵だけを入れた known_hosts のファイルを作ります（指紋を、ほかのマシンで表示したものと
   比べます。初回の接続で信じる形にはしません）。
3. `ssh-helper.env.example` を `~/.config/y2-remote/ssh-helper.env`（0600）に写して埋めます。
4. `y2-remote-ssh-helper.socket` と `y2-remote-ssh-helper@.service` を `~/.config/systemd/user/` に写し、次を実行します：

   ```
   systemctl --user daemon-reload
   systemctl --user enable --now y2-remote-ssh-helper.socket
   ```

5. この利用者のゲートウェイ（`y2-remote-gateway.service`、専用の設定）を起動します。ログインなしで動かし続けるには、
   その利用者の linger を有効にします（root で `loginctl enable-linger <利用者>`）。

## 動き

- ゲートウェイは、起動したときと切断のたびにつなぎます。接続ごとに ssh が 1 本で、どちらかが閉じると終わります
- ほかのマシンの helper が動いていないと、ssh はつながってすぐ終わります。ゲートウェイは、そのたびに待ちを長くします
  （30 秒まで。[IPC.md](../../docs/IPC.ja.md) の 3 節）ので、毎秒 ssh が起動することにはなりません
- ゲートウェイが確かめるのは、ソケットの相手が自分と同じ利用者で動いていること（ここでは systemd、次に ssh）だけです。
  相手が正しいマシンの正しい helper であることは、固定したホスト鍵と、絞った鍵で守ります
- ほかのマシンがさらされている（たとえば、信頼できないサイトを見るマシン）なら、その helper は手元の helper より
  信頼の低いものとして扱います：必要になるまで、このゲートウェイの設定でクリップボードの共有を切ります
