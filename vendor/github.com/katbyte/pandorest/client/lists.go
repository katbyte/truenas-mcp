package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/katbyte/go-kt/httpc"
)

// listKey marks a context whose call reads the list it answers item by item, as it arrives.
type listKey struct{}

// listReader is how a call made with ListInto or EachItem reads its list.
type listReader struct {
	// place is the members the list sits under, after the service's own AnswerIn: none for a list answered bare
	place []string
	// err is a mistake in how it was asked for, which the call reports unsent
	err error
	// begin is called as an answer starts, and hands back what to do should the same answer be read again from its start
	begin func() (again func() error)
	// item reads one item, decode putting it into what it is given
	item func(decode func(into any) error) error
}

// ListInto returns ctx marked so that a call made with it reads the list it answers into list, a pointer to a slice, one item at a time as it
// arrives, so the answer's text is never held whole. place names the members the list sits under in an answer that is a record, Items for
// {"Items": [...], "TotalRecordCount": 2}; the rest of the record is read into the call's answer as ever, its list left empty. It is for a big
// list answered at once, not one read page by page, and not with KeepAnswers.
func ListInto(ctx context.Context, list any, place ...string) context.Context {
	r := &listReader{place: place}
	into := reflect.ValueOf(list)
	if into.Kind() != reflect.Pointer || into.IsNil() || into.Elem().Kind() != reflect.Slice {
		r.err = fmt.Errorf("client.ListInto takes a pointer to a slice, not %T", list)

		return context.WithValue(ctx, listKey{}, r)
	}

	items := into.Elem()
	r.begin = func() func() error {
		had := items.Len()

		return func() error {
			items.SetLen(had)

			return nil
		}
	}
	r.item = func(decode func(any) error) error {
		item := reflect.New(items.Type().Elem())
		if err := decode(item.Interface()); err != nil {
			return err
		}
		items.Set(reflect.Append(items, item.Elem()))

		return nil
	}

	return context.WithValue(ctx, listKey{}, r)
}

// EachItem returns ctx marked so that a call made with it hands each item of the list it answers to each as it arrives, and holds none of them:
// the answer's text is never held whole, and an item is let go once each returns. An error from each stops the call and is its error. place is
// as for ListInto. An answer cut off part way is not read again once items have been handed over, since each would see them twice.
func EachItem[T any](ctx context.Context, each func(item T) error, place ...string) context.Context {
	handed := 0
	r := &listReader{place: place}
	r.begin = func() func() error {
		from := handed

		return func() error {
			if handed > from {
				return fmt.Errorf("the answer was cut off after %d items were handed over, and is not read again", handed-from)
			}

			return nil
		}
	}
	r.item = func(decode func(any) error) error {
		var item T
		if err := decode(&item); err != nil {
			return err
		}
		handed++

		return each(item)
	}

	return context.WithValue(ctx, listKey{}, r)
}

// listReaderOf is the list reader the call's context carries, or nil, and whether it can be used.
func listReaderOf(ctx context.Context) (*listReader, error) {
	r, ok := ctx.Value(listKey{}).(*listReader)
	switch {
	case !ok:
		return nil, nil
	case r.err != nil:
		return nil, r.err
	case ctx.Value(keepAnswers{}) != nil:
		return nil, errors.New("client.ListInto and EachItem let the list go as they read it, and KeepAnswers keeps it: use one or the other")
	}

	return r, nil
}

