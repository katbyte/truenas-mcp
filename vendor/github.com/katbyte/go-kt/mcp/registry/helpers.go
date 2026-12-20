package registry

import "time"

const (
	// DefaultLimit is the rows a page holds when a call names no limit: one default for every list, so a client need not learn each one's.
	DefaultLimit = 100
	// MaxLimit caps a page: a limit of a million is one call reading everything into a client's context, which a limit is there to stop.
	MaxLimit = 1000
)

// PageIn is the two arguments every list takes, embedded in its input: the same whatever is listed, so a client that has paged one list can page
// them all. A list whose page is not DefaultLimit gives its own Limit and Offset and makes a PageIn of them, with the limit settled (LimitOr).
type PageIn struct {
	Limit  int `json:"limit,omitempty"  jsonschema:"rows to return, default 100, at most 1000"`
	Offset int `json:"offset,omitempty" jsonschema:"rows to skip: a previous page's next_offset"`
}

// Args is the limit and offset a list uses: DefaultLimit when no limit is given, never more than MaxLimit, never before the start.
func (p PageIn) Args() (limit, offset int) {
	return min(LimitOr(p.Limit, DefaultLimit), MaxLimit), max(p.Offset, 0)
}

// PageOut is what every list answers beside its rows, embedded in its answer: how many there are in all, where this page starts, and where the next
// one does.
type PageOut struct {
	Total      int `json:"total"                 jsonschema:"rows there are in all, of which this page is a slice"`
	Offset     int `json:"offset"                jsonschema:"where this page starts"`
	NextOffset int `json:"next_offset,omitempty" jsonschema:"pass back as offset for the next page; absent on the last"`
}

// Paged is where a page of n rows from offset sits in a list of total rows.
func Paged(offset, n, total int) PageOut {
	return PageOut{Total: total, Offset: offset, NextOffset: NextOffset(offset, n, total)}
}

// Page is one page of a list held whole: at most the limit of rows from the offset, and where they sit in the whole.
func Page[T any](all []T, in PageIn) ([]T, PageOut) {
	limit, offset := in.Args()
	from := min(offset, len(all))
	rows := all[from:min(from+limit, len(all))]

	return rows, Paged(offset, len(rows), len(all))
}

// Window is one page of a list the server pages itself by page number, read with fetch, which is given the page, counted from 1, and its size, and
// answers its rows and how many there are in all. An offset that is not a whole number of pages falls inside one, so that page and the next are read
// and cut to the rows asked for: dividing it by the limit would round it down and answer rows before it.
func Window[T any](in PageIn, fetch func(page, size int) ([]T, int, error)) ([]T, PageOut, error) {
	limit, offset := in.Args()
	first := offset / limit
	rows, total, err := fetch(first+1, limit)
	if err != nil {
		return nil, PageOut{}, err
	}

	// some servers, such as Technitium, answer a page past the end with their last one, which would be answered again
	if offset >= total {
		return rows[:0], Paged(offset, 0, total), nil
	}

	if skip := offset - first*limit; skip > 0 {
		if (first+1)*limit < total {
			more, _, err := fetch(first+2, limit)
			if err != nil {
				return nil, PageOut{}, err
			}
			rows = append(rows, more...)
		}
		rows = rows[min(skip, len(rows)):]
		rows = rows[:min(limit, len(rows))]
	}

	return rows, Paged(offset, len(rows), total), nil
}

// LimitOr is the page size a call asked for, or def when it asked for none.
func LimitOr(limit, def int) int {
	if limit <= 0 {
		return def
	}

	return limit
}

// NextOffset is where the page after one of n rows from offset starts, out of total, or 0 when that page was the last.
func NextOffset(offset, n, total int) int {
	if n == 0 || offset+n >= total {
		return 0
	}

	return offset + n
}

// WaitFor is how long a call asked to wait for a job it started, in seconds: def when it did not say, and no wait at all when it asked for less
// than none.
func WaitFor(seconds int, def time.Duration) time.Duration {
	switch {
	case seconds < 0:
		return 0
	case seconds == 0:
		return def
	}

	return time.Duration(seconds) * time.Second
}
