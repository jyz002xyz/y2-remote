# Windows のホスト：試用版

[English](WINDOWS.md)

Windows のパソコンに y2-remote をインストールし、使い、更新し、削除する方法です。設計は
[HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) にあります。

**これは試用版です。インストーラーに署名はありません。** そのため Windows は、誰が作ったものかを示せず、開くときに
そのことを知らせます（[警告について](#警告について)）。インストールするのは、[ファイルを確かめた](#2-ファイルを確かめる)後に、
自分で管理しているパソコンだけにしてください。

**パソコンの前にいる人には、共有中だと分かる印が出ません。** 端末がつながっていても画面には何も出ず、止めるボタンもありません。
画面に映るものは、すべて端末から見えます。ほかの人も使うパソコンなら、そのことを伝え、使う間は [y2-remote を止めて](#共有を止める)ください。

**信頼できない人のアカウントがあるパソコンには向きません。** 誰がサインインしていても、パソコンの画面に出ているものが端末に
映ります。ほかのアカウントの人は、端末がつながった時刻をイベントログで読めます。また、y2-remote が動いていない間に、
使うポートや名前を先に取ることができます。そうなると、y2-remote が動かないか、端末が、信頼しているアドレスでその人のページを開いてしまいます。

## できること

- Windows 11（x64）。ほかの版では試していません
- **Tailscale だけです。** 端末からは、自分の tailnet を通ってつながります。自分の VPN や LAN（`listen = network:…`）に
  対応しているのは Linux だけです。インストーラーが加えるファイアウォールの規則も、tailnet のアドレスだけを通します
- 映像、マウス、キーボード、日本語の入力、指の操作、文字と画像のクリップボード。ファイルのクリップボードと音声はありません
- ロック画面と、管理者の確認の画面（UAC）。Ctrl+Alt+Del は送りません
- パソコンの前で使うセッションだけです。リモートデスクトップのセッションは共有しません

端末から行うことは、すべてパソコンの画面に映ります。その前にいる人は、誰でも同時にマウスとキーボードを使えます。

## 1. 始める前に

- パソコンの管理者のアカウント
- パソコンと端末の両方に Tailscale（[インストールの方法](https://tailscale.com/download)）。どちらもログインし、tailnet で
  [MagicDNS と HTTPS の証明書](https://tailscale.com/kb/1153/enabling-https)を有効にしておきます。
  **証明書を取ると、パソコンの名前と tailnet の名前が公開され、取り消せません。** 先に
  [証明書の選び方](../README.ja.md#証明書の選び方)を読んでください
- 下の確認に使う、GitHub のコマンドラインツール：`winget install --id GitHub.cli` の後、新しいターミナルで `gh auth login`

## 2. ファイルを確かめる

`y2-remote_<version>_amd64.msi` と `SHA256SUMS` を、[Releases](https://github.com/jyz002xyz/y2-remote/releases) から
ダウンロードします。ほかの場所からは取らないでください。**インストーラーは、まだ開きません。**
2 つのファイルがあるフォルダーで、PowerShell を使います。

```powershell
$msi = 'y2-remote_<version>_amd64.msi'

# 1. 最後までダウンロードできている：True と出ること
(Get-FileHash -Algorithm SHA256 $msi).Hash -eq ((Select-String -Path SHA256SUMS -SimpleMatch $msi).Line -split '\s+')[0]

# 2. このリポジトリのリリースのワークフローが作ったファイルである：エラーなしで終わること
gh attestation verify $msi --repo jyz002xyz/y2-remote `
  --signer-workflow jyz002xyz/y2-remote/.github/workflows/release.yml --source-ref refs/tags/v<version>
```

すり替えられたファイルを見つけるのは、2 つ目の確認です。インストーラーをすり替えられる人は、`SHA256SUMS` もすり替えられます。
2 つ目の確認で分かるのは、その版の公開されたソースコードから GitHub が作ったファイルだということです。プログラムに欠陥がない
ことの証明ではなく、Microsoft などの第三者が調べたという意味でもありません。

**どちらかの確認に失敗したら、ファイルを開かないでください。** 消してダウンロードし直し、それでも失敗するときは
[知らせてください](../SECURITY.ja.md)。

## 警告について

インストーラーに署名がないので、Windows は出どころを確かめられません。次の表示が出ることがあります。

| 表示 | 意味 |
|---|---|
| ブラウザの「一般的にダウンロードされていません」 | ダウンロードした人がまだ少ない、という意味です。中身については何も言っていません |
| 「Windows によって PC が保護されました」（SmartScreen）、「不明な発行元」 | Windows は、このファイルのことも、作った人のことも知りません |
| 「この不明な発行元からのアプリがデバイスに変更を加えることを許可しますか？」 | インストーラーが管理者の権限を求めていて、名前の入った署名がありません |

これらの警告は正しいものです。Windows は本当に知らないのです。誰かがすり替えたファイルでも、同じ表示が出ます。
ですから、警告は先に進んでよい理由にはならず、避ける方法を探すものでもありません。本物かどうかを見分けるのは、
まさにそのファイルについて行った、2 章の確認です。確認していないとき、確かでないときは、実行しないほうを選んでください。

- 警告に出たファイルの名前が、確かめたファイルと違うときは、やめてください
- ウイルス対策ソフトがこのファイルを報告したときは、やめて、[知らせてください](../SECURITY.ja.md)
- Windows が実行の選択肢を出さないとき（スマート アプリ コントロールや、組織の決まり）は、そのパソコンでこの版は使えません。
  **y2-remote のために、スマート アプリ コントロール、SmartScreen、ウイルス対策ソフトを切らないでください。** 署名のある版を待ってください
- 会社や学校のパソコンでは、先に管理している人に尋ねてください

## 3. インストールと設定

インストーラーを開きます。Windows といっしょに起動する 2 つのサービス（`y2-remote-gateway` と `y2-remote-launcher`）と、
tailnet のアドレスだけを通すファイアウォールの規則 2 つが登録されます。

続いて、**ターミナルを管理者として開きます**（「スタート」を右クリック →「ターミナル（管理者）」）。ここから先は、すべてその中で
行います。管理者でないプログラムは、これらの設定を変えられません。

1. tailnet でのパソコンの名前とアドレスを調べます。名前は、最後の点を除いたものです

   ```powershell
   (tailscale status --peers=false --json | ConvertFrom-Json).Self.DNSName
   tailscale ip -4
   ```

2. `notepad "$env:ProgramData\y2-remote\gateway.conf"` で設定ファイルを作り、自分の値で書きます

   ```ini
   ice-ip = 100.101.102.103
   rp-id = host1.tailnet-example.ts.net
   allow-host = host1.tailnet-example.ts.net
   ```

   設定の一覧は [CONFIGURATION.ja.md](CONFIGURATION.ja.md) にあります

3. ゲートウェイを起動し直し、tailnet の中だけに、Tailscale で HTTPS を用意します（インターネットに公開する
   `tailscale funnel` は使わないでください）

   ```powershell
   Restart-Service y2-remote-gateway
   tailscale serve --bg --https=443 http://127.0.0.1:8443
   ```

4. パスキーを登録します。表示されたアドレス（1 回だけ、10 分間有効）を、端末で開きます

   ```powershell
   & "$env:ProgramFiles\y2-remote\gateway.exe" enroll --admin --label phone
   ```

5. 次からは、端末で `https://host1.tailnet-example.ts.net/` を開いてログインします

パソコンを再起動した後、誰もサインインしていないうちからつなぐには、Tailscale の設定で「Run unattended」も有効にします。
有効にしないと、サインインするまで Tailscale がつながりません。

### 共有を止める

ほかの人がパソコンを使うときは、先に y2-remote を止めてください。管理者として開いたターミナルで、次を実行します。

```powershell
tailscale serve --https=443 off
Stop-Service y2-remote-gateway, y2-remote-launcher
```

- つながっている端末はすぐに切れ、誰もつなげなくなります
- 1 行目も、2 行目と同じくらい大事です。実行しないと、y2-remote が止まっている間、パソコンのどのプログラムでも使えるポートへ
  Tailscale が転送を続け、端末は、信頼しているアドレスでそのプログラムのページを開いてしまいます。
  その間に端末でこのアドレスを開いたときは、ブラウザで、このサイトのデータを消してください。残されたものは y2-remote も取り除きますが、
  すべての場合に取り除けるわけではありません。
  また使うときは、先にサービスを始めてから、`tailscale serve --bg --https=443 http://127.0.0.1:8443` を実行します
- `Start-Service y2-remote-gateway, y2-remote-launcher` で始めるまで、止まったままです。ただし、**Windows を再起動すると、自動でまた動きます**
- 再起動の後も止めておくには、`'y2-remote-gateway', 'y2-remote-launcher' | Set-Service -StartupType Disabled` も実行します。
  また使うときは、同じように `Automatic` に戻してから始めます。新しい版をインストールしたときも、また動きます

止めるには管理者の権限が要ります。権限のない人には止められません。タスク マネージャーでプログラムを終了しても、また起動します。
その場合にできるのは、パソコンをネットワークから切り離すか、シャットダウンすることです。

### うまくいかないとき

うまくいかないときは、2 つのプログラムの記録を見ます。自分のネットワークの名前やアドレスが入っているので、
人に見せる前に置き換えてください。

```powershell
Get-WinEvent -MaxEvents 50 -FilterHashtable @{ LogName = 'Application'; ProviderName = 'y2-remote-gateway', 'y2-remote-helper' } |
  Format-List TimeCreated, ProviderName, Message
```

## 4. 更新

新しい版をダウンロードし、2 章のとおりに確かめてから開きます。設定とパスキーは残ります。つながっている端末は切れます。
更新に失敗したときは、前の版に戻ります。

更新の間、y2-remote は止まります。ほかの人のアカウントがあるパソコンでは、[共有を止める](#共有を止める)のとおり、
先に転送を切り、終わってから戻してください。

自動の更新はありません。[Releases](https://github.com/jyz002xyz/y2-remote/releases) を見るか、リポジトリのページの
Watch → Custom → Releases で知らせを受け取ってください。

## 5. 削除

1. ほかで使っていなければ、`tailscale serve --https=443 off`。残しておくと、パソコンのどのプログラムでも使えるポートへ、
   Tailscale が転送を続けます
2. 「設定」→「アプリ」→「インストールされているアプリ」→ y2-remote →「アンインストール」。プログラム、サービス、
   ファイアウォールの規則が消えます
3. 設定、登録したパスキー、監査ログは `%ProgramData%\y2-remote` に残ります。これも完全に消すには、管理者のターミナルで
   `Remove-Item -Recurse "$env:ProgramData\y2-remote"`
4. 端末の側のパスキーも消してください
