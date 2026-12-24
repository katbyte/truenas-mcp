package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// MarshalExtra writes a record that keeps keys beyond its fields: the fields, then each key of extra that no field has. It is what a
// generated record's MarshalJSON calls, with the record as a type of no methods, so it is written plainly. Its fields of numbered
// keys, where it has them, are written as MarshalNumbered does.
func MarshalExtra(record any, extra map[string]any, numbered ...NumberedKeys) ([]byte, error) {
	data, err := json.Marshal(record)
	if err != nil || len(extra) == 0 && !slices.ContainsFunc(numbered, func(keys NumberedKeys) bool { return keys.held() > 0 }) {
		return data, err
	}

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	names, _ := fieldNames(reflect.TypeOf(record))
	for _, keys := range numbered {
		if err := keys.write(func(key string, raw json.RawMessage) {
			if !names[key] {
				all[key] = raw
			}
		}); err != nil {
			return nil, err
		}
	}
	for key, value := range extra {
		if _, held := all[key]; held || names[key] {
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
// UnmarshalJSON calls, with the record as a type of no methods. Its fields of numbered keys, where it has them, take theirs first.
func UnmarshalExtra(data []byte, record any, numbered ...NumberedKeys) (map[string]any, error) {
	if err := json.Unmarshal(data, record); err != nil {
		return nil, err
	}

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	// the longest name first, so that one name beginning another does not take its keys
	numbered = slices.Clone(numbered)
	slices.SortStableFunc(numbered, func(a, b NumberedKeys) int { return len(b.name) - len(a.name) })

	// a key reaches a field however it is cased, as the decoder matches them
	_, folded := fieldNames(reflect.TypeOf(record))
	var extra map[string]any
	for key, raw := range all {
		if folded[strings.ToLower(key)] {
			continue
		}
		if took, err := takeNumbered(numbered, key, raw); took || err != nil {
			if err != nil {
				return nil, err
			}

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

// MarshalNumbered writes a record with fields of numbered keys: Proxmox VE describes a guest's network cards as one value, net[n],
// and sends net0, net1 and so on. Each such field is a map by number, written as one key for each number. It is what a generated
// record's MarshalJSON calls, with the record as a type of no methods and each such field named with Numbered.
func MarshalNumbered(record any, numbered ...NumberedKeys) ([]byte, error) {
	return MarshalExtra(record, nil, numbered...)
}

// UnmarshalNumbered reads a record with fields of numbered keys: each key that is a field's name and a number goes into that field's
// map under the number, unless a field of its own has that very key. It is what a generated record's UnmarshalJSON calls.
func UnmarshalNumbered(data []byte, record any, numbered ...NumberedKeys) error {
	_, err := UnmarshalExtra(data, record, numbered...)

	return err
}

// NumberedKeys is one field of numbered keys, made with Numbered: the name before the number, and the map by number that holds them.
type NumberedKeys struct {
	name  string
	held  func() int
	write func(put func(key string, raw json.RawMessage)) error
	take  func(number int, raw json.RawMessage) error
}

// Numbered names a field of numbered keys for MarshalNumbered and UnmarshalNumbered: Numbered("net", &m.NetN) is net0, net1 and so on.
func Numbered[T any](name string, held *map[int]T) NumberedKeys { //nolint:gocritic // by pointer, so a read can make a map that is not there yet
	return NumberedKeys{
		name: name,
		held: func() int { return len(*held) },
		write: func(put func(key string, raw json.RawMessage)) error {
			for number, value := range *held {
				key := name + strconv.Itoa(number)
				if number < 0 {
					return fmt.Errorf("%s: a numbered key takes 0 or more", key)
				}
				raw, err := json.Marshal(value)
				if err != nil {
					return fmt.Errorf("the key %s: %w", key, err)
				}
				put(key, raw)
			}

			return nil
		},
		take: func(number int, raw json.RawMessage) error {
			var value T
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
			if *held == nil {
				*held = map[int]T{}
			}
			(*held)[number] = value

			return nil
		},
	}
}

// takeNumbered puts a key that is one of the fields' names and a number into that field's map, and reports whether it was one.
func takeNumbered(numbered []NumberedKeys, key string, raw json.RawMessage) (took bool, err error) {
	for _, keys := range numbered {
		digits, ok := strings.CutPrefix(key, keys.name)
		number, failed := strconv.Atoi(digits)
		if !ok || failed != nil || strconv.Itoa(number) != digits || number < 0 {
			continue
		}
		if err := keys.take(number, raw); err != nil {
			return true, fmt.Errorf("the key %s: %w", key, err)
		}

		return true, nil
	}

	return false, nil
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
