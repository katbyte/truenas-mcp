package tools

import (
	"reflect"
	"strconv"
	"time"
)

// Instructions are what a client is told on connecting, after what go-kt says of every server: the rules that hold between these tools, said once so
// that no tool's description has to.
var Instructions = []string{
	"Every list takes limit (100 unless given, 1000 at most) and offset, and answers total, offset and, while there is another page, the next_offset to pass back as offset.",
	"A pool is named by its name or its number, a dataset by its whole name (tank/media/films), and a disk by its name (sda) or serial number.",
	"Sizes are in bytes and times in RFC 3339, in UTC. A pool's status stays ONLINE through damage ZFS can still read past: go by healthy, and by each disk's state and error counts.",
}

// when is a moment as an answer gives one, RFC 3339 in UTC, or "" for none.
func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.UTC().Format(time.RFC3339)
}

// property is the raw value of one of a dataset's ZFS properties, which the client holds each as a record of its own type with the same fields: ""
// when the dataset has no such property.
func property(p any) string {
	v := reflect.ValueOf(p)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return ""
	}
	raw := v.Elem().FieldByName("Rawvalue")
	if !raw.IsValid() || raw.Kind() != reflect.String {
		return ""
	}

	return raw.String()
}

// bytesOf is a size property as a number of bytes: 0 for none, as ZFS writes a quota that is not set.
func bytesOf(p any) int64 {
	n, err := strconv.ParseInt(property(p), 10, 64)
	if err != nil {
		return 0
	}

	return n
}
