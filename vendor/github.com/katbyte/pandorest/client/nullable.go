package client

import (
	"bytes"
	"encoding/json"
)

// Nullable is a field a server reads three ways: left out, null, or a value. The zero Nullable is left out, Null is null, which
// is how such a server is asked to clear a value, and NullableOf is a value, its zero included. A service whose config sets
// SendNull holds every field the document says may be null as one, in the records it sends.
type Nullable[T any] struct {
	value T
	state nullableState
}

// nullableState is which of the three a Nullable is; the zero is left out.
type nullableState uint8

const (
	nullableUnset nullableState = iota
	nullableNull
	nullableValue
)

// NullableOf is a field sent as a value, "" and 0 included.
func NullableOf[T any](value T) Nullable[T] { return Nullable[T]{value: value, state: nullableValue} }

// Null is a field sent as null.
func Null[T any]() Nullable[T] { return Nullable[T]{state: nullableNull} }

// NullIfZero is a field sent as the value, or as null when the value is "", 0 or the like: for a server that clears a setting only on a null.
func NullIfZero[T comparable](value T) Nullable[T] {
	var zero T
	if value == zero {
		return Null[T]()
	}

	return NullableOf(value)
}

// Get is the value, and whether there is one: false for a field left out or null.
func (n Nullable[T]) Get() (T, bool) { return n.value, n.state == nullableValue }

// Value is the value, or the zero for a field left out or null.
func (n Nullable[T]) Value() T { return n.value }

// IsNull reports whether the field is null.
func (n Nullable[T]) IsNull() bool { return n.state == nullableNull }

// IsZero reports whether the field is left out, which is also how the JSON encoder knows to leave it out.
func (n Nullable[T]) IsZero() bool { return n.state == nullableUnset }

// MarshalJSON writes the value, or null for a field that is null or that must be written with nothing set.
func (n Nullable[T]) MarshalJSON() ([]byte, error) {
	if n.state != nullableValue {
		return []byte(jsonNull), nil
	}

	return json.Marshal(n.value)
}

// UnmarshalJSON reads null as null and anything else as the value; a field the server left out is never read, and stays left out.
func (n *Nullable[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte(jsonNull)) {
		*n = Null[T]()

		return nil
	}

	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*n = NullableOf(v)

	return nil
}
