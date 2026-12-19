"""y2-remote-settings: read and write the gateway's settings in a GUI (docs/SETTINGS.md).

Talks to the gateway only through its admin socket (never writes the settings file directly).
protocol, model, i18n and pofile do not depend on GTK (tested headless). The window is in app.
"""

APP_ID = "io.github.jyz002xyz.Y2RemoteSettings"
BY = "y2-remote-settings"
