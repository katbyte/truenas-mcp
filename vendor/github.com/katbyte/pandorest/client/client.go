// Package client is the base client every SDK pandorest generates sends its
// requests through, after go-azure-sdk's sdk/client: one copy in place of the
// one each repository used to keep. It is built on go-kt's httpc, so a read
// is asked again for a dropped connection or a gateway's answer and a write
// is sent once, an answer is read whole or not at all, and what is sent is
// traced to a logger when one is handed in, with the credentials hidden.
//
// What is common to every service is here. What is one service's own about
// being talked to - what it is called, how it takes a credential, how long it
// may take to answer, what its refusals mean - is a Service, a value the
// repository keeps in a file of its own beside the generated package and
// makes its clients from:
//
//	var service = client.Service{
//		Name:      "Radarr",
//		UserAgent: "radarr-mcp/" + version.Version,
//		Example:   "https://nas:7878",
//		Messages:  arrMessages,
//		Note:      note,
//	}
//
//	c, err := service.New(baseURL, client.APIKey(key), client.WithLog(clog.Log))
//
// A generated method builds RequestOptions (method, path, the status codes the
// operation is documented to answer, its options object), makes a Request,
// marshals the body into it, executes it and unmarshals the Response into its
// model:
//
//	opts := client.RequestOptions{
//		ContentType:         "application/json",
//		ExpectedStatusCodes: []int{http.StatusOK},
//		HTTPMethod:          http.MethodGet,
//		OptionsObject:       options,
//		Path:                "/api/v3/movie",
//	}
//	req, err := c.Client.NewRequest(ctx, opts)
//	resp, err := req.Execute(ctx)
//	err = resp.Unmarshal(&model)
//
// A status the operation does not document is an error (*StatusError), even
// another 2xx: that is how a document that has drifted from its server shows
// up, and the fix belongs in the importer's workarounds. The response is
// returned alongside the error, its body still readable.
package client

import (
	"cmp"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/katbyte/go-kt/httpc"
)

const (
	// DefaultPageSize is the page a Complete method asks for when the
	// options leave the page size unset.
	DefaultPageSize = 500
	// DefaultTimeout is how long a request whose answer is read whole has,
	// for a Service that sets none.
	DefaultTimeout = 120 * time.Second
	// DefaultMaxResponse is the most of an answer a client holds, for a
	// Service that sets none: a library of ten thousand films is a few tens
	// of megabytes, and a server sending more than this is not answering the
	// question asked. An answer that is a file is not held, and has no
	// limit.
	DefaultMaxResponse = 64 << 20

	jsonMedia = "application/json"

	apiKeyHeader = "X-Api-Key" //nolint:gosec // the name of the header a key travels in, and no key
	// defaultAdvice is what a refused redirect tells its reader to do, for
	// a Service that words none of its own
	defaultAdvice = "set the server url to the address the server itself answers on"
)

// Authorizer adds credentials to a request.
type Authorizer interface {
	Authorize(req *http.Request)
}

// AuthorizerFunc is a function as an Authorizer, for a service that takes
// its credential in a way of its own.
type AuthorizerFunc func(req *http.Request)

// Authorize calls the function.
func (f AuthorizerFunc) Authorize(req *http.Request) { f(req) }

// APIKey authenticates with a key in the X-Api-Key header, which is where
// Sonarr, Radarr and Prowlarr read theirs. A trace hides it.
type APIKey string

// Authorize sends the key in the X-Api-Key header.
func (k APIKey) Authorize(req *http.Request) {
	req.Header.Set(apiKeyHeader, string(k))
}

// Bearer authenticates with a bearer token in the Authorization header. An
// empty one sends nothing, for a server run with its login off.
type Bearer string

// Authorize sends the token, when there is one.
func (t Bearer) Authorize(req *http.Request) {
	if t != "" {
		req.Header.Set("Authorization", "Bearer "+string(t))
	}
}

// PBSToken authenticates with a Proxmox Backup Server API token, written as the server shows it: user@realm!name:secret.
type PBSToken string

// Authorize sends the token in the Authorization header, as PBS reads one.
func (t PBSToken) Authorize(req *http.Request) {
	req.Header.Set("Authorization", "PBSAPIToken="+string(t))
}

