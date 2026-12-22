package auth

import "testing"

func TestValidateLabel(t *testing.T) {
	for _, s := range []string{"iPhone", "自宅の iPad", "café ☕", "a b"} {
		if err := ValidateLabel(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	bad := []string{"", "a\nb", "a\x7f", "a\u0085b", "a\u202eb", "a\u2066b", "a\u200bb", "a\u200db", "a\u2028b", "a\u2029b",
		"a\u00adb", "\ufeffa", "a\U000e0041", "\xff"}
	for _, s := range bad {
		if err := ValidateLabel(s); err == nil {
			t.Errorf("%q is accepted", s)
		}
	}
}
