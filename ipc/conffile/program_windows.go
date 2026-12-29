//go:build windows

package conffile

import (
	"fmt"
	"path/filepath"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
)

// CheckProgram refuses a program that an account other than an administrator (or this user) could have put there: the file
// and its directory must be owned by a trusted account and writable by nobody else.
func CheckProgram(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("the program %s has no absolute path", path)
	}
	for _, p := range []string{path, filepath.Dir(path)} {
		sec, err := winacl.OfPath(p)
		if err != nil {
			return fmt.Errorf("cannot read the security of %s: %w", p, err)
		}
		if !trusted(sec.Owner) {
			return fmt.Errorf("%s is owned by %s, which is neither an administrator nor this user", p, sidName(sec.Owner))
		}
		if w := sec.WritableByOthers(trusted); len(w) > 0 {
			return fmt.Errorf("%s is writable by users who are not administrators (%s)", p, sidNames(w))
		}
	}
	return nil
}
