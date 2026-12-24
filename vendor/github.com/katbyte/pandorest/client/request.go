package client

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/katbyte/go-kt/httpc"
)

// Options is what a generated options struct implements: the query and
// header parameters it holds.
type Options interface {
	ToHeaders() *Headers
	ToQuery() *QueryParams
}

// FormOptions is an options struct that also holds the fields of a form body, as a generated one does for an operation that takes a form.
type FormOptions interface {
	ToForm() *QueryParams
}

// UploadOptions is an options struct that also holds the parts of a multipart body, as a generated one does for an operation that takes
// an upload.
type UploadOptions interface {
	ToMultipart() *Parts
}

// formMedia is the media type of a form body.
const formMedia = "application/x-www-form-urlencoded"

// File is one file a request uploads.
type File struct {
	// Name is the file name the server is told; the name of the option it is set on when empty.
	Name string
	// Content is the file itself, read once as the request is sent. A File with none is left out.
	Content io.Reader
	// ContentType is the file's media type; application/octet-stream when empty.
	ContentType string
}

// Parts are the parts of a multipart body from an options object: text and files, sent in the order added.
type Parts struct {
	parts []part
}

type part struct {
	name, value string
	file        *File
}

// Append adds a part of text.
func (p *Parts) Append(key, value string) {
	p.parts = append(p.parts, part{name: key, value: value})
}

// AppendFile adds a file.
func (p *Parts) AppendFile(key string, file File) {
	p.parts = append(p.parts, part{name: key, file: &file})
}

// attach makes the parts the request's body. Text alone is held as bytes, so a request turned away can be sent again; a file is read
// once as it is sent, never held whole, and the body's length is given when every file knows its own.
func (p *Parts) attach(req *http.Request) error {
	var buf bytes.Buffer
	var pieces []io.Reader
	w, length, files := multipart.NewWriter(&buf), int64(0), false

	for _, pt := range p.parts {
		if pt.file == nil {
			if err := w.WriteField(pt.name, pt.value); err != nil {
				return fmt.Errorf("%s %s: writing part %s: %w", req.Method, req.URL.Path, pt.name, err)
			}

			continue
		}

		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", multipart.FileContentDisposition(pt.name, cmp.Or(pt.file.Name, pt.name)))
		header.Set("Content-Type", cmp.Or(pt.file.ContentType, "application/octet-stream"))
		if _, err := w.CreatePart(header); err != nil {
			return fmt.Errorf("%s %s: writing file %s: %w", req.Method, req.URL.Path, pt.name, err)
		}

		// what is written so far goes before the file, and the file is read where it stands
		pieces = append(pieces, bytes.NewReader(bytes.Clone(buf.Bytes())), pt.file.Content)
		if size := lengthOf(pt.file.Content); size < 0 || length < 0 {
			length = -1
		} else {
			length += int64(buf.Len()) + size
		}
		buf.Reset()
		files = true
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("%s %s: writing the request body: %w", req.Method, req.URL.Path, err)
	}

	end := buf.Bytes()
	req.Header.Set("Content-Type", w.FormDataContentType())
	if !files {
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(end)), nil }
	}
	if length >= 0 {
		length += int64(len(end))
	}
	req.ContentLength = length
	req.Body = io.NopCloser(io.MultiReader(append(pieces, bytes.NewReader(end))...))

	return nil
}

// lengthOf is how many bytes are left in a reader that knows, and -1 for one that does not.
func lengthOf(r io.Reader) int64 {
	switch b := r.(type) {
	case *bytes.Reader:
		return int64(b.Len())
	case *bytes.Buffer:
		return int64(b.Len())
	case *strings.Reader:
		return int64(b.Len())
	default:
		return -1
	}
}

// Headers are request headers from an options object.
type Headers struct {
	values http.Header
}

// Append adds a header.
func (h *Headers) Append(key, value string) {
	if h.values == nil {
		h.values = http.Header{}
	}
	h.values.Add(key, value)
}

// Values returns the headers.
func (h *Headers) Values() http.Header { return h.values }

