// Package conffile reads the y2-remote gateway and helper configuration files and applies them to a flag.FlagSet.
//
// Format (one setting per line; lines starting with # and empty lines are skipped):
//
//	# comment
//	listen = tailscale:8443
//	# flags that accept multiple values are repeated on separate lines
//	allow-host = host1.example.ts.net
//	allow-host = host1.example.net
//
// A key is the name of a command-line flag (without the leading -). Whitespace around the value and surrounding
// "..." quotes are removed. A # in the middle of a line does not start a comment (it can be part of the value).
//
// Read order (later ones override earlier ones; flags that accept multiple values accumulate):
//
//  1. System configuration SystemDir/<name>.conf (/etc/y2-remote; on Windows %ProgramData%\y2-remote)
//  2. Per-user configuration $XDG_CONFIG_HOME/y2-remote/<name>.conf (default ~/.config/y2-remote/<name>.conf; on
//     macOS and Windows see ipc.DefaultConfigDir)
//  3. Command-line flags
//
// If the command line has -config <path>, only that file is read instead of 1 and 2. With -config none no
// configuration file is read (for tests and development).
//
// For safety, loading fails in the following cases (the caller refuses to start):
//   - an unknown key, -config itself, or a line without a value
//   - the file is writable by someone other than its owner (group or other write permission)
//   - the file's owner is neither root nor the user running this process
//
// On Windows "root" is SYSTEM or the Administrators group, and "writable by someone other than its owner" means a DACL
// entry that grants write access to any other account (conffile_windows.go).
//
// A directory holding a loaded file that others could write to is reported by DirWarnings (logged, not refused).
package conffile

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// FlagName is the name of the flag that specifies the configuration file.
const FlagName = "config"

// None is the -config value that disables reading configuration files.
const None = "none"

// ExitCode is the exit code of the gateway and the helper for a mistake in the configuration (EX_CONFIG of sysexits.h).
// The user units do not restart after it (RestartPreventExitStatus=). It must not be 2: a Go program that crashes
// (panic) ends with 2, and has to be started again. Under an older unit (OldUnit) it is 2 all the same.
var ExitCode = exitCode()

const (
	unitEnv  = "Y2_REMOTE_NO_RESTART_ON"
	exitConf = 78
)

func exitCode() int {
	if OldUnit() {
		return 2
	}
	return exitConf
}

// OldUnit reports whether systemd started this program from a unit that does not know exitConf: that of 0.1.0-rc.5 or
// older, before `systemctl --user daemon-reload` or as a copy that somebody made. It restarts the program after every
// exit code but 2, so a mistake in the configuration has to end with 2 there. The units say what they know in unitEnv.
func OldUnit() bool {
	return os.Getenv("SYSTEMD_EXEC_PID") == strconv.Itoa(os.Getpid()) && os.Getenv(unitEnv) != strconv.Itoa(exitConf)
}

// OldUnitNotice is what to log then.
const OldUnitNotice = "the user unit is from an older version, or lacks the line Environment=Y2_REMOTE_NO_RESTART_ON=78, so this service is not restarted as it should be after a crash or a wrong setting; run `systemctl --user daemon-reload` and restart it, and replace the unit if you have a copy in ~/.config/systemd/user (docs/CONFIGURATION.md, Updating)"

// SandboxOff reports whether the unit asks for the file system sandboxing (the optional drop-ins say so in the
// environment) but systemd started this program without it, which it does silently where user namespaces are restricted.
func SandboxOff() bool {
	if os.Getenv("Y2_REMOTE_SANDBOX") != "1" {
		return false
	}
	b, err := os.ReadFile("/proc/self/mountinfo")
	return err == nil && !rootReadOnly(string(b))
}

// SandboxOffNotice is what to log then.
const SandboxOffNotice = "the file system sandboxing of the drop-in sandbox.conf has no effect on this system: the service runs without it (docs/CONFIGURATION.md, Running as a service)"

// rootReadOnly reads from the content of /proc/self/mountinfo whether / is mounted read-only (ProtectSystem=strict).
func rootReadOnly(mountinfo string) (ro bool) {
	for l := range strings.Lines(mountinfo) {
		if f := strings.Fields(l); len(f) > 5 && f[4] == "/" { // the last one is on top
			ro = f[5] == "ro" || strings.HasPrefix(f[5], "ro,")
		}
	}
	return ro
}

