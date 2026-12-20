package client

import (
	"fmt"
	"strconv"
	"strings"
)

// A server that keeps a thing's settings as a list of named fields, as the *arr keep an indexer's or a download client's, has its
// package generated with helpers to read one by name and set them by name (the config's Settings). These do the reading and converting.

// Choice is one of the values a setting that takes one of a list offers: its name, and the value sent for it.
type Choice struct {
	Name  string
	Value any
}

// SettingValue is v made into what a setting of the kind holds, as the *arr name the kinds: a number from "2.5" for "number", true or
// false from text for "checkbox", and for "select" the value of the choice v names, by its name or its value. Empty text clears a
// number. Any other kind, and a value already of the right kind, is taken as it is.
func SettingValue(kind string, choices []Choice, v any) (any, error) {
	s, text := v.(string)
	if !text {
		return v, nil
	}
	s = strings.TrimSpace(s)

	switch strings.ToLower(kind) {
	case "number":
		if s == "" {
			return nil, nil
		}
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", s)
		}

		return n, nil
	case "checkbox":
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not true or false", s)
		}

		return b, nil
	case "select":
		if len(choices) == 0 {
			return v, nil
		}
		names := make([]string, 0, len(choices))
		for _, c := range choices {
			if strings.EqualFold(c.Name, s) || fmt.Sprint(c.Value) == s {
				return c.Value, nil
			}
			names = append(names, c.Name)
		}

		return nil, fmt.Errorf("%q is not one of: %s", s, strings.Join(names, ", "))
	}

	return v, nil
}

// SameSetting says whether a setting's name is the one asked for, ignoring case and underscores, so api_key finds apiKey.
func SameSetting(name, asked string) bool {
	plain := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "_", "") }

	return strings.EqualFold(plain(name), plain(asked))
}

// SettingText is a setting's value as text: "" when it has none, and a number as it would be typed.
func SettingText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// SettingNumber is a setting's value as a number, and whether it holds one: a number, or text that reads as one.
func SettingNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)

		return n, err == nil
	}

	return 0, false
}

// SettingNumbers is a setting's value as a list of whole numbers, such as the categories an indexer syncs; what is not a number is left out.
func SettingNumbers(v any) []int {
	list, ok := v.([]any)
	if !ok {
		return nil
	}

	out := make([]int, 0, len(list))
	for _, item := range list {
		if n, ok := SettingNumber(item); ok {
			out = append(out, int(n))
		}
	}

	return out
}
