package fsutil

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "x.lock")
	a, err := Lock(p, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Lock(p, false)
	if err != nil {
		t.Fatalf("second shared lock: %v", err)
	}
	if _, err := Lock(p, true); !errors.Is(err, ErrLocked) {
		t.Fatalf("exclusive while shared: %v", err)
	}
	a.Close()
	if _, err := Lock(p, true); !errors.Is(err, ErrLocked) {
		t.Fatalf("exclusive while one shared lock is left: %v", err)
	}
	b.Close()
	c, err := Lock(p, true)
	if err != nil {
		t.Fatalf("exclusive after both were closed: %v", err)
	}
	defer c.Close()
	if _, err := Lock(p, false); !errors.Is(err, ErrLocked) {
		t.Fatalf("shared while exclusive: %v", err)
	}
}
