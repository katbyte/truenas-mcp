package client

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Page is one page of a list as a generated Window method reads it: its results, and how many the whole list holds when the server said.
type Page[T any] struct {
	Items []T
	Total int
	// Known is whether the server gave a total that can be believed; without one the list is read from its start and counted.
	Known bool
}

// windowTries is how many times a window is aimed again at a server whose pages are not the length asked for, before the list is read
// from its start instead.
const windowTries = 4

// HeaderCount is the count a response header carries, such as a list's total, and whether the server sent one.
func HeaderCount(resp *http.Response, header string) (count int, ok bool) {
	if resp == nil {
		return 0, false
	}
	count, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get(header)))
	if err != nil || count < 0 {
		return 0, false
	}

	return count, true
}

// WindowByNumber is results offset to offset+limit of a list paged by page number, and how many the list holds, loading only the pages
// those results are on. first is the number of the first page, and ask the page size to ask for first: limit, or 0 for a server that
// fixes its own page size, which is asked for its first page to learn it and is handed no size.
//
// A server may answer fewer a page than asked for without saying so, which moves every page after the first, so a page that comes back
// short is checked against the total, and the window aimed again by the length the server really pages by. Where no total can be
// believed, the list is read from its start and counted.
func WindowByNumber[T any](offset, limit, first, ask int, load func(number, size int) (Page[T], error)) (items []T, total int, err error) {
	if limit <= 0 {
		return nil, 0, errors.New("a window of results takes a limit above 0")
	}
	offset, sized := max(offset, 0), ask > 0

	// a page asked for twice is loaded once
	type asked struct{ number, size int }
	held := map[asked]Page[T]{}
	get := func(number, size int) (Page[T], error) {
		if !sized {
			size = 0
		}
		if p, ok := held[asked{number, size}]; ok {
			return p, nil
		}
		p, err := load(number, size)
		if err != nil {
			return p, fmt.Errorf("loading results: %w", err)
		}
		held[asked{number, size}] = p

		return p, nil
	}

	size := ask
aim:
	for range windowTries {
		if size == 0 {
			// the first page says how long a page is
			p, err := get(first, limit)
			if err != nil {
				return nil, 0, err
			}
			if !p.Known {
				break
			}
			if len(p.Items) == 0 {
				return nil, p.Total, nil
			}
			size = len(p.Items)
		}

		k := offset / size
		p, err := get(first+k, size)
		if err != nil {
			return nil, 0, err
		}
		if !p.Known {
			break
		}
		n, reached := len(p.Items), k*size+len(p.Items)
		total = p.Total

		// a page that is not the length asked for is that page by the length it has, so aiming again by that length need not load it twice
		if sized && n > 0 {
			held[asked{first + k, n}] = p
		}

		switch {
		case n > size:
			// the server pages by a length of its own
			size = n

			continue
		case n == 0 && total > 0 && total <= k*size:
			return nil, total, nil
		case n == 0 && k > 0, total < reached && k > 0 && n < size:
			// nothing where the total says there is something, a total of nothing unchecked, or past the total by the length asked
			// for: the server may page by a shorter one, and its first page says by which
			size = 0

			continue
		case total > reached && n < size:
			// short with more to come: the server pages by this length, not the one asked for
			size = n

			continue
		case total < reached:
			// more results than the total says: it is not to be believed
			break aim
		case n < size && k > 0:
			// a short page that reaches the total is the last, unless the server pages by its length: then the next page has results
			next, failed := get(first+k+1, size)
			if failed != nil {
				return nil, 0, failed
			}
			if len(next.Items) > 0 {
				size = n

				continue
			}
		default:
			// a full page, or the whole list on its first
		}

		items = append(items, p.Items[min(offset-k*size, n):]...)
		for len(items) < limit && n == size && (k+1)*size < total {
			k++
			if p, err = get(first+k, size); err != nil {
				return nil, 0, err
			}
			if n = len(p.Items); n > size {
				break aim
			}
			items = append(items, p.Items...)
		}

		return items[:min(len(items), limit)], total, nil
	}

	// read from the start: the first page's length is the page length, and a shorter page is the last
	items, total = nil, 0
	for number, length := first, 0; ; number++ {
		p, err := get(number, DefaultPageSize)
		if err != nil {
			return nil, 0, err
		}
		n := len(p.Items)
		if n == 0 {
			break
		}
		if length == 0 {
			length = n
		}
		if from, to := max(offset-total, 0), min(offset+limit-total, n); from < to {
			items = append(items, p.Items[from:to]...)
		}
		total += n
		if n < length {
			break
		}
	}

	return items, total, nil
}

// WindowByIndex is results offset to offset+limit of a list paged by where a page starts, and how many the list holds: the window is
// asked for as it is, and for the rest of it where the server answers fewer than asked. Where no total can be believed, the list is read
// from its start and counted.
func WindowByIndex[T any](offset, limit int, load func(start, size int) (Page[T], error)) (items []T, total int, err error) {
	if limit <= 0 {
		return nil, 0, errors.New("a window of results takes a limit above 0")
	}
	offset = max(offset, 0)

	p, err := load(offset, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("loading results: %w", err)
	}
	// a total is believed when it covers the page it came with; one of nothing is, for a page of nothing, only at the list's start
	if n := len(p.Items); p.Known && (n > 0 && p.Total >= offset+n || n == 0 && (p.Total > 0 || offset == 0)) {
		items = p.Items
		for n := len(items); len(items) < limit && n > 0 && offset+len(items) < p.Total; {
			next, err := load(offset+len(items), limit-len(items))
			if err != nil {
				return nil, 0, fmt.Errorf("loading results: %w", err)
			}
			n = len(next.Items)
			items = append(items, next.Items...)
		}

		return items[:min(len(items), limit)], p.Total, nil
	}

	// read from the start: the first page's length is the page length, and a shorter page is the last
	for length := 0; ; {
		p, err := load(total, DefaultPageSize)
		if err != nil {
			return nil, 0, fmt.Errorf("loading results: %w", err)
		}
		n := len(p.Items)
		if n == 0 {
			break
		}
		if length == 0 {
			length = n
		}
		if from, to := max(offset-total, 0), min(offset+limit-total, n); from < to {
			items = append(items, p.Items[from:to]...)
		}
		total += n
		if n < length {
			break
		}
	}

	return items, total, nil
}
