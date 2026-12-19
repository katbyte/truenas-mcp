package client

import (
	"bytes"
	"reflect"
	"strings"
	"sync"
)

const (
	// bigRecord is the size in bytes from which a record is worth counting a list of: growing such a list copies every record in it each time
	bigRecord = 128
	// mostPresized is how many times an answer's own size a list may be made ahead of reading it, so an answer of empty records cannot ask for
	// more memory than reading it would have
	mostPresized = 32
)

// presize counts each list of big records at the top of an answer and makes it the size it will need, so decoding fills it without growing it. A
// long list grown as it is read costs four times its size in copies. An answer it cannot follow is left for the decoder to refuse.
func presize(data []byte, into any) {
	v := reflect.ValueOf(into)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return
	}
	v = v.Elem()

	i := skipSpace(data, 0)
	if i >= len(data) {
		return
	}

	switch {
	case v.Kind() == reflect.Slice && data[i] == '[' && bigElement(v.Type()):
		n, _ := countList(data, i)
		makeRoom(v, n, len(data))
	case v.Kind() == reflect.Struct && data[i] == '{':
		if lists := bigLists(v.Type()); len(lists) > 0 {
			presizeFields(data, skipSpace(data, i+1), v, lists)
		}
	}
}

// presizeFields walks the keys at the top of a record, from i, and makes room in each list of big records it meets.
func presizeFields(data []byte, i int, v reflect.Value, lists []bigList) {
	for i < len(data) && data[i] == '"' {
		end := endOfText(data, i)
		if end < 0 {
			return
		}
		key := data[i+1 : end-1]

		i = skipSpace(data, end)
		if i >= len(data) || data[i] != ':' {
			return
		}
		if i = skipSpace(data, i+1); i >= len(data) {
			return
		}

		var next int
		if at := listNamed(lists, key); at >= 0 && data[i] == '[' {
			var n int
			if n, next = countList(data, i); next >= 0 {
				makeRoom(v.Field(at), n, len(data))
			}
		} else {
			next = endOfValue(data, i)
		}
		if next <= i {
			return
		}

		if i = skipSpace(data, next); i < len(data) && data[i] == ',' {
			i = skipSpace(data, i+1)
		}
	}
}

// makeRoom gives a list room for n records, unless it has it already or that is far more than the answer could fill.
func makeRoom(list reflect.Value, n, answer int) {
	if n <= list.Cap() || !list.CanSet() || uintptr(n)*list.Type().Elem().Size() > uintptr(mostPresized*answer) {
		return
	}
	list.Set(reflect.MakeSlice(list.Type(), 0, n))
}

// bigList is a field of a record that holds a list of big records, by the key it is read from.
type bigList struct {
	key   []byte
	field int
}

// listsOf remembers each record type's lists of big records, so a type is looked over once.
var listsOf sync.Map

func bigLists(t reflect.Type) []bigList {
	if known, ok := listsOf.Load(t); ok {
		if lists, ok := known.([]bigList); ok {
			return lists
		}
	}

	var lists []bigList
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || f.Anonymous || name == "-" || f.Type.Kind() != reflect.Slice || !bigElement(f.Type) {
			continue
		}
		if name == "" {
			name = f.Name
		}
		lists = append(lists, bigList{key: []byte(name), field: i})
	}
	listsOf.Store(t, lists)

	return lists
}

// bigElement reports whether a list type holds records big enough to count first.
func bigElement(list reflect.Type) bool {
	return list.Elem().Kind() == reflect.Struct && list.Elem().Size() >= bigRecord
}

// listNamed is the field of the list read from key, however the key is cased, as the decoder matches them, or -1.
func listNamed(lists []bigList, key []byte) int {
	for _, l := range lists {
		if bytes.EqualFold(l.key, key) {
			return l.field
		}
	}

	return -1
}

func skipSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\n' || data[i] == '\t' || data[i] == '\r') {
		i++
	}

	return i
}

// endOfText is where the text that opens at i ends, past its closing quote, or -1 when it does not close.
func endOfText(data []byte, i int) int {
	for i++; i < len(data); i++ {
		quote := bytes.IndexByte(data[i:], '"')
		if quote < 0 {
			return -1
		}
		i += quote

		// a quote after an odd number of backslashes is part of the text
		slashes := 0
		for k := i - 1; data[k] == '\\'; k-- {
			slashes++
		}
		if slashes%2 == 0 {
			return i + 1
		}
	}

	return -1
}

// endOfValue is where the value that starts at i ends, or -1 when text in it does not close. It follows brackets and text and checks nothing
// else, which is the decoder's to do.
func endOfValue(data []byte, i int) int {
	depth := 0
	for i < len(data) {
		switch data[i] {
		case '"':
			if i = endOfText(data, i); i < 0 || depth == 0 {
				return i
			}

			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
			if depth < 0 {
				return i
			}
		case ',':
			if depth == 0 {
				return i
			}
		}
		i++
	}

	return i
}

// countList counts what the list that opens at i holds and says where it ends, or -1 when it cannot be followed.
func countList(data []byte, i int) (n, next int) {
	i = skipSpace(data, i+1)
	for i < len(data) && data[i] != ']' {
		end := endOfValue(data, i)
		if end <= i {
			return 0, -1
		}
		n++

		if i = skipSpace(data, end); i < len(data) && data[i] == ',' {
			i = skipSpace(data, i+1)
		}
	}
	if i >= len(data) {
		return 0, -1
	}

	return n, i + 1
}
