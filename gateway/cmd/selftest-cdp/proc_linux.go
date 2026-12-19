//go:build linux

package main

import "syscall"

// setDeathSignal は、selftest-cdp が強制終了（SIGKILL など）されたときに、Chrome の本体も止まるようにする。
// 残った子プロセスとプロファイルは、呼び出し側のスクリプトの trap が片付ける
func setDeathSignal(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGKILL }
