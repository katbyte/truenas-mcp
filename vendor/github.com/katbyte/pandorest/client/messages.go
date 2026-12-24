package client

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxMessage is the longest plain text MessagesIn takes as what the server said; a longer one is a page, not a message.
const maxMessage = 500

// MessagesIn is a Service's Messages for a server that says what went wrong in members of a JSON body, or of each record in a list of
// them: each member named, in order, as its text, each text of a list, or each value of a record by its name ("name: is required"), once
// each. A short body that is not JSON is taken as the message itself, unless it is a page.
func MessagesIn(names ...string) func(body []byte) []string {
	return func(body []byte) []string {
		text := strings.TrimSpace(string(body))
		switch {
		case text == "":
			return nil
		case text[0] == '{' || text[0] == '[':
			var whole any
			if json.Unmarshal(body, &whole) != nil {
				return nil
			}
			var items []any
			switch x := whole.(type) {
			case []any:
				items = x
			case map[string]any:
				items = []any{x}
			}

			var out []string
			for _, item := range items {
				var said []string
				switch x := item.(type) {
				case string:
					said = saidIn(x)
				case map[string]any:
					for _, name := range names {
						said = append(said, saidIn(x[name])...)
					}
				}
				for _, one := range said {
					if !slices.Contains(out, one) {
						out = append(out, one)
					}
				}
			}

			return out
		case text[0] == '"':
			var said string
			if json.Unmarshal(body, &said) != nil {
				return nil
			}

			return saidIn(said)
		case text[0] == '<' || len(text) > maxMessage || !utf8.ValidString(text):
			return nil
		}

		return []string{text}
	}
}

// saidIn is what a member of an error body says: its text, each text of a list, or each value of a record by its name.
func saidIn(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	case []any:
		for _, item := range x {
			out = append(out, saidIn(item)...)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(x)) {
			for _, said := range saidIn(x[key]) {
				out = append(out, key+": "+said)
			}
		}
	}

	return out
}

// ErrorBody is the body of an answer with a status its operation does not document, read as T, for a caller that wants more of what the
// server said than its messages. It is false when err holds no such answer, or the body is not a T.
func ErrorBody[T any](err error) (T, bool) {
	var v T
	failed, ok := errors.AsType[*StatusError](err)
	if !ok || len(failed.body) == 0 || json.Unmarshal(failed.body, &v) != nil {
		return v, false
	}

	return v, true
}

// Record is the record a call answered, or its error: Record(c.GetMovie(ctx, id)) for a call whose answer is one record.
func Record[T any, R interface{ Record() (T, error) }](res R, err error) (T, error) {
	if err != nil {
		var none T

		return none, err
	}

	return res.Record()
}
