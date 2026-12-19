// Package jsonunion decodes type-tagged JSON values and arrays.
// Callers choose the concrete types and handle unknown tags.
package jsonunion

import (
	"encoding/json"
	"fmt"
)

func Type[T ~string](data []byte, label string) (T, error) {
	var probe struct {
		Type T `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	return probe.Type, nil
}

// Decode takes a concrete pointer and returns a nil interface on failure.
func Decode[T any](data []byte, dst T, label string) (T, error) {
	if err := json.Unmarshal(data, dst); err != nil {
		var zero T
		return zero, fmt.Errorf("%s: %w", label, err)
	}
	return dst, nil
}

func Array[T any](data []byte, label string, decode func([]byte) (T, error)) ([]T, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, fmt.Errorf("%s array: %w", label, err)
	}
	return Elements(raws, decode)
}

func Elements[T any](raws []json.RawMessage, decode func([]byte) (T, error)) ([]T, error) {
	result := make([]T, len(raws))
	for i, raw := range raws {
		v, err := decode(raw)
		if err != nil {
			return nil, err
		}
		result[i] = v
	}
	return result, nil
}
