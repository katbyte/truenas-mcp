package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Union is a value that is one of several records, held as it came. A generated union type embeds it and says which records
// those are, with a method per member that hands the record over as that member, and Kind where the records name themselves
// by a field. A caller builds one from a record with UnionOf.
type Union struct {
	Raw json.RawMessage
}

// UnionOf is the union holding a record; the record is written as it is, so a member record of the wrong kind is sent as it is.
func UnionOf(record any) (Union, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return Union{}, err
	}

	return Union{Raw: raw}, nil
}

// UnionOfValue is the union holding a plain value: text, a number, true or false, or a list or map of them, which always write
// as JSON. A number that is not one (NaN) is held as null. A generated union's <Name>Of<Kind> calls it.
func UnionOfValue(v any) Union {
	raw, err := json.Marshal(v)
	if err != nil {
		return Union{Raw: json.RawMessage(jsonNull)}
	}

	return Union{Raw: raw}
}

// UnionIs reports whether a union holds the text value.
func UnionIs(u Union, value string) bool {
	var text string

	return json.Unmarshal(u.Raw, &text) == nil && text == value
}

// MarshalJSON writes the record as it came, or null for a union holding nothing.
func (u Union) MarshalJSON() ([]byte, error) {
	if len(u.Raw) == 0 {
		return []byte(jsonNull), nil
	}

	return u.Raw, nil
}

// UnmarshalJSON keeps the record as it came.
func (u *Union) UnmarshalJSON(data []byte) error {
	u.Raw = append(json.RawMessage(nil), data...)

	return nil
}

// Kind is the value of the field the records name themselves by, "" for a union holding nothing or a record without it.
func (u Union) Kind(field string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(u.Raw, &fields); err != nil {
		return ""
	}
	var kind string
	_ = json.Unmarshal(fields[field], &kind)

	return kind
}

// UnionAs hands the value over as the member T. Where the records name themselves by a field, the record is that member only
// when the field holds one of kinds, and another kind is an error naming both; without such a field (field "") the record is
// decoded strictly, so one of another member's shape fails on the key T has no field for.
func UnionAs[T any](u Union, field string, kinds ...string) (T, error) {
	var zero T
	if len(u.Raw) == 0 {
		return zero, errors.New("the union holds nothing")
	}
	if field != "" {
		if trimmed := bytes.TrimSpace(u.Raw); len(trimmed) > 0 && trimmed[0] != '{' {
			return zero, fmt.Errorf("the value is %s, not a record", writtenAs(trimmed[0]))
		}
		if got := u.Kind(field); !slices.Contains(kinds, got) {
			return zero, fmt.Errorf("the record is a %q, not a %s", got, strings.Join(quoted(kinds), " or "))
		}

		return Decode[T](u.Raw)
	}

	return DecodeStrict[T](u.Raw)
}

// quoted is each word in quotes.
func quoted(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = fmt.Sprintf("%q", w)
	}

	return out
}

// The plain words the errors use for what kind a value is.
const (
	asText   = "text"
	asNumber = "a number"
	asBool   = "true or false"
	asList   = "a list"
	asRecord = "a record"
)

// writtenAs names a JSON value by its first character: text, a number, a list.
func writtenAs(first byte) string {
	switch first {
	case '"':
		return asText
	case '[':
		return asList
	case 't', 'f':
		return asBool
	case 'n':
		return jsonNull
	default:
		return asNumber
	}
}
