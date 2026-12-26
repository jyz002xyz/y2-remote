package ipc

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Named pipes of the Windows helpers (docs/HELPER-WINDOWS.md section 2). The functions in this file are pure (no
// system calls), so they are tested on every operating system; the transport itself is in pipe_windows.go.

// Pipe roles: the helper that runs as the signed-in user and the one that runs on the secure desktop.
const (
	PipeRoleUser   = "user"
	PipeRoleSecure = "secure"
)

// maxSessionID bounds the session id in pipe names (Windows session ids are small; 65535 leaves ample headroom).
const maxSessionID = 65535

// adminPipePrefix is a part of the pipe namespace in which Windows lets only administrators and SYSTEM create names.
const adminPipePrefix = `ProtectedPrefix\Administrators\`

// PipeName returns the name of a helper pipe: \\.\pipe\y2-remote-<session>-user, or
// \\.\pipe\ProtectedPrefix\Administrators\y2-remote-<session>-secure, a name no other account can take first. The user
// helper is not an administrator and cannot create names there.
func PipeName(session uint32, role string) (string, error) {
	if session > maxSessionID {
		return "", fmt.Errorf("session id out of range (%d)", session)
	}
	if role != PipeRoleUser && role != PipeRoleSecure {
		return "", fmt.Errorf("unknown pipe role %q", role)
	}
	prefix := ""
	if role == PipeRoleSecure {
		prefix = adminPipePrefix
	}
	return `\\.\pipe\` + prefix + `y2-remote-` + strconv.FormatUint(uint64(session), 10) + "-" + role, nil
}

var pipeNameRE = regexp.MustCompile(`^\\\\\.\\pipe\\(?:ProtectedPrefix\\Administrators\\)?y2-remote-(0|[1-9][0-9]{0,4})-(user|secure)$`)

// ParsePipeName checks that name is a helper pipe name made by PipeName and returns its session id and role.
func ParsePipeName(name string) (session uint32, role string, err error) {
	m := pipeNameRE.FindStringSubmatch(name)
	if m == nil {
		return 0, "", fmt.Errorf("not a y2-remote helper pipe name: %q", name)
	}
	n, err := strconv.ParseUint(m[1], 10, 32)
	if err != nil || n > maxSessionID {
		return 0, "", fmt.Errorf("session id out of range in %q", name)
	}
	if want, err := PipeName(uint32(n), m[2]); err != nil || name != want {
		return 0, "", fmt.Errorf("not a y2-remote helper pipe name: %q", name)
	}
	return uint32(n), m[2], nil
}

var sidRE = regexp.MustCompile(`^S-1-[0-9]{1,14}(-[0-9]{1,10}){1,15}$`)

// ValidSIDString reports whether s looks like a SID in string form (S-1-...). Only the syntax is checked.
func ValidSIDString(s string) bool { return sidRE.MatchString(s) }

// pipeClientAccess is what a client of a pipe needs, and what it opens the pipe with: reading and writing data and
// attributes (FILE_GENERIC_READ | FILE_GENERIC_WRITE) without FILE_CREATE_PIPE_INSTANCE (0x4, the same bit as
// FILE_APPEND_DATA). GENERIC_WRITE includes that bit, which would let a client create server ends of the pipe itself.
const pipeClientAccess = 0x12019b

// PipeSDDL returns the security descriptor of a helper pipe: a protected DACL (no inherited entries) that denies
// network logons and allows only SYSTEM and, as a client, allowSID (the gateway service SID). The creator (the helper)
// adds its own entry (ListenPipe).
func PipeSDDL(allowSID string) (string, error) {
	if !ValidSIDString(allowSID) {
		return "", fmt.Errorf("invalid SID %q", allowSID)
	}
	return fmt.Sprintf("D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;%#x;;;%s)", pipeClientAccess, allowSID), nil
}

// ErrPathOutside means an executable path is not inside the allowed directory.
var ErrPathOutside = errors.New("path is not inside the allowed directory")

// PathInsideDir reports whether path (an absolute Windows path such as QueryFullProcessImageNameW returns) names a
// file strictly inside dir. Both must be absolute drive paths (C:\...); components "." and "..", empty components
// (other than a trailing separator of dir), alternate data streams (":" after the drive) and the \\?\ and UNC forms are
// refused. Components are compared case-insensitively, as NTFS does by default.
func PathInsideDir(path, dir string) bool {
	p, ok := splitWinPath(path, false)
	if !ok {
		return false
	}
	d, ok := splitWinPath(dir, true)
	if !ok || len(p) <= len(d) {
		return false
	}
	for i := range d {
		if !strings.EqualFold(p[i], d[i]) {
			return false
		}
	}
	return true
}

// splitWinPath splits an absolute drive path into its components (the drive "C:" first).
func splitWinPath(s string, allowTrailing bool) ([]string, bool) {
	if len(s) < 3 || len(s) > 32767 || !isDriveLetter(s[0]) || s[1] != ':' || (s[2] != '\\' && s[2] != '/') {
		return nil, false
	}
	parts := strings.FieldsFunc(s[3:], func(r rune) bool { return r == '\\' || r == '/' })
	// FieldsFunc drops empty fields; detect them (doubled separators) by comparing lengths
	rest := s[3:]
	if allowTrailing {
		rest = strings.TrimRight(rest, `\/`)
	}
	if rest != "" && len(strings.Join(parts, `\`)) != len(rest) {
		return nil, false
	}
	for _, c := range parts {
		if c == "." || c == ".." || strings.ContainsAny(c, ":*?\"<>|\x00") || strings.TrimRight(c, ". ") != c {
			return nil, false
		}
	}
	return append([]string{strings.ToUpper(s[:2])}, parts...), true
}

func isDriveLetter(c byte) bool { return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') }

// NTPathToDrive turns an NT path on device (such as \Device\HarddiskVolume3\Program Files\y2-remote\helper.exe, as
// SystemProcessIdInformation returns image names) into the same path on drive ("C:", whose NT device QueryDosDevice
// gives as device). ok is false when the path is not on that device. The result still has to pass PathInsideDir,
// which refuses ".." and other tricks.
func NTPathToDrive(path, device, drive string) (string, bool) {
	if len(drive) != 2 || !isDriveLetter(drive[0]) || drive[1] != ':' {
		return "", false
	}
	if !strings.HasPrefix(device, `\Device\`) || strings.HasSuffix(device, `\`) || len(path) <= len(device)+1 {
		return "", false
	}
	if !strings.EqualFold(path[:len(device)], device) || path[len(device)] != '\\' {
		return "", false
	}
	return drive + path[len(device):], true
}