// PVEToken authenticates with a Proxmox VE API token, written as the server shows it: user@realm!name=secret.
type PVEToken string

// Authorize sends the token in the Authorization header, as Proxmox VE reads one.
func (t PVEToken) Authorize(req *http.Request) {
	req.Header.Set("Authorization", "PVEAPIToken="+string(t))
}

// Service is what is one service's own about being talked to. The zero value
// is a server of no particular kind, which is what New makes a client for.
type Service struct {
	// Name is what the server is called in an error and in a trace:
	// "Radarr". Empty is "the server".
	Name string
	// UserAgent is sent with every request; a server that logs it wants the
	// client's name and its running version. Empty sends Go's own.
	UserAgent string
	// Example is an address of the kind the server answers on, for New to
	// show beside a server url it refuses. A host alone, "nas:7878", is
	// shown as https://nas:7878; a hosted API gives its whole address.
	Example string

	// SendDateAs picks the layout a date goes out in for one query or path parameter, where the server
	// wants something other than the layout its config sends every date in (Dates.Send): "2006-01-02"
	// for a parameter that takes a day, say. Nil, or "", is the usual layout. A generated package asks
	// it with the operation's name and the parameter's name as the document has them.
	SendDateAs func(operation, parameter string) string

	// SecretHeaders are the headers the service takes its credential in,
	// beside Authorization and X-Api-Key: a trace does not show them, and a
	// redirect that leaves the server's host does not carry them.
	SecretHeaders []string
	// SecretNames are names whose values a trace must not show wherever
	// they appear - a query parameter, a form field, a JSON field - beside
	// the ones httpc hides unasked (see httpc.Options).
	SecretNames []string
	// Outcome is where a server that answers 200 to everything says whether
	// the call worked, for a service that does; nil for one whose status
	// says it.
	Outcome *Outcome
	// AnswerIn is the member of a JSON answer a server that wraps every
	// answer puts what it answers in ("data" on Proxmox), which a call
	// then reads straight through; empty reads the answer as it is.
	AnswerIn string
	// BareAnswers reads an answer without AnswerIn's member as it is, for a server that wraps most answers but not all, as Technitium's login
	// answers beside its status. A list read item by item still looks inside the member.
	BareAnswers bool

	// FollowRedirects follows a redirect no operation documents, without
	// the credentials when it leaves the server's host or goes from https
	// down to http. Without it such a redirect is refused: a server that
	// answers where it is asked redirects only when the server url points
	// at something in front of it, and following one turns a POST into a
	// GET that reports success having done nothing. A redirect an operation
	// does document is not this rule's: it is handed back when it is the
	// operation's whole answer, and followed when the operation documents
	// an answer beyond it.
	FollowRedirects bool
	// RedirectAdvice is what a refused redirect tells its reader to do, in
	// the service's own words: which setting holds the address, that it may
	// lack a URL base.
	RedirectAdvice string
	// WebPageAdvice is what to check when a web page answers where the API
	// was expected, a wrong address or a proxy's login page: empty is
	// "check the server url".
	WebPageAdvice string

	// Timeout is how long a request whose answer is read whole has in all,
	// every try included; 0 is DefaultTimeout. A request whose answer is a
	// file has as long as its context gives it.
	Timeout time.Duration
	// HeaderWait is how long the server has to start answering one attempt;
	// 0 is the whole Timeout, since a server may do all of its work before
	// it writes a byte (a search of every indexer, a lookup it makes of
	// another service).
	HeaderWait time.Duration
	// MaxResponse is the most of an answer the client holds, in bytes; 0 is
	// DefaultMaxResponse.
	MaxResponse int64
	// Retry is when a request is sent again; the zero value is httpc's own
	// rule (a read, three times, for a dropped connection or a gateway's
	// answer).
	Retry httpc.Retry

	// Messages reads what the server said went wrong out of the body of an
	// answer with an undocumented status, each thing it said as one entry,
	// or nothing when the body is not one of its error shapes. They become
	// the StatusError's Messages and, joined, its Body, in place of the
	// start of what was sent.
	Messages func(body []byte) []string
	// Note says what is known on this service of a failure: which key to
	// check for a 401, that a 404 which is not JSON is a path the server
	// does not have rather than a thing that is not there.
	Note func(f Failure) string
}

