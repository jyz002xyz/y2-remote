package desktop

import (
	"errors"
	"testing"
)

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		secure, ok bool
	}{
		{"Winlogon", nil, true, true},
		{"winlogon", nil, true, true},
		{"Default", nil, false, true},
		{"Screen-saver", nil, false, true},
		{"", nil, false, false},
		{"Winlogon", errors.New("access denied"), false, false},
	} {
		s, ok := Classify(tc.name, tc.err)
		if s != tc.secure || ok != tc.ok {
			t.Errorf("Classify(%q, %v) = %v, %v", tc.name, tc.err, s, ok)
		}
	}
}

func TestStateSubscribe(t *testing.T) {
	var st State
	if _, known := st.Get(); known {
		t.Fatal("known before the first Set")
	}
	ch, cancel := st.Subscribe()
	if !st.Set(false) || st.Set(false) {
		t.Fatal("Set did not report the change correctly")
	}
	st.Set(true)
	st.Set(false)
	st.Set(true)
	// only the newest value is kept
	if v := <-ch; !v {
		t.Fatal("newest value not delivered")
	}
	select {
	case v := <-ch:
		t.Fatalf("stale value %v delivered", v)
	default:
	}
	cancel()
	st.Set(false)
	select {
	case <-ch:
		t.Fatal("delivered after cancel")
	default:
	}
	if v, known := st.Get(); v || !known {
		t.Fatal("Get after changes")
	}
}
