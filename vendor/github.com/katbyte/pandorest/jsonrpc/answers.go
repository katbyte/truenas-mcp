package jsonrpc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/katbyte/pandorest/openapi"
	"github.com/katbyte/pandorest/shapes"
)

// described is a shape seen in answers as a list of methods describes a value, written as the list's own schemas are, so it is read as one.
type described struct {
	Type                 string                `json:"type,omitempty"`
	Format               string                `json:"format,omitempty"`
	Title                string                `json:"title,omitempty"`
	Description          string                `json:"description,omitempty"`
	Items                *described            `json:"items,omitempty"`
	Properties           map[string]*described `json:"properties,omitempty"`
	AdditionalProperties *described            `json:"additionalProperties,omitempty"`
	AnyOf                []*described          `json:"anyOf,omitempty"`
	Name                 string                `json:"_name_,omitempty"`
	Required             *bool                 `json:"_required_,omitempty"`
	Learned              bool                  `json:"x-learned,omitempty"`
}

// learn gives each method the list leaves untyped the answer a real server was seen to give it, named for the method (ConfigAreaRegistryList
// answers a ConfigAreaRegistryListResult) unless the list names it.
func learn(methods map[string]*method, answers shapes.File) error {
	for name, m := range methods {
		seen := answers[name]
		if seen == nil || slices.Contains(seen.Kinds, shapes.NotJSON) || len(m.Returns) != 1 || !loose(m.Returns[0]) || vaguer(seen, m.Returns[0]) {
			continue
		}
		if record := holdsItself(seen, nil); record != "" {
			return fmt.Errorf("%s: the record %s holds itself, which a list of methods cannot say: leave the place inside it out of Records", name, record)
		}

		title := m.Returns[0].Title
		if !classLike(title) {
			title = openapi.Camel(name) + "Result"
		}
		d := answered(seen, title)
		d.Description = m.Returns[0].Description

		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		var learned schema
		if err := json.Unmarshal(data, &learned); err != nil {
			return err
		}
		m.Returns = []*schema{&learned}
	}

	return nil
}

// answered is a shape seen in answers as a list of methods describes it. A record is titled for where it sits, so each has a type of its own
// name, unless it is a record several places answer, which is titled the same at each so that they share one type. A place seen as nothing,
// or as more than one kind of value, is left untyped.
func answered(seen *shapes.Shape, title string) *described {
	out := &described{}
	if seen.Any {
		return out
	}
	if seen.Record != "" {
		title = seen.Record
	}

	switch seen.Kind() {
	case shapes.Array:
		out.Type = typeArray
		if seen.Items != nil {
			out.Items = answered(seen.Items, title+"Item")
		}

	case shapes.Object:
		out.Type = typeObject
		switch {
		case seen.Keyed != nil:
			out.AdditionalProperties = answered(seen.Keyed, title+"Value")
		case len(seen.Fields) > 0:
			out.Title, out.Properties, out.Learned = title, map[string]*described{}, true
			for _, name := range slices.Sorted(maps.Keys(seen.Fields)) {
				needed := !slices.Contains(seen.Optional, name)
				property := answered(seen.Fields[name], title+openapi.Camel(name))
				property.Name, property.Required = name, &needed
				out.Properties[name] = property
			}
		}

	case shapes.Date:
		out.Type, out.Format = typeString, "date-time"

	case shapes.Zero:
		// 0 was all that was seen, which a fraction's place answers as well as a whole number's
		out.Type = shapes.Number

	default:
		out.Type = seen.Kind()
	}

	// a value that was null at least once is that value or null
	if !seen.Null || out.Type == "" {
		return out
	}

	return &described{AnyOf: []*described{out, {Type: typeNull}}}
}

// holdsItself is the name of a record that holds itself somewhere in a shape, as one joined with a place inside it does, or "". A list of methods
// writes each record out in full, so it cannot say that.
func holdsItself(seen *shapes.Shape, down []*shapes.Shape) string {
	if seen == nil {
		return ""
	}
	if i := slices.Index(down, seen); i >= 0 {
		// the way round passes through the record
		for _, s := range down[i:] {
			if s.Record != "" {
				return s.Record
			}
		}

		return "a record"
	}

	down = append(down, seen)
	inner := []*shapes.Shape{seen.Items, seen.Keyed}
	for _, name := range slices.Sorted(maps.Keys(seen.Fields)) {
		inner = append(inner, seen.Fields[name])
	}
	for _, s := range inner {
		if record := holdsItself(s, down); record != "" {
			return record
		}
	}

	return ""
}

// vaguer reports whether a shape seen says no more than the list's own loose schema: seen as nothing or as several kinds, or as a list only
// ever empty where the list says what its items are, so the list's []map[string]any does not become []any.
func vaguer(seen *shapes.Shape, s *schema) bool {
	s, _ = unwrapNull(s)
	switch {
	case seen.Kind() == "":
		return true
	case seen.Kind() != shapes.Array || s == nil || s.Type != typeArray:
		return false
	case seen.Items == nil:
		return true
	}

	item := itemSchema(s)
	if item == nil && len(s.Items) > 0 && json.Unmarshal(s.Items, &item) != nil {
		return false
	}

	return item != nil && vaguer(seen.Items, item)
}

// loose reports whether a schema says nothing of what a value holds: anything, a record of anything, a list of those, or one of them or null.
func loose(s *schema) bool {
	if inner, nullable := unwrapNull(s); nullable {
		return loose(inner)
	}
	switch {
	case s == nil:
		return true
	case len(s.AnyOf) > 0 || len(s.OneOf) > 0 || len(s.AllOf) > 0 || len(s.Enum) > 0 || len(s.Const) > 0 || len(s.PrefixItems) > 0 || len(s.Properties) > 0:
		return false
	case s.Type == typeArray:
		return looseItems(s)
	case s.Type == "" || s.Type == typeObject:
		return len(bytes.TrimSpace(s.Items)) == 0 && looseRaw(s.AdditionalProperties)
	}

	return false
}

// looseItems reports whether a list's items say nothing of what they hold, as one schema or pydantic's list of one.
func looseItems(s *schema) bool {
	if item := itemSchema(s); item != nil {
		return loose(item)
	}

	return looseRaw(s.Items)
}

// looseRaw reports whether a schema not yet read says nothing of what a value holds: none at all, true, or a loose schema. False, which says
// a record takes no other keys, is not loose.
func looseRaw(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("true")) || bytes.Equal(raw, []byte("null")):
		return true
	case raw[0] != '{':
		return false
	}

	var s schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return false
	}

	return loose(&s)
}