// Failure is an answer with a status its operation does not document, as a
// Service's Note is asked about it.
type Failure struct {
	StatusCode int
	// Body is what the server sent.
	Body []byte
	// Credentialed says whether the request carried a credential: a 401
	// without one means something else than a 401 with.
	Credentialed bool
}

func (s Service) name() string { return cmp.Or(s.Name, "the server") }

func (s Service) timeout() time.Duration { return cmp.Or(s.Timeout, DefaultTimeout) }

func (s Service) maxResponse() int64 { return cmp.Or(s.MaxResponse, DefaultMaxResponse) }

// example is the service's example address as a clause, or nothing.
func (s Service) example() string {
	switch {
	case s.Example == "":
		return ""
	case strings.Contains(s.Example, "://"):
		return ", e.g. " + s.Example
	default:
		return ", e.g. https://" + s.Example
	}
}

// secretHeaders are the headers a credential travels in beside Authorization.
func (s Service) secretHeaders() []string {
	return append([]string{apiKeyHeader}, s.SecretHeaders...)
}

// Logger is what WithLog takes: httpc's, named here so a generated package
// can offer the option under its own name without importing httpc.
type Logger = httpc.Logger

// Retry is what WithRetry takes: httpc's, named here for the same reason.
type Retry = httpc.Retry

// Option is something a client is made with beside its address, its
// credentials and its Service: what the application using the SDK decides,
// not what the service is.
type Option func(c *settings)

type settings struct {
	http      httpc.Options
	cookies   http.CookieJar
	calls     *Calls
	secrets   []string
	misfits   func(where string, places []string)
	plainHTTP bool
}

// ErrPlainHTTP is why New refuses a server url that is plain http, and why a redirect down to one is not followed: errors.Is finds it, so an
// application can add the name of its own switch to the refusal. WithPlainHTTP allows such a server.
var ErrPlainHTTP = errors.New("plain http would send the key or token across the network, where anything on the way can read it: use https")

// WithPlainHTTP lets the client talk to a server over plain http, for one that offers nothing else on a network its user trusts. Without it only
// a server on this machine may be plain http, since nothing on the way can read that.
func WithPlainHTTP() Option {
	return func(c *settings) { c.plainHTTP = true }
}

// thisMachine reports whether a host is this machine: localhost, or an address that never leaves it (127.0.0.1, ::1).
func thisMachine(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// overNetwork reports whether an address is plain http on another machine, which only WithPlainHTTP allows.
func overNetwork(u *url.URL) bool {
	return u.Scheme == "http" && !thisMachine(u.Hostname())
}

// httpsOnly is a redirect rule that refuses a redirect to plain http on another machine and otherwise asks the rule it is given.
func httpsOnly(next func(req *http.Request, via []*http.Request) error) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if overNetwork(req.URL) {
			return fmt.Errorf("redirected to %s: %w", httpc.RedactURL(req.URL.String()), ErrPlainHTTP)
		}

		return next(req, via)
	}
}

// WithLog has the client say what it sends and is sent to a logger, each
// exchange at trace and each request tried again at debug, with what is
// secret in them hidden. A client given none logs nothing.
func WithLog(log httpc.Logger) Option {
	return func(c *settings) { c.http.Log = log }
}

// WithTransport sends the client's requests through a transport of the
// caller's own, underneath the retries and the trace: a test's, or an
// application's with a proxy or certificates of its own.
func WithTransport(base http.RoundTripper) Option {
	return func(c *settings) { c.http.Base = base }
}

// WithTLS sets how the server's certificate is checked, for one that makes its own: httpc.Certificate{Fingerprint: "AB:CD:…"}.TLS() trusts
// only the certificate with that fingerprint, as Proxmox shows it. It is used only when WithTransport gives no transport of the caller's own.
func WithTLS(config *tls.Config) Option {
	return func(c *settings) { c.http.TLS = config }
}

// WithRetry sets what is asked again, how often and how long after, in place
// of the Service's rule: a test's, so a request tried again does not wait.
func WithRetry(retry httpc.Retry) Option {
	return func(c *settings) { c.http.Retry = retry }
}

