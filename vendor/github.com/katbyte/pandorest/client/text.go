package client

import (
	"fmt"
	"strconv"
	"strings"
)

// The functions here set an option from text, for the Set method a generated options struct has when its service asks for one: a
// caller holding names and text, as a record's fields or a server's settings come, fills the options without knowing the Go fields.
// Empty text sets nothing. name is the option's, for the error.

// SetNumber sets a number held by pointer from text.
func SetNumber[T int | int64 | float32 | float64](into **T, name, text string) error {
	if text == "" {
		return nil
	}

	var v T
	switch p := any(&v).(type) {
	case *int:
		n, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil {
			return fmt.Errorf("%s is a whole number, and %q is not one", name, text)
		}
		*p = n
	case *int64:
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return fmt.Errorf("%s is a whole number, and %q is not one", name, text)
		}
		*p = n
	case *float32:
		f, err := strconv.ParseFloat(strings.TrimSpace(text), 32)
		if err != nil {
			return fmt.Errorf("%s is a number, and %q is not one", name, text)
		}
		*p = float32(f)
	case *float64:
		f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			return fmt.Errorf("%s is a number, and %q is not one", name, text)
		}
		*p = f
	}
	*into = &v

	return nil
}

// SetBool sets a true or false held by pointer from text, in any of the ways Go writes one (true, false, 1, 0).
func SetBool(into **bool, name, text string) error {
	if text == "" {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(text))
	if err != nil {
		return fmt.Errorf("%s is true or false, and %q is neither", name, text)
	}
	*into = &v

	return nil
}

// SetWhole sets a whole number held by value, as an id is, from text.
func SetWhole[T ~int | ~int64](into *T, name, text string) error {
	if text == "" {
		return nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(text), 10, strconv.IntSize)
	if err != nil {
		return fmt.Errorf("%s is a whole number, and %q is not one", name, text)
	}
	*into = T(n)

	return nil
}

// SetTexts sets a list of text from its values comma separated.
func SetTexts[T ~string](into *[]T, text string) {
	if text == "" {
		return
	}

	parts := strings.Split(text, ",")
	*into = make([]T, len(parts))
	for i, part := range parts {
		(*into)[i] = T(part)
	}
}

// SetWholes sets a list of whole numbers from its values comma separated.
func SetWholes[T ~int | ~int64](into *[]T, name, text string) error {
	if text == "" {
		return nil
	}

	parts := strings.Split(text, ",")
	out := make([]T, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(strings.TrimSpace(part), 10, strconv.IntSize)
		if err != nil {
			return fmt.Errorf("%s is whole numbers comma separated, and %q is not", name, text)
		}
		out[i] = T(n)
	}
	*into = out

	return nil
}