// fetchList sends the request and reads its list item by item. What it hands back as the answer's body is the rest of it, the list left empty,
// for the call's own answer to be read from; an answer that is not a list where one is looked for (a refusal, a redirect, a web page) is read whole.
func (r *Request) fetchList(req *http.Request, whole *httpc.Client, lists *listReader) (*http.Response, []byte, error) {
	place := lists.place
	if in := r.client.service.AnswerIn; in != "" {
		place = append([]string{in}, place...)
	}
	where := r.Method + " " + r.URL.Path

	var body []byte
	var again func() error
	var misfits []string
	resp, err := whole.FetchInto(req, r.client.service.maxResponse(), func(resp *http.Response, in io.Reader) error {
		body, misfits = nil, nil
		if again != nil {
			// the answer was cut off and is being read afresh
			if err := again(); err != nil {
				return err
			}
		}
		again = lists.begin()

		buffered := bufio.NewReader(in)
		if !slices.Contains(r.ExpectedStatusCodes, resp.StatusCode) || redirect(resp.StatusCode) || !startsJSON(buffered) {
			var err error
			body, err = io.ReadAll(buffered)

			return err
		}

		var rest bytes.Buffer
		text := &kept{in: buffered}
		decode := func(dec *json.Decoder) error {
			start := dec.InputOffset()
			text.from(start)

			return lists.item(func(into any) error {
				// read once, straight from the answer; only an item that does not decode is read again, from its text
				first := dec.Decode(into)
				if first == nil {
					return nil
				}
				raw := bytes.TrimLeft(text.since(start, dec.InputOffset()), ", \t\r\n")
				if !json.Valid(raw) {
					// cut off, or not JSON
					return first
				}

				reflect.ValueOf(into).Elem().SetZero()
				fits, err := r.client.decodeItem(raw, into)
				misfits = append(misfits, fits...)

				return err
			})
		}
		if err := walkTo(json.NewDecoder(text), place, &rest, decode); err != nil {
			return err
		}
		body = rest.Bytes()

		return nil
	})
	if len(misfits) > 0 && r.client.misfits != nil {
		r.client.misfits(where, misfits)
	}

	return resp, body, err
}

// kept is an answer as it is read, holding on to its text from a place on, so that an item that does not decode can be read again and shown.
type kept struct {
	in io.Reader
	// text is the answer from at on, as far as it has been read, and wanted where in the answer the text still wanted starts
	text       []byte
	at, wanted int64
}

func (k *kept) Read(p []byte) (int, error) {
	if k.wanted > k.at {
		k.text = k.text[:copy(k.text, k.text[k.wanted-k.at:])]
		k.at = k.wanted
	}

	n, err := k.in.Read(p)
	k.text = append(k.text, p[:n]...)

	return n, err
}

// from lets go of the text before a place in the answer, which is no longer wanted.
func (k *kept) from(place int64) { k.wanted = place }

// since is the answer's text between two places, the first no earlier than the last from.
func (k *kept) since(start, end int64) []byte { return k.text[start-k.at : end-k.at] }

// startsJSON says whether what is to come starts as a record or a list, past any space, leaving it to be read.
func startsJSON(in *bufio.Reader) bool {
	for {
		b, err := in.Peek(1)
		if err != nil {
			return false
		}
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = in.ReadByte()
		case '[', '{':
			return true
		default:
			return false
		}
	}
}

// walkTo reads a JSON value from dec down through the members of place to a list, handing each of its items to item, and writes the rest to
// out as it came, the list written empty.
func walkTo(dec *json.Decoder, place []string, out *bytes.Buffer, item func(dec *json.Decoder) error) error {
	at := "the answer"
	if len(place) > 0 {
		at = "the answer's " + strings.Join(place, ".")
	}

	return walk(dec, place, out, item, at)
}

func walk(dec *json.Decoder, place []string, out *bytes.Buffer, item func(dec *json.Decoder) error, at string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}

	if len(place) == 0 {
		if tok != json.Delim('[') {
			return fmt.Errorf("%s is not a list, which client.ListInto and EachItem read", at)
		}
		out.WriteString("[]")
		for dec.More() {
			if err := item(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token()

		return err
	}

	if tok != json.Delim('{') {
		return fmt.Errorf("%s is not there: the answer has no record with a %q in it", at, place[0])
	}
	out.WriteByte('{')
	found := false
	for n := 0; dec.More(); n++ {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok {
			return fmt.Errorf("%s: a record's key is not text", at)
		}
		if n > 0 {
			out.WriteByte(',')
		}
		quoted, _ := json.Marshal(name)
		out.Write(quoted)
		out.WriteByte(':')

		if name == place[0] && !found {
			found = true
			if err := walk(dec, place[1:], out, item, at); err != nil {
				return err
			}

			continue
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		out.Write(raw)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%s is not there: the answer has no %q", at, place[0])
	}
	out.WriteByte('}')

	return nil
}

// decodeItem reads one item of a list into what it is given, as the client reads any answer, leaving out what does not fit when the client was made to, and
// says where what was left out sat.
func (c *Client) decodeItem(raw []byte, into any) (misfits []string, err error) {
	if c.misfits != nil {
		if misfits, err := ReadWhatFits(raw, into); err == nil {
			return misfits, nil
		}
	}

	if err := json.Unmarshal(raw, into); err != nil {
		return nil, fmt.Errorf("an item of the list is not what this client reads there (%w): %s", err, c.redact(httpc.Preview(raw)))
	}

	return nil, nil
}
