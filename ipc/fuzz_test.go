package ipc

import (
	"bytes"
	"reflect"
	"testing"
)

// FuzzReadMessage は任意のバイト列に対してデコーダがパニックせず、
// 受理したメッセージは再符号化しても同じ内容に戻ることを確認する。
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
				t.Fatalf("受理したメッセージが Validate に失敗: %v", err)
			}
			enc, err := Encode(m)
			if err != nil {
				t.Fatalf("受理したメッセージを再符号化できない: %v", err)
			}
			m2, err := NewReader(bytes.NewReader(enc)).ReadMessage()
			if err != nil {
				t.Fatalf("再符号化したメッセージを読めない: %v", err)
			}
			if !reflect.DeepEqual(m, m2) {
				t.Fatalf("往復で変化: %#v != %#v", m, m2)
			}
		}
	})
}
