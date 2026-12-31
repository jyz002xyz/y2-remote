package grants

import (
	"os"
	"path/filepath"
	"strings"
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
	ka, kb := []byte("key of a"), []byte("key of b")
	f.Passkeys["b"] = Passkey{Key: Fingerprint(kb), Grants: Set{"from-a-newer-version"}}
	if err := f.Set(dir, "a", ka, Shell, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(dir, "b", kb, Shell, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(dir, "a", ka, "root", true); err == nil {
		t.Error("a grant that does not exist was given")
	}
	if f, err = Load(dir, "example.net"); err != nil || !f.Has("a", ka, Shell) {
		t.Fatalf("%+v %v", f, err)
	}

	// The grant is that of the key, not of whoever has the ID
	if f.Has("a", kb, Shell) || f.Has("a", nil, Shell) || f.Has("c", ka, Shell) || f.Has("b", kb, "from-a-newer-version") {
		t.Error("the grant of another passkey, or an unknown one, counts")
	}
	o := File{RPID: "other", Passkeys: map[string]Passkey{"a": f.Passkeys["a"], "b": f.Passkeys["b"], "c": f.Passkeys["b"], "old": {Grants: Set{Shell}}}}
	if o.Has("old", nil, Shell) {
		t.Error("an entry without a key counts")
	}
	if e := (File{Passkeys: map[string]Passkey{"e": {Key: Fingerprint(nil), Grants: Set{Shell}}}}); e.Has("e", nil, Shell) {
		t.Error("a passkey without a public key counts")
	}
	o.Keep(map[string][]byte{"a": ka, "b": ka, "old": ka})
	if len(o.Passkeys) != 1 || !o.Has("a", ka, Shell) {
		t.Errorf("kept: %+v", o.Passkeys)
	}
	if err := o.Set(dir, "a", kb, Screen, true); err != nil || o.Has("a", kb, Shell) || !o.Has("a", kb, Screen) {
		t.Errorf("a new passkey took over the grants of the old one: %+v %v", o.Passkeys, err)
	}

	if err := f.Set(dir, "a", ka, Shell, false); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(dir, "b", kb, Shell, false); err != nil {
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
	if err := os.Remove(Path(dir, "example.org")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(Path(dir, "example.net"), Path(dir, "example.org")); err != nil {
		t.Skip(err)
	}
	// Linux says that it is not a regular file, Windows that it is a symbolic link
	if _, err := Load(dir, "example.org"); err == nil || !strings.Contains(err.Error(), "regular") && !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("a link was followed: %v", err)
	}
}
