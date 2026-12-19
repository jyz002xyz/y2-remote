"""y2-remote-settings：ゲートウェイの設定を GUI で読み書きする（docs/SETTINGS.md）。

ゲートウェイの管理用ソケットだけを通して話す（設定ファイルを直接は書かない）。
protocol と model は GTK に依存しない（ヘッドレスで試験する）。画面は app。
"""

APP_ID = "io.github.jyz002xyz.Y2RemoteSettings"
BY = "y2-remote-settings"