// WithCookies keeps the cookies the server sets and sends them back, for a
// server that also takes a session it gives on login.
func WithCookies(jar http.CookieJar) Option {
	return func(c *settings) { c.cookies = jar }
}

// Client sends requests to one server.
type Client struct {
	// BaseURL is the server address without a trailing slash.
	BaseURL string
	// HTTPClient is what requests are sent through. It can be replaced, as
	// a generated test does with its canned server's own: the Service's
	// redirect rule, its time limit and its size limit still apply to one
	// that sets none of its own, but the retries and the trace are the
	// transport's and go with it. A caller who wants to see or shape the
	// traffic passes WithTransport instead, and keeps both.
	HTTPClient *http.Client
	Authorizer Authorizer

	service Service
	// calls records what is sent, when the application asks; secrets are
	// the values no error may repeat
	calls   *Calls
	secrets []string
	// retries is how HTTPClient was made, kept so an answer read whole is
	// asked again for the same failures a request is
	retries *httpc.Client
	// retry is the rule retries was made with, for a read refused in the body, which httpc never sees
	retry httpc.Retry
	// redirects is the service's redirect rule, for an HTTPClient put in
	// its place that has none, and follow the rule for an operation that
	// documents a redirect on the way to its answer
	redirects func(req *http.Request, via []*http.Request) error
	follow    func(req *http.Request, via []*http.Request) error
	// misfits hears of the values an answer had of the wrong kind, which were left out rather than failing it; nil fails it
	misfits func(where string, places []string)
}

// New returns a client for a server of no particular kind at baseURL (see
// Service.New).
func New(baseURL string, authorizer Authorizer, opts ...Option) (*Client, error) {
	return Service{}.New(baseURL, authorizer, opts...)
}

// New returns a client for the service at baseURL: scheme and host, and a
// path when the server is set up under one, such as https://nas:7878/radarr.
// A plain http address is refused with ErrPlainHTTP unless it is this
// machine's or WithPlainHTTP is given.
func (s Service) New(baseURL string, authorizer Authorizer, opts ...Option) (*Client, error) {
	if baseURL == "" {
		return nil, errors.New("a server url is required")
	}
	if authorizer == nil {
		return nil, errors.New("an authorizer is required")
	}

	// a url that cannot be read is not repeated: what is in it is unknown, a password included
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("the server url cannot be read as one: it must be the address %s answers on%s", s.name(), s.example())
	}
	if u.User != nil {
		return nil, errors.New("the server url must not contain credentials: they are passed separately, not as a user and password in the address")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("server url %q must be the address %s answers on, with its scheme and host%s", httpc.RedactURL(baseURL), s.name(), s.example())
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("server url %q must not carry a query or a fragment", httpc.RedactURL(baseURL))
	}

	cfg := settings{http: httpc.Options{Name: s.Name, Retry: s.Retry, HeaderWait: cmp.Or(s.HeaderWait, s.timeout()), SecretHeaders: s.secretHeaders(), SecretNames: s.SecretNames}}
	for _, opt := range opts {
		opt(&cfg)
	}

	if overNetwork(u) && !cfg.plainHTTP {
		return nil, fmt.Errorf("server url %q: %w", httpc.RedactURL(baseURL), ErrPlainHTTP)
	}

	retries := httpc.New(cfg.http)
	retries.Timeout = s.timeout()
	retries.Jar = cfg.cookies
	follow := httpc.KeepCredentialsOnHost(s.secretHeaders()...)
	if !cfg.plainHTTP {
		follow = httpsOnly(follow)
	}

	retries.CheckRedirect = httpc.RefuseRedirects(cmp.Or(s.RedirectAdvice, defaultAdvice))
	if s.FollowRedirects {
		retries.CheckRedirect = follow
	}

	secrets := cfg.secrets
	if holder, ok := authorizer.(secretHolder); ok {
		secrets = append(secrets, holder.Secrets()...)
	}

	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), HTTPClient: retries.Client, Authorizer: authorizer, service: s, calls: cfg.calls, misfits: cfg.misfits, secrets: secrets, retries: retries, retry: cfg.http.Retry, redirects: retries.CheckRedirect, follow: follow}, nil
}

