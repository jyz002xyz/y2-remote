package dbusutil

import (
	"testing"
	"time"
)

func TestOwnerSent(t *testing.T) {
	now := time.Unix(1000, 0)
	id, lookups := ":1.5", 0
	o := newOwner(func() (string, error) { lookups++; return id, nil }, func() time.Time { return now })
	if !o.Sent(":1.5") || lookups != 1 {
		t.Fatalf("the owner was refused, or looked up again (%d)", lookups)
	}
	for range 100 { // others do not cause a lookup each
		if o.Sent(":1.9") || o.Sent("") {
			t.Fatal("another sender was accepted")
		}
	}
	if lookups != 2 {
		t.Fatalf("%d lookups", lookups)
	}
	id = ":1.20" // the service was started again
	now = now.Add(2 * time.Second)
	if !o.Sent(":1.20") || o.Sent(":1.5") {
		t.Fatal("the new owner was refused, or the old one accepted")
	}
}