// QueryParams are query parameters from an options object.
type QueryParams struct {
	values url.Values
}

// Append adds a query parameter.
func (q *QueryParams) Append(key, value string) {
	if q.values == nil {
		q.values = url.Values{}
	}
	q.values.Add(key, value)
}

// Values returns the parameters.
func (q *QueryParams) Values() url.Values { return q.values }

// RequestOptions describes one request.
type RequestOptions struct {
	// Accept is the media type the operation is documented to answer when
	// that is not JSON: a file's, or an event stream's. The request asks for
	// it first, since a server may choose its answer by what it is asked
	// for, and for JSON after it, which is how a refusal reads. Empty asks
	// for JSON alone.
	Accept string
	// ContentType is the media type of the request body, when there is one.
	ContentType string
	// ExpectedStatusCodes are the statuses the operation documents; any
	// other is a *StatusError.
	ExpectedStatusCodes []int
	HTTPMethod          string
	// Operation is the Go name of the operation the request is for, which a
	// generated method sets so that a record of calls (WithCalls) names it
	// without matching paths; empty for a request written by hand.
	Operation string
	// OptionsObject supplies query parameters and headers; nil for none.
	OptionsObject Options
	// Path is the escaped path below BaseURL.
	Path string
	// StreamResponse leaves a successful response's body unread for the
	// caller, for operations that answer a file.
	StreamResponse bool
}

// Request is a request being built.
type Request struct {
	*http.Request

	ExpectedStatusCodes []int
	StreamResponse      bool

	client      *Client
	contentType string
	operation   string
	// credentialed is whether the authorizer put anything on the request
	credentialed bool
}

// NewRequest builds a request with authentication, the fixed client headers
// and the options object applied.
func (c *Client) NewRequest(ctx context.Context, input RequestOptions) (*Request, error) {
	u := c.BaseURL + input.Path
	var headers http.Header
	if input.OptionsObject != nil {
		if q := input.OptionsObject.ToQuery(); q != nil && len(q.Values()) > 0 {
			u += "?" + q.Values().Encode()
		}
		if h := input.OptionsObject.ToHeaders(); h != nil {
			headers = h.Values()
		}
	}

	req, err := http.NewRequestWithContext(ctx, input.HTTPMethod, u, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", input.HTTPMethod, input.Path, err)
	}
	req.Header.Set("Accept", accept(input.Accept))
	if c.service.UserAgent != "" {
		req.Header.Set("User-Agent", c.service.UserAgent)
	}

	// a form goes in the body, held as bytes so a request turned away can be sent again
	if f, ok := input.OptionsObject.(FormOptions); ok {
		if form := f.ToForm(); form != nil && len(form.Values()) > 0 {
			b := []byte(form.Values().Encode())
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
			req.ContentLength = int64(len(b))
			req.Body = io.NopCloser(bytes.NewReader(b))
			req.Header.Set("Content-Type", formMedia)
		}
	}

	// an upload's parts go in the body too
	if u, ok := input.OptionsObject.(UploadOptions); ok {
		if parts := u.ToMultipart(); parts != nil && len(parts.parts) > 0 {
			if err := parts.attach(req); err != nil {
				return nil, err
			}
		}
	}

	// a credential is a header or a query parameter the authorizer adds, or a cookie the server gave a session
	plain, query := len(req.Header), req.URL.RawQuery
	c.Authorizer.Authorize(req)
	credentialed := len(req.Header) != plain || req.URL.RawQuery != query || (c.HTTPClient.Jar != nil && len(c.HTTPClient.Jar.Cookies(req.URL)) > 0)
	maps.Copy(req.Header, headers)

	return &Request{Request: req, ExpectedStatusCodes: input.ExpectedStatusCodes, StreamResponse: input.StreamResponse, client: c, contentType: input.ContentType, operation: input.Operation, credentialed: credentialed}, nil
}

// accept is the Accept header of an operation documented to answer
// mediaType.
func accept(mediaType string) string {
	if mediaType == "" || mediaType == jsonMedia {
		return jsonMedia
	}

	return mediaType + ", " + jsonMedia + ";q=0.9"
}