// AnswersIn is the service reading every answer from inside the member named, as AnswerIn says; a generated New calls it for a service
// whose config sets AnswerIn.
func (s Service) AnswersIn(member string) Service {
	s.AnswerIn = member

	return s
}

// As is a client like c that sends another credential, sharing c's connections, settings and record of calls: for a program that acts as
// another account for some calls. Secrets are what no error may repeat, beside what the authorizer holds.
func (c *Client) As(authorizer Authorizer, secrets ...string) *Client {
	other := *c
	other.Authorizer = authorizer
	other.secrets = append(slices.Clip(c.secrets), secrets...)
	if holder, ok := authorizer.(secretHolder); ok {
		other.secrets = append(other.secrets, holder.Secrets()...)
	}

	return &other
}

// Call is one request a client sent: its method, the path it went to, and
// the Go name of the operation it was for when a generated method sent it,
// empty for one written by hand.
type Call struct {
	Method, Path string
	Operation    string
}

// Calls records every request a client sends, for a live suite to ask at
// its end which operations it never reached (sweep.NeverCalled). Safe to
// share between clients and goroutines.
type Calls struct {
	mu   sync.Mutex
	seen []Call
}

// Seen is every call so far, in order.
func (c *Calls) Seen() []Call {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.seen)
}

func (c *Calls) record(method, path, operation string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, Call{Method: method, Path: path, Operation: operation})
}

// WithCalls has the client record every request it sends in calls, whether
// or not the server answers it.
func WithCalls(calls *Calls) Option {
	return func(c *settings) { c.calls = calls }
}

// WithMisfits has an answer with a value of the wrong kind in it (a record where the model has text) read without that value
// rather than failing, and tells report where ("GET /api/panels") and which places were left out, to log. Without it such an
// answer is an error, which a sweep wants so the model gets fixed.
func WithMisfits(report func(where string, places []string)) Option {
	return func(c *settings) { c.misfits = report }
}

// WithSecrets names values the client must not repeat: a second token, a
// password sent in a body. The credential the authorizer holds is one
// already. Wherever one of them would appear in an error, a status error's
// body or message included, it reads *** instead. A value shorter than six
// characters is left as it is, since hiding it would hide pieces of
// ordinary words.
func WithSecrets(values ...string) Option {
	return func(c *settings) { c.secrets = append(c.secrets, values...) }
}

// secretHolder is an authorizer that can say what it holds, so the client
// keeps it out of errors.
type secretHolder interface{ Secrets() []string }

// Secrets is the key.
func (k APIKey) Secrets() []string { return nonEmpty(string(k)) }

// Secrets is the token.
func (t Bearer) Secrets() []string { return nonEmpty(string(t)) }

// Secrets is the token, and the secret in it.
func (t PBSToken) Secrets() []string { return tokenSecrets(string(t), ":") }

// Secrets is the token, and the secret in it.
func (t PVEToken) Secrets() []string { return tokenSecrets(string(t), "=") }

// tokenSecrets is a Proxmox token and the secret after its last separator, each kept out of errors on its own.
func tokenSecrets(token, separator string) []string {
	out := nonEmpty(token)
	if at := strings.LastIndex(token, separator); at >= 0 {
		out = append(out, nonEmpty(token[at+1:])...)
	}

	return out
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}

	return []string{s}
}

// minSecret is how long a value must be to be hidden: a shorter one would hide pieces of ordinary words.
const minSecret = 6

