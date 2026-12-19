module github.com/jyz002xyz/y2-remote/helper-windows

go 1.26.0

toolchain go1.26.12

require (
	github.com/jyz002xyz/y2-remote/ipc v0.0.0
	golang.org/x/sys v0.51.0
)

replace github.com/jyz002xyz/y2-remote/ipc => ../ipc