// Marshal sets the request body to payload as JSON.
func (r *Request) Marshal(payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("%s %s: writing the request body: %w", r.Method, r.URL.Path, err)
	}

	// held as bytes, so a request turned away before it was acted on can be sent again with its body
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	r.ContentLength = int64(len(b))
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.Header.Set("Content-Type", cmp.Or(r.contentType, jsonMedia))

	return nil
}

// SetBody sets the request body to raw bytes of the given media type, or the
// operation's own when contentType is empty. A nil body sends none. An
// operation that takes a range of types (image/*) needs the concrete one.
func (r *Request) SetBody(body io.Reader, contentType string) error {
	if body == nil {
		return nil
	}
	contentType = cmp.Or(contentType, r.contentType)
	if strings.Contains(contentType, "*") {
		return fmt.Errorf("%s %s: name the body's content type (the operation takes %s)", r.Method, r.URL.Path, contentType)
	}

	// a reader that knows its length says so, so the upload is not sent chunked
	r.Body = io.NopCloser(body)
	r.ContentLength = lengthOf(body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}

	return nil
}

// Execute sends the request. The response is returned whenever the server answered, including with a *StatusError, so the caller can read its
// status and body. Its body is held, and readable again until Unmarshal decodes it, unless the request streams a successful response, which is
// then the caller's to read and close.
func (r *Request) Execute(ctx context.Context) (*Response, error) {
	resp, err := r.attempt(ctx)

	// a read the server refused for now is asked again, as its service says
	for n := 0; r.refusedForNow(err) && n+1 < max(1, cmp.Or(r.client.retry.Tries, httpc.DefaultTries)); n++ {
		if !pause(ctx, r.wait(n)) {
			break
		}
		resp, err = r.attempt(ctx)
	}

	return resp, err
}

// refusedForNow reports whether err is the refusal of a read the service says is worth asking again.
func (r *Request) refusedForNow(err error) bool {
	o := r.client.service.Outcome
	if o == nil || o.Again == nil || r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	refused, ok := errors.AsType[*OutcomeError](err)

	return ok && o.Again(refused)
}

// wait is how long to wait after try n (from 0) was refused: the service's waits, or httpc's own 1s, 2s, 4s.
func (r *Request) wait(n int) time.Duration {
	if r.client.retry.Wait != nil {
		return r.client.retry.Wait(n)
	}

	return time.Second << n
}

// pause waits d, and reports false when ctx ends first.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// attempt sends the request once, as Execute says.
func (r *Request) attempt(ctx context.Context) (*Response, error) {
	req := r.WithContext(ctx)
	if r.StreamResponse {
		return r.stream(req)
	}
	service := r.client.service
	r.client.calls.record(r.Method, r.URL.Path, r.operation)

	lists, err := listReaderOf(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", r.Method, r.URL.Path, err)
	}

	// the whole answer, asked for again if it stops part way, through whatever HTTPClient is now: a test puts its own there; a list the caller
	// reads item by item is read as it arrives
	whole := *r.client.retries
	whole.Client = r.sender(req, cmp.Or(r.client.HTTPClient.Timeout, service.timeout()))
	var httpResp *http.Response
	var body []byte
	if lists != nil {
		httpResp, body, err = r.fetchList(req, &whole, lists) //nolint:bodyclose // FetchInto hands the response back with its body read and closed
	} else {
		httpResp, body, err = whole.Fetch(req, service.maxResponse()) //nolint:bodyclose // Fetch hands the response back with its body read and closed
	}
	if httpResp == nil {
		return nil, r.client.redactErr(fmt.Errorf("%s %s: %w", r.Method, r.URL.Path, httpc.RedactError(err)))
	}
	resp := held(httpResp, body, r.client)

	// a status the operation does not document keeps its status whether or not its body could be read
	if !slices.Contains(r.ExpectedStatusCodes, httpResp.StatusCode) {
		return resp, r.statusError(httpResp, body)
	}

	switch {
	case errors.Is(err, httpc.ErrTooLarge):
		return resp, fmt.Errorf("%s %s: the answer is over %d MiB, more than this client holds: ask for less at a time", r.Method, r.URL.Path, service.maxResponse()>>20)
	case err != nil:
		return resp, r.client.redactErr(fmt.Errorf("%s %s: %w", r.Method, r.URL.Path, httpc.RedactError(err)))
	case !redirect(httpResp.StatusCode) && httpc.IsWebPage(httpResp.Header.Get("Content-Type"), body):
		return resp, fmt.Errorf("%s %s: answered with a web page, not %s's API: %s", r.Method, r.URL.Path, service.name(), cmp.Or(service.WebPageAdvice, "check the server url"))
	default:
		// a service that says in the body whether the call worked is read there
		return resp, r.outcomeError(body)
	}
}

