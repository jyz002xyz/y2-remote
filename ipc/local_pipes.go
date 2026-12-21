package ipc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// Names of the gateway's same-user endpoints on Windows (local_windows.go). Like pipe_names.go, this file has no
// system calls, so it is tested on every operating system.
//
// A same-user pipe is \\.\pipe\y2-remote-u-<user SID>-<name>: it is created with a DACL for that user only, and both
// ends check that the other end runs as that user (the rule of the 0600 Unix socket with its peer UID check). The admin
// pipe is the one named "admin". A filesystem-style path (as on Unix, e.g. in tests or in -admin-socket) stands for
// the same-user pipe whose name is derived from the path (PathPipeName), so the same flags and tests work on every
// operating system.

// HelperAuto is the default helper address of the gateway on Windows: the user helper of the active console session,
// looked up again on every connection attempt (the console session changes when users sign in and out).
const HelperAuto = "auto"

// HelperAutoSecure is the secure desktop helper of the active console session (the gateway service connects to it
// alongside HelperAuto; docs/SECURE-INPUT.md), looked up again on every connection attempt like HelperAuto.
const HelperAutoSecure = "auto-secure"

const (
	pipePrefix     = `\\.\pipe\`
	userPipePrefix = pipePrefix + `y2-remote-u-`
)

var (
	userPipeRE     = regexp.MustCompile(`^\\\\\.\\pipe\\y2-remote-u-(S-1-[0-9-]{1,180})-([a-z][a-z0-9]{0,39})$`)
	userPipeNameRE = regexp.MustCompile(`^[a-z][a-z0-9]{0,39}$`)
)

// UserPipeName returns the same-user pipe called name for the user sid (string form).
// name is 1 to 40 lowercase letters and digits, starting with a letter.
func UserPipeName(sid, name string) (string, error) {
	if !ValidSIDString(sid) {
		return "", fmt.Errorf("invalid SID %q", sid)
	}
	if !userPipeNameRE.MatchString(name) {
		return "", fmt.Errorf("invalid pipe name %q", name)
	}
	return userPipePrefix + sid + "-" + name, nil
}

// ParseUserPipeName checks that p is a same-user pipe name and returns the SID and the name in it.
func ParseUserPipeName(p string) (sid, name string, err error) {
	m := userPipeRE.FindStringSubmatch(p)
	if m == nil || !ValidSIDString(m[1]) {
		return "", "", fmt.Errorf("not a y2-remote same-user pipe name: %q", p)
	}
	return m[1], m[2], nil
}

// AdminPipeName returns the name of the gateway's admin pipe for the user sid: \\.\pipe\y2-remote-u-<sid>-admin.
// The SID in the name keeps the gateways of different users apart.
func AdminPipeName(sid string) (string, error) { return UserPipeName(sid, "admin") }

// UserPipeSDDL returns the security descriptor of a same-user pipe: a protected DACL that denies network logons and
// allows only the user sid.
func UserPipeSDDL(sid string) (string, error) {
	if !ValidSIDString(sid) {
		return "", fmt.Errorf("invalid SID %q", sid)
	}
	return "D:P(D;;GA;;;NU)(A;;GA;;;" + sid + ")", nil
}

// IsPipePath reports whether p names a pipe (\\.\pipe\...) rather than a file system path.
func IsPipePath(p string) bool { return strings.HasPrefix(p, pipePrefix) }

// PathPipeName returns the same-user pipe of user sid that stands for the filesystem-style path p: the name is "p"
// followed by a hash of the cleaned path, so different paths give different pipes and the same path the same one.
func PathPipeName(sid, p string) (string, error) {
	if p == "" || IsPipePath(p) {
		return "", fmt.Errorf("not a filesystem path: %q", p)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(p)))
	return UserPipeName(sid, "p"+hex.EncodeToString(sum[:16]))
}

// localPipeName turns a same-user endpoint (a same-user pipe name of sid, or a filesystem-style path) into a pipe
// name. A pipe name of another user, or another kind of pipe, is refused.
func localPipeName(sid, p string) (string, error) {
	if !IsPipePath(p) {
		return PathPipeName(sid, p)
	}
	owner, _, err := ParseUserPipeName(p)
	if err != nil {
		return "", err
	}
	if owner != sid {
		return "", fmt.Errorf("pipe %s belongs to another user (this user is %s)", p, sid)
	}
	return p, nil
}

// noConsoleSession is what WTSGetActiveConsoleSessionId returns while no session is attached to the console.
const noConsoleSession = 0xFFFFFFFF

// checkConsoleSession accepts session only if it is the active console session (active, from
// WTSGetActiveConsoleSessionId). While no session is attached to the console (during a session switch) nothing is
// accepted.
func checkConsoleSession(session, active uint32) error {
	if active == noConsoleSession || active > maxSessionID {
		return errors.New("no session is attached to the console")
	}
	if session != active {
		return fmt.Errorf("session %d is not the active console session %d", session, active)
	}
	return nil
}

// isPersonalAccountSID reports whether sid (string form) is the account of a person: a local or domain user account
// (S-1-5-21-<three sub-authorities>-<RID>, except Guest 501, DefaultAccount 503 and WDAGUtilityAccount 504) or a
// Microsoft Entra ID user (S-1-12-1-<four sub-authorities>). SYSTEM, LOCAL SERVICE, NETWORK SERVICE, virtual service
// accounts (S-1-5-80-…) and other well-known accounts are not.
func isPersonalAccountSID(sid string) bool {
	if !ValidSIDString(sid) {
		return false
	}
	p := strings.Split(sid, "-")
	if len(p) != 8 {
		return false
	}
	for _, s := range p[1:] {
		if s == "" || strings.Trim(s, "0123456789") != "" || len(s) > 10 {
			return false
		}
	}
	switch {
	case p[2] == "5" && p[3] == "21":
		switch p[7] {
		case "501", "503", "504":
			return false
		}
		return true
	case p[2] == "12" && p[3] == "1":
		return true
	}
	return false
}

// resolveHelperAddr turns the gateway's helper address into a helper pipe: HelperAuto (or empty) means the user
// helper of the active console session (activeSession) and HelperAutoSecure its secure desktop helper; a helper pipe
// name (PipeName) gives its session and role. ok is false for anything else (a same-user endpoint; see DialHelper).
func resolveHelperAddr(addr string, activeSession func() uint32) (session uint32, role string, ok bool, err error) {
	if addr == HelperAuto || addr == "" || addr == HelperAutoSecure {
		s := activeSession()
		if s == noConsoleSession || s > maxSessionID {
			return 0, "", true, errors.New("no session is attached to the console")
		}
		role := PipeRoleUser
		if addr == HelperAutoSecure {
			role = PipeRoleSecure
		}
		return s, role, true, nil
	}
	if s, r, err := ParsePipeName(addr); err == nil {
		return s, r, true, nil
	}
	return 0, "", false, nil
}
