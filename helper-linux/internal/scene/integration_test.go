package scene

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestDBusLockReal reads the lock state of a real GNOME session (opt-in: Y2_SCENE_INTEGRATION=1, with
// DBUS_SESSION_BUS_ADDRESS pointing at that session's bus). It only reads: GetActive of org.gnome.ScreenSaver and,
// if this process is in a logind session, its LockedHint. Y2_SCENE_EXPECT (unlocked / locked) makes it check the
// result.
func TestDBusLockReal(t *testing.T) {
	if os.Getenv("Y2_SCENE_INTEGRATION") != "1" {
		t.Skip("set Y2_SCENE_INTEGRATION=1 to read the lock state of a real GNOME session")
	}
	d := OpenDBusLock()
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l := d.Read(ctx)
	d.mu.Lock()
	ss, ld := d.ss, d.ld
	d.mu.Unlock()
	names := map[Lock]string{LockUnknown: "unknown", Unlocked: "unlocked", Locked: "locked"}
	t.Logf("lock=%s screensaver_known=%v logind_session=%q logind_known=%v", names[l], ss.known, d.SessionPath(), ld.known)
	if l == LockUnknown {
		t.Fatal("the lock state could not be read from either source")
	}
	if want := os.Getenv("Y2_SCENE_EXPECT"); want != "" && names[l] != want {
		t.Fatalf("lock=%s, want %s", names[l], want)
	}
}
