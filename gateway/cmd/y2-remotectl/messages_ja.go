package main

// messagesJA holds the Japanese translations of the CLI messages (see i18n.go).
// Keys are the English format strings exactly as written in the code; keep the fmt verbs identical and in the same order.
// TestCatalogComplete checks that every message has a translation and that nothing here is unused.
var messagesJA = map[string]string{
	// usage
	`Usage:
  y2-remotectl status [--json]                        show the gateway status
  y2-remotectl config list [--json]                   list the settings
  y2-remotectl config get <key> [--json]              show one setting
  y2-remotectl config set <key>=<value> ... [--yes]   change settings (asks first when a restart is needed)
  y2-remotectl config unset <key> ... [--yes]         reset settings to their defaults
  y2-remotectl config confirm                         keep the pending change
  y2-remotectl config revert [--yes]                  undo the pending change
  y2-remotectl recover                                while the gateway is stopped, restore the configuration file from before the pending change
  y2-remotectl shell [status] [--json]                show whether terminals can be opened, and by which passkeys
  y2-remotectl shell allow <passkey>                  let a passkey open a terminal on this computer
  y2-remotectl shell deny <passkey>                   take that back
  y2-remotectl shell close                            disconnect all terminals
Common flags:
  --json            print JSON
  --yes             do not ask (required for changes that need a restart when not run from a terminal)
  --admin-socket P  admin socket (default $XDG_RUNTIME_DIR/y2-remote/admin.sock)
  --config FILE     recover only: the configuration file, if the gateway is started with -config
Exit codes: 0 success, 1 failure, 2 usage or invalid value, 3 cannot connect to the gateway, 4 declined at the prompt
`: `使い方:
  y2-remotectl status [--json]                       ゲートウェイの状態
  y2-remotectl config list [--json]                  設定の一覧
  y2-remotectl config get <項目> [--json]             1 つの項目
  y2-remotectl config set <項目>=<値> … [--yes]       設定を変更する（再起動が必要な変更は確認する）
  y2-remotectl config unset <項目> … [--yes]          既定に戻す
  y2-remotectl config confirm                        確定待ちの変更を確定する
  y2-remotectl config revert [--yes]                 確定待ちの変更を取り消す
  y2-remotectl recover                               ゲートウェイの停止中に、設定ファイルを確定待ちの変更の前に戻す
  y2-remotectl shell [status] [--json]               ターミナルを使用できるかと、許可しているパスキーを表示する
  y2-remotectl shell allow <パスキー>                 このコンピューターのターミナルを開くことを、パスキーに許可する
  y2-remotectl shell deny <パスキー>                  その許可を取り消す
  y2-remotectl shell close                           開いているターミナルをすべて切断する
共通のフラグ:
  --json            JSON で出力する
  --yes             確認を省略する（ターミナル以外から実行するときは、再起動が必要な変更に必須）
  --admin-socket P  管理用ソケット（既定 $XDG_RUNTIME_DIR/y2-remote/admin.sock）
  --config FILE     recover だけ：ゲートウェイを -config 付きで起動しているときの設定ファイル
終了コード: 0 成功、1 失敗、2 使い方・値の誤り、3 ゲートウェイに接続できない、4 確認でキャンセルした
`,
	"Write changes as key=value: %q":      "「項目=値」の形式で指定してください: %q",
	"y2-remotectl: invalid arguments: %s": "y2-remotectl: 引数が不正です: %s",

	// shell
	"All terminals are disconnected. Programs in a terminal that is kept go on (to end them: systemctl --user stop y2-remote-terminal.service).": "ターミナルをすべて切断しました。tmux の中のプログラムは動作を続けます（終了するには: systemctl --user stop y2-remote-terminal.service）。",
	"Terminals are off: the service that opens them is not running.":                                                                             "ターミナルは使用できません。ターミナルを開くサービスが動いていません。",
	"To use them, set shell = true in gateway.conf, restart the gateway, and run: systemctl --user enable --now y2-remote-shell.service":         "使うには、gateway.conf に shell = true と書いてゲートウェイを再起動し、次を実行してください: systemctl --user enable --now y2-remote-shell.service",
	"Terminals open now: %d":                                              "開いているターミナル: %d",
	"While the desktop is locked: allowed":                                "画面のロック中: 開ける",
	"While the desktop is locked: refused":                                "画面のロック中: 開けない",
	"tmux is not installed: a terminal ends when the device disconnects.": "tmux がインストールされていないため、デバイスとの接続が切れるとターミナルも終了します。",
	"Passkeys:":   "パスキー:",
	"allowed":     "許可",
	"not allowed": "不許可",
	"No passkey is called %q (see: y2-remotectl shell status).":                                                  "%q という名前のパスキーはありません（一覧: y2-remotectl shell status）。",
	"More than one passkey is called %q. Give the beginning of its ID instead (see: y2-remotectl shell status).": "%q という名前のパスキーが複数あります。代わりに ID の先頭を指定してください（一覧: y2-remotectl shell status）。",
	"Passkey %.12s, enrolled on %s": "パスキー %.12s（登録: %s）",
	"The passkey %q may now open a terminal. Whoever uses it can do on this computer everything that you can.": "パスキー %q でターミナルを開けるようになりました。このパスキーを使う人は、あなたがこのコンピューターでできることをすべて実行できます。",
	"The passkey %q may not open terminals any more. One that it has open is disconnected.":                    "パスキー %q ではターミナルを開けなくなりました。開いているターミナルは切断されます。",

	// connection
	"You may not manage the gateway. On Windows, run this from a terminal opened as administrator.": "ゲートウェイを管理する権限がありません。Windows では、管理者として開いたターミナルから実行してください。",
	"The gateway is not running (cannot connect to the admin socket).":                              "ゲートウェイが動いていません（管理用ソケットに接続できません）。",
	"To start it: systemctl --user start y2-remote-gateway.service":                                 "起動するには: systemctl --user start y2-remote-gateway.service",

	// status
	"Gateway: running (PID %d, version %s, started %s)":                   "ゲートウェイ: 動作中（PID %d、バージョン %s、起動 %s）",
	"Allowed network %s: listening":                                       "許可したネットワーク %s: 待ち受け中",
	"Tailscale: listening":                                                "Tailscale: 待ち受け中",
	"Tailscale: not listening (%s)":                                       "Tailscale: 待ち受けていません（%s）",
	"Allowed network %s: not listening (%s)":                              "許可したネットワーク %s: 待ち受けていません（%s）",
	"  What to do: y2-remote-gateway doctor":                              "  対処方法を調べるには: y2-remote-gateway doctor",
	"Connected clients: %d":                                               "接続中のデバイス: %d",
	"Sound: a device is listening to the sound of this computer":          "音: デバイスが、このコンピューターの音を聞いています",
	"Helper: connected":                                                   "ヘルパー: 接続中",
	"Helper: not connected":                                               "ヘルパー: 未接続",
	"Configuration file: %s":                                              "設定ファイル: %s",
	"Configuration file: none (-config none; settings cannot be changed)": "設定ファイル: 使用しない（-config none。設定は変更できません）",
	"Last change: %s (%s)":                                                "最後の変更の結果: %s（%s）",
	"Pending: %d s left (keep: y2-remotectl config confirm, undo: y2-remotectl config revert)":                                                                               "確定待ち: 残り %d 秒（確定: y2-remotectl config confirm、取り消し: y2-remotectl config revert）",
	"Pending: the previous settings could not be restored; trying again (check the free space and the settings file, or keep the new settings: y2-remotectl config confirm)": "確定待ち: 元の設定に戻せませんでした。再試行しています（空き容量と設定ファイルを確認してください。新しい設定を残すなら: y2-remotectl config confirm）",
	"Pending: starting with the new settings": "確定待ち: 新しい設定で起動しています",
	"kept (%s)": "確定（%s）",
	"undone":    "取り消し",
	"reverted because it was not confirmed in time":                      "期限までに確定されず元に戻した",
	"reverted because the gateway could not start with the new settings": "新しい設定で起動できず元に戻した",
	"reverted by recover": "recover で元に戻した",
	"reverted":            "元に戻した",
	"not reverted, because the configuration file was edited after the change": "変更後に設定ファイルが編集されていたため、元に戻さなかった",
	"(empty)": "（空）",

	// list
	"default":             "既定",
	"system settings":     "システム設定",
	"user settings":       "ユーザー設定",
	"configuration file":  "設定ファイル",
	"command line":        "コマンドライン",
	"Unknown setting: %s": "不明な項目です: %s",
	"# Server settings":   "# サーバーの設定",
	"# Client defaults":   "# デバイスの既定値",
	"restart":             "再起動",
	"locked":              "変更不可",

	// set / confirm / revert / recover
	"Cannot ask because this is not run from a terminal. Add --yes.": "ターミナルから実行していないため確認できません。--yes を付けてください。",
	"yes":                         "はい",
	"Cancelled.":                  "キャンセルしました。",
	"Cannot change the settings:": "変更できません:",
	"Note:":                       "注意:",
	"This change restarts the gateway. Connected clients (%d) will be disconnected.\n" +
		"Unless you keep it within %d s after the restart (y2-remotectl config confirm, the settings app, or a client connected with the new settings), the previous settings are restored. Continue?": "この変更にはゲートウェイの再起動が必要です。接続中のデバイス（%d 台）は切断されます。\n" +
		"再起動後 %d 秒以内に確定（y2-remotectl config confirm、設定アプリ、新しい設定で接続したデバイス）しないと、元の設定に戻します。続けますか？",
	"Changed (takes effect for new connections).": "変更しました（次の接続から有効になります）。",
	"Restarting the gateway...":                   "ゲートウェイを再起動しています…",
	"Started with the new settings.":              "新しい設定で起動しました。",
	"The gateway could not start with the new settings; the previous settings were restored (%s).":                             "新しい設定では起動できなかったため、元の設定に戻しました（%s）。",
	"Could not confirm that the gateway restarted. Check with y2-remotectl status and journalctl --user -u y2-remote-gateway.": "ゲートウェイの再起動を確認できませんでした。y2-remotectl status と journalctl --user -u y2-remote-gateway で確認してください。",
	"Kept the settings change.":   "設定の変更を確定しました。",
	"There is no pending change.": "確定待ちの変更はありません。",
	"This restores the previous settings and restarts the gateway. Connected clients (%d) will be disconnected. Continue?": "元の設定に戻してゲートウェイを再起動します。接続中のデバイス（%d 台）は切断されます。続けますか？",
	"Restoring the previous settings and restarting the gateway.":                                                          "元の設定に戻し、ゲートウェイを再起動します。",
	"The gateway is running. Use y2-remotectl config revert instead.":                                                      "ゲートウェイが動いています。y2-remotectl config revert を使ってください。",
	"Cannot tell whether the gateway has stopped. Stop it first:":                                                          "ゲートウェイが停止しているか確認できません。先に停止してください:",
	"If the gateway is started with -config, give the same file with --config.":                                            "ゲートウェイを -config 付きで起動しているときは、同じファイルを --config で指定してください。",
	"Cannot restore:": "元に戻せません:",
	"The configuration file %s was edited after the change, so it was left as it is. The change is no longer pending.": "設定ファイル %s は、変更後に編集されていたため、そのまま残しました。確定待ちは終了しました。",
	"Restored the configuration file %s to its content before the change.":                                             "設定ファイル %s を、変更前の内容に戻しました。",
	"  %s: %s (undone value %s)": "  %s: %s（取り消した値 %s）",
}
