// Package grants names what a device that may log in is allowed to do. All kinds of devices (passkeys, paired apps)
// share these names.
package grants

import (
	"fmt"
	"slices"
)

// The grants. A grant that is not written down is not given.
const (
	Screen = "screen" // see the screen and use the keyboard and the pointer
	Shell  = "shell"  // open a terminal on the host
)

// giveable are the grants that this version can give.
var giveable = []string{Screen, Shell}

// Set is the list of grants of a device as stored. It may contain names that this version does not know (written by a
// newer one): they are kept, and allow nothing.
type Set []string

// Has reports whether the set contains the grant, which must be one this version knows.
func (s Set) Has(name string) bool {
	return slices.Contains(giveable, name) && slices.Contains(s, name)
}

// Check refuses grants that this version cannot give.
func Check(s Set) error {
	for i, n := range s {
		if !slices.Contains(giveable, n) {
			return fmt.Errorf("unknown grant %q", n)
		}
		if slices.Contains(s[:i], n) {
			return fmt.Errorf("grant %q is given twice", n)
		}
	}
	return nil
}