// stream sends a request whose answer is a file: a successful one is handed
// back unread, and has as long as its context gives it rather than the time
// one answer read whole gets.
func (r *Request) stream(req *http.Request) (*Response, error) {
	r.client.calls.record(r.Method, r.URL.Path, r.operation)
	httpResp, err := r.sender(req, 0).Do(req)
	if err != nil {
		return nil, r.client.redactErr(fmt.Errorf("%s %s: %w", r.Method, r.URL.Path, httpc.RedactError(err)))
	}
	if slices.Contains(r.ExpectedStatusCodes, httpResp.StatusCode) {
		return r.file(httpResp)
	}

	// a refusal is small whatever the call would have streamed
	body, _ := io.ReadAll(io.LimitReader(httpResp.Body, r.client.service.maxResponse()))
	_ = httpResp.Body.Close()

	return held(httpResp, body, r.client), r.statusError(httpResp, body)
}

// refusalSize is the most of a file read to see whether it is a refusal, which is a few hundred bytes.
const refusalSize = 64 << 10

// file hands back the file a server sent, unread. For a service that says in the body whether a call worked, a small JSON answer carrying
// one of its failures is the refusal it is; any other is handed back whole, the bytes read put back in front.
func (r *Request) file(httpResp *http.Response) (*Response, error) {
	o := r.client.service.Outcome
	if o == nil || o.Field == "" || !jsonAnswer(httpResp.Header.Get("Content-Type")) {
		return &Response{Response: httpResp, client: r.client}, nil
	}

	head, err := io.ReadAll(io.LimitReader(httpResp.Body, refusalSize+1))
	if err == nil && len(head) <= refusalSize {
		if refused := r.outcomeError(head); refused != nil {
			_ = httpResp.Body.Close()

			return held(httpResp, head, r.client), refused
		}
	}

	httpResp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), httpResp.Body), httpResp.Body}

	return &Response{Response: httpResp, client: r.client}, nil
}

// jsonAnswer reports whether a content type is JSON: application/json, text/json or one that ends +json.
func jsonAnswer(contentType string) bool {
	base, _, _ := strings.Cut(strings.ToLower(contentType), ";")
	base = strings.TrimSpace(base)

	return base == "application/json" || base == "text/json" || strings.HasSuffix(base, "+json")
}

func redirect(status int) bool {
	return status >= http.StatusMultipleChoices && status < http.StatusBadRequest
}

// handBack marks a context whose call follows no redirect.
type handBack struct{}

// HandBackRedirects returns ctx marked so that a call made with it follows no redirect, the service's rule and its operation's aside: one
// is handed back as the call's error, and RedirectTo says where it points. For a download that may send its caller to a magnet: link.
func HandBackRedirects(ctx context.Context) context.Context {
	return context.WithValue(ctx, handBack{}, true)
}

// RedirectTo is where a redirect a call was handed back points, or "" for any other error.
func RedirectTo(err error) string {
	if failed, ok := errors.AsType[*StatusError](err); ok {
		return failed.location
	}

	return ""
}

