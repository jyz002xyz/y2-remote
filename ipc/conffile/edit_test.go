package conffile

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestEdit(t *testing.T) {
	src := "# leading comment\nlisten = 127.0.0.1:8443\n\n# ICE\nice-port = 8444\nallow-host = a.example.net\nallow-host = b.example.net\nrp-name = \"y2\"\nno-newline = x"
	got := string(Edit([]byte(src), map[string][]string{
		"ice-port":    {"18444"},
		"allow-host":  {"c.example.net"},
		"rp-name":     nil,
		"host-layout": {"jp"},
		"rp-id":       {" spaced "},
	}, []string{"ice-port", "allow-host", "rp-name", "host-layout", "rp-id"}))
	want := "# leading comment\nlisten = 127.0.0.1:8443\n\n# ICE\nice-port = 18444\nallow-host = c.example.net\nno-newline = x\nhost-layout = jp\nrp-id = \" spaced \"\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestCommandLineValues(t *testing.T) {
	got := CommandLineValues([]string{"-listen", "127.0.0.1:1", "--debug", "-allow-host=a", "-allow-host", "b", "-client-hud-details=false", "rest", "-x"},
		map[string]bool{"debug": true, "client-hud-details": true})
	want := map[string][]string{"listen": {"127.0.0.1:1"}, "debug": {"true"}, "allow-host": {"a", "b"}, "client-hud-details": {"false"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestWriteAtomicAndParse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "gateway.conf")
	if err := WriteAtomic(p, []byte("# c\nlisten = 127.0.0.1:9\nrp-name = \"a b\"\n")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	es, err := ParseFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(es, []Entry{{"listen", "127.0.0.1:9"}, {"rp-name", "a b"}}) {
		t.Fatalf("%v", es)
	}
	if es, err := ParseFile(p + ".none"); es != nil || err != nil {
		t.Fatalf("missing file: %v %v", es, err)
	}
	if runtime.GOOS == "windows" {
		return // mode bits; conffile_windows_test.go checks DACLs instead
	}
	_ = os.Chmod(p, 0o666)
	if _, err := ParseFile(p); err == nil {
		t.Fatal("read a file that other users can write")
	}
}
