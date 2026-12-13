package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// MarshalExtra writes a record that keeps keys beyond its fields: the fields, then each key of extra that no field has. It is what a
// generated record's MarshalJSON calls, with the record as a type of no methods, so it is written plainly.
func MarshalExtra(record any, extra map[string]any) ([]byte, error) {
	data, err := json.Marshal(record)
	if err != nil || len(extra) == 0 {
		return data, err
	}

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	names, _ := fieldNames(reflect.TypeOf(record))
	for key, value := range extra {
		if names[key] {
			continue
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("the extra key %s: %w", key, err)
		}
		all[key] = raw
	}

	return json.Marshal(all)
}

// UnmarshalExtra reads a record that keeps keys beyond its fields: the fields into record, and the keys no field has as the answer,
// nil when there are none. A number among them is a json.Number, so it is written back as it came. It is what a generated record's
// UnmarshalJSON calls, with the record as a type of no methods.
func UnmarshalExtra(data []byte, record any) (map[string]any, error) {
	if err := json.Unmarshal(data, record); err != nil {
		return nil, err
	}

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	// a key reaches a field however it is cased, as the decoder matches them
	_, folded := fieldNames(reflect.TypeOf(record))
	var extra map[string]any
	for key, raw := range all {
		if folded[strings.ToLower(key)] {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("the extra key %s: %w", key, err)
		}
		if extra == nil {
			extra = map[string]any{}
		}
		extra[key] = value
	}

	return extra, nil
}

// fieldNames are the keys a struct's fields are written under, as written and lowercased.
func fieldNames(t reflect.Type) (names, folded map[string]bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	names, folded = map[string]bool{}, map[string]bool{}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case !f.IsExported(), name == "-":
			continue
		case name == "":
			name = f.Name
		}
		names[name], folded[strings.ToLower(name)] = true, true
	}

	return names, folded
}
