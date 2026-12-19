package ipc

import (
	"bytes"
	"reflect"
	"testing"
)

// FuzzReadMessage checks that the decoder does not panic on arbitrary bytes, and that an accepted
// message round-trips to the same content when re-encoded.
func FuzzReadMessage(f *testing.F) {
	for _, m := range validMessages() {
		b, err := Encode(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte{0, 0, 0, 0, 1})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 2})
	f.Add(frame(TypeControl, []byte(`{"type":"set_video","width":640,"height":480,"fps":30}`)))

	f.Fuzz(func(t *testing.T, data []byte) {
		rd := NewReader(bytes.NewReader(data))
		for i := 0; i < 16; i++ {
			m, err := rd.ReadMessage()
			if err != nil {
				return
			}
			if err := m.Validate(); err != nil {
				t.Fatalf("accepted message fails Validate: %v", err)
			}
			enc, err := Encode(m)
			if err != nil {
				t.Fatalf("cannot re-encode accepted message: %v", err)
			}
			m2, err := NewReader(bytes.NewReader(enc)).ReadMessage()
			if err != nil {
				t.Fatalf("cannot read re-encoded message: %v", err)
			}
			if !reflect.DeepEqual(m, m2) {
				t.Fatalf("changed in round trip: %#v != %#v", m, m2)
			}
		}
	})
}
