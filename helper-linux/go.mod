module github.com/jyz002xyz/y2-remote/helper-linux

go 1.26.0

toolchain go1.26.12

require (
	github.com/coder/websocket v1.8.16
	github.com/godbus/dbus/v5 v5.2.4
	github.com/jyz002xyz/y2-remote/ipc v0.0.0
)

require golang.org/x/sys v0.51.0 // indirect

replace github.com/jyz002xyz/y2-remote/ipc => ../ipc
