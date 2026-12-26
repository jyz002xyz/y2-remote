//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procSetProcessMitigationPolicy = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetProcessMitigationPolicy")

// HardenProcess makes Windows restrict this process for as long as it runs (docs/HELPER-WINDOWS.md section 9, SR-14):
// no new executable memory, no window hooks and other legacy DLL injection, only DLLs signed by Microsoft, and none
// from network shares or written by low-integrity processes. The programs it starts are not restricted, except in where
// their DLLs come from. The helpers get the same from the launcher. What can be set is set also when an error is
// returned.
func HardenProcess() error {
	var errs []error
	for _, p := range []struct {
		name   string
		policy uintptr // PROCESS_MITIGATION_POLICY
		flags  uint32
	}{
		{"dynamic code", 2, 1},     // ProcessDynamicCodePolicy: ProhibitDynamicCode
		{"extension points", 6, 1}, // ProcessExtensionPointDisablePolicy: DisableExtensionPoints
		{"signatures", 8, 1},       // ProcessSignaturePolicy: MicrosoftSignedOnly
		{"image loads", 10, 1 | 2}, // ProcessImageLoadPolicy: NoRemoteImages, NoLowMandatoryLabelImages
	} {
		r, _, err := procSetProcessMitigationPolicy.Call(p.policy, uintptr(unsafe.Pointer(&p.flags)), unsafe.Sizeof(p.flags))
		if r == 0 {
			errs = append(errs, fmt.Errorf("mitigation policy for %s: %w", p.name, err))
		}
	}
	return errors.Join(errs...)
}