// unfollowed is a redirect rule that follows none and hands the redirect back.
func unfollowed(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// sender is what the request is sent through: HTTPClient as it is now, with
// the time the whole request has (none, for a file) and the redirect rule
// its operation's document makes for it.
//
// An operation that documents a redirect and nothing else as an answer (a
// login that sends its caller on) is handed the redirect back as it came, to
// read where it points and what cookie it set. One that documents a redirect
// beside a 2xx has it followed to that answer, the credentials staying on
// the server's host, whatever the service does with the rest. A redirect no
// operation documents is the service's to refuse or follow, which is also
// the rule for a client put in HTTPClient's place that has none of its own.
// A call whose context hands redirects back follows none.
func (r *Request) sender(req *http.Request, timeout time.Duration) *http.Client {
	sender := *r.client.HTTPClient
	sender.Timeout = timeout

	documented := slices.ContainsFunc(r.ExpectedStatusCodes, redirect)
	beyond := slices.ContainsFunc(r.ExpectedStatusCodes, func(status int) bool { return !redirect(status) })
	switch {
	case req.Context().Value(handBack{}) != nil:
		sender.CheckRedirect = unfollowed
	case documented && beyond:
		sender.CheckRedirect = r.client.follow
	case documented:
		sender.CheckRedirect = unfollowed
	case sender.CheckRedirect == nil:
		sender.CheckRedirect = r.client.redirects
	}

	return &sender
}

// statusError is an answer with a status the operation does not document,
// with what the server said went wrong where the service can read its body,
// and what the service knows of that status.
func (r *Request) statusError(resp *http.Response, body []byte) *StatusError {
	service := r.client.service
	e := &StatusError{StatusError: &httpc.StatusError{Method: r.Method, Path: r.client.redact(r.URL.Path), StatusCode: resp.StatusCode, Expected: r.ExpectedStatusCodes, Body: r.client.redact(httpc.Preview(body))}, body: body}

	// a request sent once says nothing of how often it was sent
	if tries := httpc.Tries(resp); tries > 1 {
		e.Tries = tries
	}
	if redirect(resp.StatusCode) {
		e.location = resp.Header.Get("Location")
	}
	if service.Messages != nil {
		e.Messages = service.Messages(body)
		for i, m := range e.Messages {
			e.Messages[i] = r.client.redact(m)
		}
	}
	if len(e.Messages) > 0 {
		e.Body = strings.Join(e.Messages, "; ")
	}
	if service.Note != nil {
		e.Note = service.Note(Failure{StatusCode: resp.StatusCode, Body: body, Credentialed: r.credentialed})
	}

	return e
}

// Response is a server's answer.
type Response struct {
	*http.Response

	// body is the answer when it was read whole, until it is read into a model and let go; a stream has none
	body  []byte
	held  bool
	spent bool
	// client is the one that asked, whose secrets an error must not repeat
	client *Client
}

// held is a response whose body has been read, and can be read again.
func held(resp *http.Response, body []byte, c *Client) *Response {
	resp.Body = io.NopCloser(bytes.NewReader(body))

	return &Response{Response: resp, body: body, held: true, client: c}
}

// Unmarshal decodes the JSON body into model, then lets the body go, so a large answer is not held twice while the caller works on it. An empty
// body leaves model as it is. One that does not decode is kept, to be read again.
func (r *Response) Unmarshal(model any) error {
	if err := r.hold(); err != nil {
		return err
	}

	if r.Request != nil {
		if into := r.Request.Context().Value(answerInto{}); into != nil {
			model = into
		}
	}
	if err := r.decode(model); err != nil {
		return err
	}
	r.release()

	return nil
}

// decode reads the held body into model, leaving out what does not fit when the client was made to.
func (r *Response) decode(model any) error {
	body := r.body
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}

	if r.client != nil {
		if body = r.client.Inside(r.body); body == nil {
			return fmt.Errorf("%s %s: the answer has no %q, which is where this server puts what it answers: %s", r.Request.Method, r.Request.URL.Path, r.client.service.AnswerIn, r.client.redact(httpc.Preview(r.body)))
		}
	}

	if r.client != nil && r.client.misfits != nil {
		misfits, err := ReadWhatFits(body, model)
		if len(misfits) > 0 && err == nil {
			r.client.misfits(r.Request.Method+" "+r.Request.URL.Path, misfits)
		}
		if err == nil {
			return nil
		}
	}

	presize(body, model)
	if err := json.Unmarshal(body, model); err != nil {
		return fmt.Errorf("%s %s: the answer is not what this client reads there (%w): %s", r.Request.Method, r.Request.URL.Path, err, r.client.redact(httpc.Preview(r.body)))
	}

	return nil
}