// redact replaces every secret in s with ***.
func (c *Client) redact(s string) string {
	if c == nil {
		return s
	}
	for _, secret := range c.secrets {
		if len(secret) >= minSecret {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}

	return s
}

// redactErr is err with every secret in its text replaced, still unwrapping
// to err; err itself when its text carries none.
func (c *Client) redactErr(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	if redacted := c.redact(text); redacted != text {
		return &redactedError{text: redacted, err: err}
	}

	return err
}

type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

// Outcome is where a service that answers 200 to everything says whether a
// call worked: Field is the JSON field at the top of the answer that holds
// it, Failures the values that mean it did not, each with what a reader
// should know of it, and Message the field that carries the server's own
// words, if any. A call whose answer carries one of the values returns an
// *OutcomeError under its documented status, with the answer still decoded.
type Outcome struct {
	Field    string
	Failures map[string]string
	Message  string

	// Details are other fields of a refusal worth keeping, such as its cause or which server of a cluster answered.
	Details []string
	// Describe words a refused call's error the service's own way, from the refusal's parts, for one whose users already know its words;
	// nil keeps pandorest's.
	Describe func(e *OutcomeError) string
	// Again says a refused read is worth asking again, as one refused while the server is busy changing what it reads; the read is sent again
	// with the service's Retry tries and waits. A write is never sent again.
	Again func(e *OutcomeError) bool
}

// OutcomeError is a call the server refused in the body of a 200: the
// outcome value it answered, what the service says of it, and the server's
// own message when the service names a field for one.
type OutcomeError struct {
	Method, Path string
	Value        string
	Meaning      string
	Message      string

	// Details are the fields the service names in its Outcome's Details that the refusal has, by name.
	Details map[string]string

	describe func(e *OutcomeError) string
}

func (e *OutcomeError) Error() string {
	if e.describe != nil {
		return e.describe(e)
	}

	msg := fmt.Sprintf("%s %s: the server answered %s %q", e.Method, e.Path, e.Value, e.Meaning)
	if e.Message != "" {
		msg += ": " + e.Message
	}

	// each detail once, and none that only says the message again
	var details []string
	for _, name := range slices.Sorted(maps.Keys(e.Details)) {
		if said := e.Details[name]; said != "" && said != e.Message {
			details = append(details, name+": "+said)
		}
	}
	if len(details) > 0 {
		msg += " (" + strings.Join(details, ", ") + ")"
	}

	return msg
}

// OutcomeValue is the outcome value a call was refused with, or "" for any
// other error, so a caller can branch on the values a service declares.
func OutcomeValue(err error) string {
	if oe, ok := errors.AsType[*OutcomeError](err); ok {
		return oe.Value
	}

	return ""
}

// outcomeError reads the outcome of a JSON answer, when the service declares
// one, and is nil when the call worked or the answer carries no outcome.
func (r *Request) outcomeError(body []byte) error {
	o := r.client.service.Outcome
	if o == nil || o.Field == "" {
		return nil
	}
	top := topLevel(body)
	value, ok := textAt(top, o.Field)
	if !ok {
		return nil
	}
	meaning, failed := o.Failures[value]
	if !failed {
		return nil
	}
	e := &OutcomeError{Method: r.Method, Path: r.URL.Path, Value: value, Meaning: meaning, describe: o.Describe}
	if msg, ok := textAt(top, o.Message); ok {
		e.Message = r.client.redact(msg)
	}
	for _, name := range o.Details {
		if said, ok := textAt(top, name); ok {
			if e.Details == nil {
				e.Details = map[string]string{}
			}
			e.Details[name] = r.client.redact(said)
		}
	}

	return e
}

// topLevel is the fields at the top of a JSON object, or none for anything else.
func topLevel(body []byte) map[string]json.RawMessage {
	var top map[string]json.RawMessage
	_ = json.Unmarshal(body, &top)

	return top
}

// textAt is the string a top-level field holds, when it holds one.
func textAt(top map[string]json.RawMessage, field string) (string, bool) {
	raw, ok := top[field]
	if !ok || field == "" {
		return "", false
	}
	var text string
	ok = json.Unmarshal(raw, &text) == nil

	return text, ok
}

// ErrCommandFailed and ErrCommandRunning are what a generated WaitForCommand
// wraps its two refusals in, for errors.Is: the server said the command
// failed, or it was still running when the wait ran out, which a caller may
// treat as an answer rather than a failure.
var (
	ErrCommandFailed  = errors.New("the command failed")
	ErrCommandRunning = errors.New("the command is still running")
)

// CommandAs reads the body a command was queued with back as that command's own type, given the name the server says the command
// has and the one the type is for; a command of another name is an error. What the server adds to the body beyond the type is passed
// over. A generated As<Name>Command method calls it.
func CommandAs[T any](name, want string, body any) (T, error) {
	var v T
	if name != want {
		return v, fmt.Errorf("the command is %q, not %q", name, want)
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return v, err
	}

	return Decode[T](raw)
}
