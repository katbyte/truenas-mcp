package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// ToMap is a record as a map of the names its JSON gives its values, for a caller that names them one at a time, as a tool that edits a
// setting by name does. A nil record is an empty map, so the caller can still fill it in. FromMap puts it back.
func ToMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%T is not a record: %w", v, err)
	}
	if out == nil {
		out = map[string]any{}
	}

	return out, nil
}

// FromMap is a record made of a map by the names its JSON gives its values, matched ignoring case as JSON does. A name the record does not
// have is an error listing the ones it has, so a typo cannot quietly change nothing; a value of the wrong kind says what the name takes.
func FromMap[T any](values map[string]any) (T, error) {
	var v T
	if names := Names[T](); names != nil {
		for _, key := range slices.Sorted(maps.Keys(values)) {
			if !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, key) }) {
				return v, fmt.Errorf("no %q (it has: %s)", key, strings.Join(names, ", "))
			}
		}
	}

	raw, err := json.Marshal(values)
	if err != nil {
		return v, err
	}

	if err := json.Unmarshal(raw, &v); err != nil {
		if wrong, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && wrong.Field != "" {
			return v, fmt.Errorf("%s takes %s, not %s", wrong.Field, takes(wrong.Type), given(wrong.Value))
		}

		return v, err
	}

	return v, nil
}

// takes is what a value of a Go type is, in plain words.
func takes(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	switch t.Kind() {
	case reflect.Bool:
		return asBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a whole number"
	case reflect.Float32, reflect.Float64:
		return asNumber
	case reflect.String:
		return asText
	case reflect.Slice, reflect.Array:
		return asList
	case reflect.Map, reflect.Struct:
		return asRecord
	default:
		return t.String()
	}
}

// given is what JSON calls a value it was given, in plain words: a number that does not fit is shown as it is.
func given(kind string) string {
	switch kind {
	case "string":
		return asText
	case "number":
		return asNumber
	case "bool":
		return asBool
	case "array":
		return asList
	case "object":
		return asRecord
	default:
		return strings.TrimPrefix(kind, "number ")
	}
}

// Names are the names a record's JSON gives its values, sorted: every one FromMap takes. A type that is not a record has none.
func Names[T any]() []string {
	fields := recordFields[T]()
	if fields == nil {
		return nil
	}

	return slices.Sorted(maps.Keys(fields))
}

// PlainNames are the names of a record's single values, a switch, a number or text, sorted: those a caller sets one at a time, without
// its lists and the records inside it.
func PlainNames[T any]() []string {
	names := []string{}
	for name, f := range recordFields[T]() {
		if zeroOf(f.Type) != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	return names
}

// Whole is a record read with ToMap with every single value it has. JSON leaves a value at rest out, and a switch that is off is still a
// switch, so each one missing is put in at rest: false, 0 or "".
func Whole[T any](values map[string]any) map[string]any {
	if values == nil {
		values = map[string]any{}
	}
	for name, f := range recordFields[T]() {
		if _, there := values[name]; !there {
			if zero := zeroOf(f.Type); zero != nil {
				values[name] = zero
			}
		}
	}

	return values
}

// zeroOf is a single value of a Go type at rest, as ToMap reads it, or nil for a list, a record or anything else.
func zeroOf(t reflect.Type) any {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	switch t.Kind() {
	case reflect.Bool:
		return false
	case reflect.String:
		return ""
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return float64(0)
	default:
		return nil
	}
}

// recordFields are a record's fields by the names its JSON gives them, or nil for a type that is not a record.
func recordFields[T any]() map[string]reflect.StructField {
	t := reflect.TypeFor[T]()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}

	fields, _ := jsonFields(t)

	return fields
}
