// Package conffile reads the y2-remote gateway and helper configuration files and applies them to a flag.FlagSet.
//
// Format (one setting per line; lines starting with # and empty lines are skipped):
//
//	# comment
//	listen = tailscale:8443
//	allow-host = host1.example.ts.net
//	allow-host = host1.example.net   # flags that accept multiple values are repeated on separate lines
//
// A key is the name of a command-line flag (without the leading -). Whitespace around the value and surrounding
// "..." quotes are removed. A # in the middle of a line does not start a comment (it can be part of the value).
//
// Read order (later ones override earlier ones; flags that accept multiple values accumulate):
//
//  1. System configuration /etc/y2-remote/<name>.conf
//  2. Per-user configuration $XDG_CONFIG_HOME/y2-remote/<name>.conf (default ~/.config/y2-remote/<name>.conf)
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
	"strings"
	"syscall"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// SystemDir is the location of the system configuration.
const SystemDir = "/etc/y2-remote"

// FlagName is the name of the flag that specifies the configuration file.
const FlagName = "config"

// None is the -config value that disables reading configuration files.
const None = "none"

// Paths returns the default configuration files for name (gateway, helper) in read order.
func Paths(name string) []string {
	ps := []string{filepath.Join(SystemDir, name+".conf")}
	if dir, err := userConfigDir(); err == nil {
		ps = append(ps, filepath.Join(dir, "y2-remote", name+".conf"))
	}
	return ps
}

func userConfigDir() (string, error) {
	ipc.GuardDefaultPath("user configuration directory")
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" && filepath.IsAbs(d) {
		return d, nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config"), nil
}

// ExplicitPath returns the value of -config (--config, -config=...) if args contain it.
func ExplicitPath(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		name := strings.TrimLeft(a, "-")
		if len(a)-len(name) == 0 || len(a)-len(name) > 2 {
			continue
		}
		if v, ok := strings.CutPrefix(name, FlagName+"="); ok {
			return v, true
		}
		if name == FlagName && i+1 < len(args) {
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

// checkOwner checks the file's owner and permissions.
func checkOwner(f *os.File, path string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("config file %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("config file %s is writable by users other than its owner (mode %v); fix it with chmod go-w", path, st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		if uid := int(sys.Uid); uid != 0 && uid != os.Getuid() {
			return fmt.Errorf("config file %s is owned by uid %d, which is neither root nor this user (uid %d)", path, uid, os.Getuid())
		}
	}
	return nil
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
		if di.Mode().Perm()&0o022 != 0 && di.Mode()&os.ModeSticky == 0 {
			out = append(out, fmt.Sprintf("the directory %s of config file %s is writable by users other than its owner (mode %v); fix it with chmod go-w %s", dir, path, di.Mode().Perm(), dir))
		}
		if sys, ok := di.Sys().(*syscall.Stat_t); ok {
			if uid := int(sys.Uid); uid != 0 && uid != os.Getuid() {
				out = append(out, fmt.Sprintf("the directory %s of config file %s is owned by uid %d, which is neither root nor this user (uid %d)", dir, path, uid, os.Getuid()))
			}
		}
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
