package grants

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSet(t *testing.T) {
	s := Set{Screen, "from-a-newer-version"}
	if !s.Has(Screen) || s.Has(Shell) || s.Has("from-a-newer-version") || Set(nil).Has(Screen) {
		t.Error("Has")
	}
	for _, bad := range []Set{{"from-a-newer-version"}, {Shell, Shell}, {""}} {
		if Check(bad) == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	if err := Check(Set{Screen, Shell}); err != nil {
		t.Error(err)
	}
}

func TestFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cred")
	f, err := Load(dir, "example.net")
	if err != nil || len(f.Passkeys) != 0 {
		t.Fatalf("%+v %v", f, err)
	}
	f.Passkeys["b"] = Passkey{Grants: Set{"from-a-newer-version"}}
	if err := f.Set(dir, "a", Shell, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(dir, "b", Shell, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(dir, "a", "root", true); err == nil {
		t.Error("a grant that does not exist was given")
	}
	if f, err = Load(dir, "example.net"); err != nil || !f.Passkeys["a"].Grants.Has(Shell) {
		t.Fatalf("%+v %v", f, err)
	}
	if err := f.Set(dir, "a", Shell, false); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(dir, "b", Shell, false); err != nil {
		t.Fatal(err)
	}
	f, err = Load(dir, "example.net")
	if _, there := f.Passkeys["a"]; err != nil || there || len(f.Passkeys["b"].Grants) != 1 {
		t.Errorf("%+v %v", f, err)
	}

	// Another address has a file of its own, and a file that is not for it is refused
	if o, err := Load(dir, "example.org"); err != nil || len(o.Passkeys) != 0 {
		t.Errorf("%+v %v", o, err)
	}
	b, err := os.ReadFile(Path(dir, "example.net"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{string(b), `{"version":2,"rp_id":"example.org"}`, `{"version":1,"rp_id":"example.org","x":1}`, ""} {
		if err := os.WriteFile(Path(dir, "example.org"), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir, "example.org"); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
