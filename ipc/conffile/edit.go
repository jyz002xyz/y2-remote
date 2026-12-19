package conffile

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Entry is one line (key and value) of a configuration file.
type Entry struct {
	Key, Value string
}

// parseLine parses one line. Comments and empty lines give ok=false; a malformed line returns err.
func parseLine(raw string) (key, val string, ok bool, err error) {
	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false, nil
	}
	key, val, found := strings.Cut(line, "=")
	key, val = strings.TrimSpace(key), strings.TrimSpace(val)
	if !found || key == "" {
		return "", "", false, errors.New(`not in the form "key = value"`)
	}
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		val = val[1 : len(val)-1]
	}
	return key, val, true, nil
}

// ParseFile reads a configuration file and returns the keys and values in line order (it does not check whether
// the keys are valid; the owner and permissions are checked as in Load).
// If the file does not exist it returns (nil, nil).
func ParseFile(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	if err := checkOwner(f, path); err != nil {
		return nil, err
	}
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for n := 1; sc.Scan(); n++ {
		k, v, ok, err := parseLine(sc.Text())
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if ok {
			out = append(out, Entry{k, v})
		}
	}
	return out, sc.Err()
}

// CommandLineValues returns the names and values of the flags given in the command-line arguments (-name value,
// --name=value; boolean flags without a value are true).
// boolFlags holds the names of flags that take no value. It stops at a non-flag argument or at --.
func CommandLineValues(args []string, boolFlags map[string]bool) map[string][]string {
	out := map[string][]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		name := strings.TrimLeft(a, "-")
		if len(a)-len(name) > 2 || name == "" {
			break
		}
		if n, v, hasVal := strings.Cut(name, "="); hasVal {
			out[n] = append(out[n], v)
			continue
		}
		if boolFlags[name] {
			out[name] = append(out[name], "true")
			continue
		}
		if i+1 < len(args) {
			i++
			out[name] = append(out[name], args[i])
		}
	}
	return out
}

// UserPath returns the path of the per-user configuration file for name.
func UserPath(name string) (string, error) {
	dir, err := userConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "y2-remote", name+".conf"), nil
}

// Edit returns the configuration file content src with the lines for the keys in set rewritten.
// Keys whose value in set is nil have their lines removed (back to the default). Multiple values produce multiple
// lines.
// For a key being rewritten, the new lines go where the key first appeared and later lines for it are removed.
// Keys that were not present are appended at the end.
// Comments, empty lines and lines for other keys are kept as they are.
func Edit(src []byte, set map[string][]string, order []string) []byte {
	var out bytes.Buffer
	done := map[string]bool{}
	write := func(key string) {
		for _, v := range set[key] {
			fmt.Fprintf(&out, "%s = %s\n", key, quote(v))
		}
		done[key] = true
	}
	lines := strings.SplitAfter(string(src), "\n")
	for _, raw := range lines {
		if raw == "" {
			continue
		}
		k, _, ok, err := parseLine(raw)
		if err == nil && ok {
			if _, change := set[k]; change {
				if !done[k] {
					write(k)
				}
				continue
			}
		}
		out.WriteString(raw)
		if !strings.HasSuffix(raw, "\n") {
			out.WriteByte('\n')
		}
	}
	for _, k := range order {
		if _, change := set[k]; change && !done[k] && len(set[k]) > 0 {
			write(k)
		}
	}
	return out.Bytes()
}

// quote wraps the value in "..." only when needed, so that surrounding whitespace or enclosing " are not lost
// when the file is read back.
func quote(v string) string {
	if v == "" || v != strings.TrimSpace(v) || (len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"') {
		return `"` + v + `"`
	}
	return v
}

// WriteAtomic writes to a temporary file in the same directory and then replaces path with rename (mode 0600).
// The directory is created with mode 0700 if it does not exist.
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