// Peek returns the values of key in the configuration files that Load would read, whatever mistakes there are in them.
func Peek(name string, args []string, key string) (vals []string) {
	paths := Paths(name)
	if p, ok := ExplicitPath(args); ok {
		paths = []string{p}
		if p == None {
			return nil
		}
	}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		if checkOwner(f, p) == nil {
			for sc := bufio.NewScanner(f); sc.Scan(); {
				if k, v, ok, err := parseLine(sc.Text()); ok && err == nil && k == key {
					vals = append(vals, v)
				}
			}
		}
		f.Close()
	}
	return vals
}

// Paths returns the default configuration files for name (gateway, helper) in read order.
func Paths(name string) []string {
	ps := []string{filepath.Join(SystemDir, name+".conf")}
	if dir, err := userConfigDir(); err == nil {
		ps = append(ps, filepath.Join(dir, name+".conf"))
	}
	return ps
}

// userConfigDir returns the per-user y2-remote configuration directory: $XDG_CONFIG_HOME/y2-remote if it is set to
// an absolute path, otherwise the operating system's default (ipc.DefaultConfigDir).
func userConfigDir() (string, error) {
	ipc.GuardDefaultPath("user configuration directory")
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "y2-remote"), nil
	}
	return ipc.DefaultConfigDir()
}

// ExplicitPath returns the value of -config (--config, -config=...) if args contain it.
func ExplicitPath(args []string) (string, bool) { return Explicit(args, FlagName) }

// Explicit returns the value of the given flag if args contain it. Unlike flag parsing it does not stop at a mistake in
// another argument.
func Explicit(args []string, flagName string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		name := strings.TrimLeft(a, "-")
		if len(a)-len(name) == 0 || len(a)-len(name) > 2 {
			continue
		}
		if v, ok := strings.CutPrefix(name, flagName+"="); ok {
			return v, true
		}
		if name == flagName && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// Load reads the configuration files according to args (the command-line arguments, used only to look for
// -config) and applies them to fs.
// It returns the paths of the files read (missing default files are skipped; a file given with -config that does
// not exist is an error).
// The -config flag must already be defined in fs (so that command-line parsing accepts it).
func Load(fset *flag.FlagSet, name string, args []string) ([]string, error) {
	paths, explicit := Paths(name), false
	if p, ok := ExplicitPath(args); ok {
		explicit = true
		if p == None || p == "" {
			return nil, nil
		}
		paths = []string{p}
	}
	var loaded []string
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			if !explicit && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return loaded, fmt.Errorf("cannot open config file %s: %w", p, err)
		}
		err = apply(fset, f, p)
		f.Close()
		if err != nil {
			return loaded, err
		}
		loaded = append(loaded, p)
	}
	return loaded, nil
}

// ServiceWritten returns the first configuration file that Load would read and that the gateway's Windows service can
// write, or "" if there is none or this process is that service. Another account, an administrator for example, does not
// act on what such a file says with its own rights. Always "" on other systems.
func ServiceWritten(name string, args []string) string {
	paths := Paths(name)
	if p, ok := ExplicitPath(args); ok {
		if p == None || p == "" {
			return ""
		}
		paths = []string{p}
	}
	for _, p := range paths {
		if serviceCanWrite(p) {
			return p
		}
	}
	return ""
}

// checkOwner checks the file's owner and permissions.
func checkOwner(f *os.File, path string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("config file %s is not a regular file", path)
	}
	return checkFileSecurity(f, path, st)
}

// DirWarnings returns a warning for each loaded file whose directory others could use to replace it: the directory
// is writable by group or other (without the sticky bit), or owned by someone other than root or this user.
// These are warnings rather than errors because a directory made by hand with umask 002 is group-writable, and
// refusing to start for that would be surprising; the callers log them.
func DirWarnings(files []string) []string {
	var out []string
	for _, path := range files {
		dir := filepath.Dir(path)
		di, err := os.Stat(dir)
		if err != nil {
			continue
		}
		out = append(out, dirWarnings(dir, path, di)...)
	}
	return out
}

func apply(fset *flag.FlagSet, f *os.File, path string) error {
	if err := checkOwner(f, path); err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for n := 1; sc.Scan(); n++ {
		key, val, ok, err := parseLine(sc.Text())
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if !ok {
			continue
		}
		if key == FlagName {
			return fmt.Errorf("%s:%d: %s cannot be set in a config file", path, n, FlagName)
		}
		if fset.Lookup(key) == nil {
			return fmt.Errorf("%s:%d: unknown key %q", path, n, key)
		}
		if err := fset.Set(key, val); err != nil {
			return fmt.Errorf("%s:%d: invalid value for %s: %w", path, n, key, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