// Inside is the part of an answer a call reads into its model: what sits inside the service's AnswerIn, or all of it for a service that wraps
// nothing or an answer it leaves bare (BareAnswers). It is nil for an answer missing the member every answer should have.
func (c *Client) Inside(body []byte) []byte {
	if c.service.AnswerIn == "" {
		return body
	}
	if inner := Member(body, c.service.AnswerIn); inner != nil {
		return inner
	}
	if c.service.BareAnswers {
		return body
	}

	return nil
}

// Text sets into to the body as it was sent, for an operation that answers short text and not JSON, leaving the body readable again: being short,
// it costs little to keep. What the server calls the answer is not looked at: one that sends bare text may label it JSON.
func (r *Response) Text(into *string) error {
	if err := r.hold(); err != nil {
		return err
	}
	*into = string(r.body)

	return nil
}

// answerInto marks a context whose call reads its answer into the caller's own record.
type answerInto struct{}

// AnswerInto returns ctx marked so that a call made with it reads its answer into into, a pointer to a record of the caller's own with
// only the fields it wants, and leaves the call's own answer empty: a big answer is then held only as large as the caller needs. It is
// for one call; a list read page by page would read every page into the same record.
func AnswerInto(ctx context.Context, into any) context.Context {
	return context.WithValue(ctx, answerInto{}, into)
}

// keepAnswers marks a context whose answers stay readable once decoded.
type keepAnswers struct{}

// KeepAnswers returns ctx marked so that an answer read into its model stays in HttpResponse.Body, for a caller that reads it raw as well, as the
// sweep does.
func KeepAnswers(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepAnswers{}, true)
}

// release lets the body go once it has been read into what the caller asked for, unless the request's context keeps it. Reading it a second time,
// here or straight from Body, is an error rather than an empty answer.
func (r *Response) release() {
	if r.Request != nil && r.Request.Context().Value(keepAnswers{}) != nil {
		return
	}

	r.body, r.spent = nil, true
	r.Body = spentBody{r.spentError()}
}

// spentError is what reading an answer that was let go says, naming how to keep it.
func (r *Response) spentError() error {
	where := "the answer"
	if r.Request != nil {
		where = r.Request.Method + " " + r.Request.URL.Path
	}

	return fmt.Errorf("%s: the answer was read once already, and let go; pass client.KeepAnswers(ctx) to read it again", where)
}

// spentBody stands in for an answer that was let go, so reading it raw fails with why rather than reading as empty.
type spentBody struct{ err error }

func (b spentBody) Read([]byte) (int, error) { return 0, b.err }

func (spentBody) Close() error { return nil }

// hold reads the body whole, if it has not been, and leaves it readable again.
func (r *Response) hold() error {
	if r.spent {
		return r.spentError()
	}

	if !r.held {
		body, err := io.ReadAll(io.LimitReader(r.Body, DefaultMaxResponse))
		_ = r.Body.Close()
		if err != nil {
			return fmt.Errorf("%s %s: reading the answer: %w", r.Request.Method, r.Request.URL.Path, err)
		}
		r.body, r.held = body, true
	}
	r.Body = io.NopCloser(bytes.NewReader(r.body))

	return nil
}

// StatusError is an answer with a status the operation does not document. Its
// Body is what the server said went wrong, or the start of what it sent when
// that is not one of the service's error shapes, and its Note what the
// service knows of that status. It is httpc's status error, which is what it
// unwraps to, with the server's words kept apart as well as joined.
type StatusError struct {
	*httpc.StatusError

	// Messages are what the server said went wrong, each thing it said as
	// one entry, when the service could read them out of the body: a failed
	// validation's fields one by one.
	Messages []string

	// body is what the server sent, whole, for ErrorBody to read, and location where a redirect pointed
	body     []byte
	location string
}

