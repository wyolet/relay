package jsonunion

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestArray(t *testing.T) {
	decode := func(data []byte) (any, error) {
		typ, err := Type[string](data, "item")
		if err != nil {
			return nil, err
		}
		return Decode[any](data, &struct{ N int }{}, typ+" item")
	}
	for _, wire := range []string{"null", "[]", `[{"type":"a","N":1}]`} {
		if got, err := Array([]byte(wire), "input", decode); err != nil || got == nil {
			t.Errorf("%s: got (%v, %v)", wire, got, err)
		}
	}
	for _, wire := range []string{`{}`, `[{"type":1}]`, `[{"type":"a"},{"type":"b","N":false}]`} {
		got, err := Array([]byte(wire), "input", decode)
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); got != nil || !ok {
			t.Errorf("%s: got (%v, %v)", wire, got, err)
		}
	}
}
