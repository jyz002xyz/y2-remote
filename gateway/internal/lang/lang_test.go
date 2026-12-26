package lang

import "testing"

func TestDetect(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, "en"},
		{map[string]string{"LANG": "C.UTF-8"}, "en"},
		{map[string]string{"LANG": "POSIX"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8"}, "ja"},
		{map[string]string{"LANG": "en_US.UTF-8"}, "en"},
		{map[string]string{"LANG": "fr_FR.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "LC_MESSAGES": "ja_JP.UTF-8"}, "ja"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LC_ALL": "C"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LC_ALL": "en_US.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "LANGUAGE": "ja:en"}, "ja"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LANGUAGE": "en"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LANGUAGE": "de:fr"}, "ja"},
		// LANGUAGE is ignored when the locale is C, as gettext does
		{map[string]string{"LANG": "C", "LANGUAGE": "ja"}, "en"},
		{map[string]string{"LANG": "ja_JP@modifier"}, "ja"},
	}
	for _, tc := range cases {
		got := Detect(func(k string) string { return tc.env[k] })
		if got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.env, got, tc.want)
		}
	}
}
