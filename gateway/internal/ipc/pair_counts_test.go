package ipc

import (
	"errors"
	"reflect"
	"testing"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

func TestPairCounts(t *testing.T) {
	var got []uint64
	p := &pairCounts{reply: func(c proto.InputCounts) { got = append(got, c.Keys) }}
	down := map[side]bool{}
	ask := func() error {
		return p.request(func(s side) error {
			if down[s] {
				return errors.New("down")
			}
			return nil
		})
	}
	want := func(w ...uint64) {
		t.Helper()
		if !reflect.DeepEqual(got, w) {
			t.Fatalf("got %v want %v", got, w)
		}
	}
	keys := func(n uint64) proto.InputCounts { return proto.InputCounts{Keys: n} }

	_, _ = ask(), ask()
	p.answered(sideUser, keys(1))
	p.answered(sideUser, keys(10))
	want() // the other helper has not answered yet
	p.answered(sideSecure, keys(2))
	want(3)
	p.answered(sideSecure, keys(20))
	want(3, 30)

	down[sideSecure] = true // one helper only
	_ = ask()
	p.answered(sideUser, keys(5))
	want(3, 30, 5)
	down[sideUser] = true
	if ask() == nil {
		t.Fatal("no error although neither helper took the request")
	}

	clear(down)
	_ = ask()
	p.answered(sideUser, keys(7))
	p.gone(sideSecure) // disconnects before it answers
	want(3, 30, 5, 7)

	_ = ask()
	p.forget()
	_ = ask()
	p.answered(sideUser, keys(100))
	p.answered(sideSecure, keys(100))
	p.answered(sideUser, keys(4))
	p.answered(sideSecure, keys(4))
	want(3, 30, 5, 7, 8)
}

func TestAddCountsAllFields(t *testing.T) {
	var one proto.InputCounts
	v := reflect.ValueOf(&one).Elem()
	for i := range v.NumField() {
		v.Field(i).SetUint(1)
	}
	sum := reflect.ValueOf(addCounts(one, one))
	for i := range sum.NumField() {
		if sum.Field(i).Uint() != 2 {
			t.Errorf("%s is not added", sum.Type().Field(i).Name)
		}
	}
}