// Unwrap is the httpc status error this one is.
func (e *StatusError) Unwrap() error { return e.StatusError }

// HeaderTotal is how many results a list holds in all, as a server that says so in a response header gives it (Forgejo's X-Total-Count),
// or 0 when the answer carries none. A generated pager whose service names the header reads it.
func HeaderTotal(resp *http.Response, header string) int {
	total, _ := HeaderCount(resp, header)

	return total
}

// StatusCode returns the status of a status error in err's chain, or 0: the
// status of an answer the operation did not document, and 0 for any other
// error, one from an answer that did not decode included.
func StatusCode(err error) int { return httpc.StatusCode(err) }

// Messages returns what the server said went wrong, each thing as one entry,
// for a status error in err's chain whose body the service could read; nil
// for any other error.
func Messages(err error) []string {
	if se, ok := errors.AsType[*StatusError](err); ok {
		return se.Messages
	}

	return nil
}

// IsNotFound reports whether err is the server answering that what was asked
// for is not there: a 404, or a call refused as ENOENT.
func IsNotFound(err error) bool {
	return StatusCode(err) == http.StatusNotFound || IsRefusedCall(err, "ENOENT")
}

// IsUnauthorized reports whether err is the server refusing the credentials,
// or the lack of them.
func IsUnauthorized(err error) bool { return StatusCode(err) == http.StatusUnauthorized }

// IsForbidden reports whether err is the server refusing what was asked to
// the one who asked.
func IsForbidden(err error) bool { return StatusCode(err) == http.StatusForbidden }

// IsBadRequest reports whether err is the server refusing what was sent as
// malformed or not allowed: a 400 or a 422.
func IsBadRequest(err error) bool {
	code := StatusCode(err)

	return code == http.StatusBadRequest || code == http.StatusUnprocessableEntity
}

// IsConflict reports whether err is the server refusing a change that clashes
// with what it holds: a record that is already there, or one changed since it
// was read.
func IsConflict(err error) bool { return StatusCode(err) == http.StatusConflict }

// IsTooManyRequests reports whether err is the server asking for fewer
// requests, which a retry after a wait may get past.
func IsTooManyRequests(err error) bool { return StatusCode(err) == http.StatusTooManyRequests }

// IsServerError reports whether err is the server failing on its side, any
// 5xx, which what was asked for had no part in.
func IsServerError(err error) bool {
	code := StatusCode(err)

	return code >= http.StatusInternalServerError && code < 600
}

// WasNotFound reports whether a response is a 404.
func WasNotFound(resp *http.Response) bool {
	return resp != nil && resp.StatusCode == http.StatusNotFound
}

// EscapePath escapes the rest of a path for a request: each part between the slashes is escaped and the slashes are kept, where url.PathEscape
// would send them as %2F. It is for a path parameter that takes everything after it, as /files/{path} does.
func EscapePath(rest string) string {
	parts := strings.Split(rest, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}

	return strings.Join(parts, "/")
}

// CSV joins a list parameter comma-separated, for the query parameters the
// document says take one value.
func CSV[T ~string | ~int | ~int64](values []T) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = fmt.Sprint(v)
	}

	return strings.Join(parts, ",")
}

// DeepObject renders an object query parameter the deepObject way, one
// parameter per key as name[key]=value, in key order so a request is the
// same from one call to the next.
func DeepObject[K ~string](name string, value map[K]string) [][2]string {
	out := make([][2]string, 0, len(value))
	for _, k := range slices.Sorted(maps.Keys(value)) {
		out = append(out, [2]string{fmt.Sprintf("%s[%v]", name, k), value[k]})
	}

	return out
}

// JSONObject renders an object query parameter as the JSON string a server
// binds it from.
func JSONObject[T any](value map[string]T) string {
	b, err := json.Marshal(value)
	if err != nil {
		return ""
	}

	return string(b)
}
