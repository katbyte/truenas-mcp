package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// ReadWhatFits decodes an answer into what into points at, as json.Unmarshal does, except that a value of the wrong kind (a record
// where the model has text) is left out rather than failing the whole answer. It answers the places left out, such as
// "panels.config.config" or "items[2].size", in the order met. A connection that decodes a call's answer uses it in place of
// json.Unmarshal to keep a call useful against a server that surprises the model; the places are its to log. An answer that is
// not JSON, or not the kind of value into is at all, is still an error.
func ReadWhatFits(data []byte, into any) (misfits []string, err error) {
	presize(data, into)

	first := json.Unmarshal(data, into)
	var syntax *json.SyntaxError
	if first == nil || errors.As(first, &syntax) {
		return nil, first
	}

	target := reflect.ValueOf(into)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return nil, first
	}
	var tree any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&tree); err != nil {
		return nil, first
	}
	fitted, ok := fit(tree, target.Type().Elem(), "", &misfits)
	if !ok {
		return nil, first
	}
	pruned, err := json.Marshal(fitted)
	if err != nil {
		return nil, first
	}

	target.Elem().SetZero()
	if err := json.Unmarshal(pruned, into); err != nil {
		return misfits, err
	}

	return misfits, nil
}

// fit is a decoded value with what does not fit t taken out, each place taken out added to misfits, and false where the value
// itself does not fit.
func fit(v any, t reflect.Type, place string, misfits *[]string) (any, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if v == nil || t.Kind() == reflect.Interface {
		return v, true
	}
	if !keepsExtra(t) && (t.Implements(unmarshaler) || reflect.PointerTo(t).Implements(unmarshaler)) {
		raw, err := json.Marshal(v)

		return v, err == nil && json.Unmarshal(raw, reflect.New(t).Interface()) == nil
	}

	switch t.Kind() {
	case reflect.Struct:
		fields, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		byName, folded := jsonFields(t)
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			f, found := byName[key]
			if !found {
				f, found = folded[strings.ToLower(key)]
			}
			if !found {
				continue
			}
			if kept, ok := fit(fields[key], f.Type, join(place, key), misfits); ok {
				fields[key] = kept
			} else {
				delete(fields, key)
				*misfits = append(*misfits, join(place, key))
			}
		}

		return fields, true
	case reflect.Map:
		entries, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			if kept, ok := fit(entries[key], t.Elem(), join(place, key), misfits); ok {
				entries[key] = kept
			} else {
				delete(entries, key)
				*misfits = append(*misfits, join(place, key))
			}
		}

		return entries, true
	case reflect.Slice, reflect.Array:
		if text, ok := v.(string); ok && t.Elem().Kind() == reflect.Uint8 {
			return text, true // bytes are written as text
		}
		items, ok := v.([]any)
		if !ok {
			return nil, false
		}
		for i, item := range items {
			at := place + "[" + strconv.Itoa(i) + "]"
			if kept, ok := fit(item, t.Elem(), at, misfits); ok {
				items[i] = kept
			} else {
				items[i] = nil
				*misfits = append(*misfits, at)
			}
		}

		return items, true
	default:
		return v, plainFits(v, t)
	}
}

// plainFits reports whether a decoded plain value can be held as t: text as a string, true or false as a bool, and a number as a
// number type it is in range of.
func plainFits(v any, t reflect.Type) bool {
	switch t.Kind() {
	case reflect.String:
		_, ok := v.(string)
		return ok
	case reflect.Bool:
		_, ok := v.(bool)
		return ok
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := v.(json.Number)
		_, err := strconv.ParseInt(string(n), 10, t.Bits())
		return ok && err == nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, ok := v.(json.Number)
		_, err := strconv.ParseUint(string(n), 10, t.Bits())
		return ok && err == nil
	case reflect.Float32, reflect.Float64:
		n, ok := v.(json.Number)
		_, err := strconv.ParseFloat(string(n), t.Bits())
		return ok && err == nil
	default:
		return true
	}
}

// jsonFields are a struct's fields by the key each is read from, and by that key in lower case, with the fields of a struct
// embedded without a name of its own among them.
func jsonFields(t reflect.Type) (byName, folded map[string]reflect.StructField) {
	byName, folded = map[string]reflect.StructField{}, map[string]reflect.StructField{}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-" || !f.IsExported() && !f.Anonymous:
			continue
		case f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct:
			inner, innerFolded := jsonFields(f.Type)
			maps.Copy(byName, inner)
			maps.Copy(folded, innerFolded)

			continue
		case name == "":
			name = f.Name
		}
		byName[name] = f
		folded[strings.ToLower(name)] = f
	}

	return byName, folded
}

// keepsExtra reports whether a type is a record that keeps the keys it has beyond its fields, which reads its own JSON and is
// still walked field by field.
func keepsExtra(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for f := range t.Fields() {
		if f.Tag.Get("pandorest") == "extra" {
			return true
		}
	}

	return false
}

// join is a place with a key under it.
func join(place, key string) string {
	if place == "" {
		return key
	}

	return place + "." + key
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()
