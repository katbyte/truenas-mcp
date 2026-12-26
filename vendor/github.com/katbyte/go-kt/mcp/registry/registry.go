// Package registry decides which of an MCP server's tools a session gets, what each tells a client about itself, and what stands around every call.
//
// Each tool is added with a kind: read, write, or delete for what cannot be put back. A read-only session gets the read tools; the delete tools wait
// for the operator to ask; toolsets, an allow list and a deny list narrow the rest. Around every call: a panic becomes an error, empty lists go out
// as [], a line is written for each write with its credentials blanked, and a failure's words and, when asked, an answer's are cleaned of what should
// not reach a model. Once a client has asked nothing for a while, memory no longer needed goes back to the operating system. The tools themselves
// are the application's (Config).
package registry

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sirupsen/logrus"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/httpc"
	"github.com/katbyte/go-kt/internal/addresses"
	"github.com/katbyte/go-kt/outside"
)

// Kind is what a tool does to the server it works on.
type Kind int

const (
	// Read never changes what the server holds.
	Read Kind = iota
	// Write changes it, and is left out of a read-only session.
	Write
	// Delete removes what cannot be put back, and is registered only when the operator asks for the delete tools.
	Delete
)

func (k Kind) String() string {
	return [...]string{"read", "write", "delete"}[k]
}

// Core is the toolset every other assumes, enough to find things and open them; it is added to whatever a session asks for.
const Core = "core"

// All is the toolset name that asks for every tool.
const All = "all"

// Essential is the name an allow list asks for the application's preset by.
const Essential = "essential"

// Hints are what a tool tells a client about itself beyond its kind, as MCP annotations. The zero value warns: a write tool with no hints is marked
// destructive.
type Hints struct {
	// Additive is a write tool that only ever adds, a new library or playlist, and never changes or removes what was there.
	Additive bool
	// Idempotent is a write tool that changes nothing more when called again with the same arguments.
	Idempotent bool
	// SendsOut is a tool that itself sends something to a person or a service beyond the server: an email, a notification. Making the server fetch
	// from its own providers does not count. MCP calls this "open world".
	SendsOut bool
	// Installs is a tool that has the server bring something in from outside and run it, an app or a plug-in. MCP marks it "open world" too.
	Installs bool
	// WritesHere is a read tool that writes a file on the machine it runs on: still a read tool, kept in a read-only session, but not one that claims
	// to change nothing.
	WritesHere bool
	// Risk is what a person is told is at stake when asked whether to run the tool (Selection.Ask), one short sentence in place of the registry's
	// own: "It cannot be undone." for a delete that cannot be, "What it holds stays, and it can be added again." for one that can. It is shown
	// on the question's first line, after the tool's name, where a client that cuts a question short still shows it.
	Risk string
}

// AskedCall is one call of a tool as the person is about to be asked about it, for the tool's BeforeAsk to change.
type AskedCall struct {
	// Arguments are what the call sent, already checked against what the tool takes.
	Arguments json.RawMessage
	// Preview is a call that only shows what it would do, by the arguments the server named (Config.DryRun, Config.Confirm): it is not asked about.
	Preview bool
	// Risk is what the person is told is at stake: the tool's own (Hints.Risk), or the registry's words for its kind.
	Risk string
}

// Config is the application's side of a registry.
type Config struct {
	// Toolsets are the curated groups by name, each tool in one of them. The one named Core is added to whatever else is asked for.
	Toolsets map[string][]string
	// Essential is the preset an allow list names as "essential".
	Essential []string
	// Hints are the tools' hints by name.
	Hints map[string]Hints
	// LogError is where a handler's panic and its stack go; nil is the shared log, on stderr, since stdout carries the protocol over stdio.
	LogError func(format string, args ...any)
	// LogWrite is where one line goes for every call of a write or a delete tool: the tool, what it was sent with credentials blanked, and how it
	// ended. nil is the shared log at info, which a tool does not show at its default level: the line is there for whoever sets the log to info.
	LogWrite func(format string, args ...any)
	// SecretArguments are argument names, at any depth, whose values the write line blanks whole, whatever their type: a file's text, a command and
	// its flags, an address whose path is the secret. Blanked unasked are arguments named as a credential (httpc.SecretName), everything under a
	// free-form object such as a settings map, and in any address the sign-in, the query values and the fragment.
	SecretArguments []string
	// ShownArguments are, by tool, the argument names at any depth that hold no credential and are written as sent: a free-form one, such as a
	// server's own settings checked against a list, or one only named like a credential, such as a token's name or a secret file's path. On the
	// write line they are shown only for a call the tool answered: one it refused or failed was never held to what the tool takes, so it is blanked
	// like any other. A credential-named field under a free-form one is still blanked, unless it is named here too. The person is shown such an
	// argument before the tool runs, so a tool that can tell a secret put in one by mistake refuses the call in BeforeAsk.
	ShownArguments map[string][]string
	// DryRun and Confirm name the arguments, "dry_run" and "confirm" say, by which a call only shows what it would do: one given DryRun as true, or
	// one of a tool that takes Confirm and was not given it as true. Such a call changes nothing, so it is not put to the person (Selection.Ask),
	// and Confirm is left out of what they are shown. Empty is no such argument: every call of a tool that asks is asked about.
	DryRun  string
	Confirm string
	// BeforeAsk is, by tool, a say over one call before the person is asked about it (Selection.Ask): it is handed the call as the registry reads
	// it and gives it back as it should be read. Preview set runs the call unasked, and cleared has it asked about, for a tool that takes Confirm
	// on some calls only. Risk is what is at stake in this very call. An error refuses the call before anyone is asked, for one the tool would
	// only refuse after a yes. It may read what it works on to know, under the call's context, and is called twice for a call that is asked
	// about: as the question goes out and as the reply comes back. A name that is no tool is refused by Register; one added to the map before
	// then is as good as one there from the start.
	BeforeAsk map[string]func(context.Context, AskedCall) (AskedCall, error)
	// CleanAnswers, when above 0, has every piece of text in every answer and refusal cleaned as text from outside is (outside.Text) and cut to this
	// many characters, once, here, rather than by each tool. It stays off until a server has named what to leave as it is.
	CleanAnswers int
	// LeaveAsIs are the answer fields, by JSON name, that a later call hands back: a path, a release's id. They must go back as they came, so they
	// and everything under them are left uncleaned (LeaveAsIsUnused finds a stale name).
	LeaveAsIs []string
	// BlankAddresses are the answer fields, by JSON name, that carry a server's own words for what went wrong: a failed test's failures, a health
	// check's message, a log's lines. A server quotes an address there with its stored key on it, so addresses under these names lose their sign-in,
	// query values and fragment (outside.BlankAddresses). Other answers are left alone: a link a caller follows needs its query. BlankAddressesUnused
	// finds a stale name.
	BlankAddresses []string
	// FreeMemoryAfter is how long a client has asked nothing before the server hands the memory it no longer needs back to the operating system:
	// after a large answer Go otherwise keeps it for minutes. 0 is DefaultFreeMemoryAfter; less than 0 never hands it back early. On a Mac, ps and
	// Activity Monitor go on counting what was handed back until the system wants it, so measure the gain on Linux.
	FreeMemoryAfter time.Duration
	// SchemasOnFirstCall lists each tool by the text of its schemas and builds what checks its arguments and answers only when the tool is first
	// called: a server holds a fraction of the memory until then, and a client sees no difference. The server must be made with
	// server.FixedTools as its Capabilities, or each first call tells every client the tool list changed; Register refuses one that is not. A schema
	// with a fault that only building finds then fails that first call and not the start, so a server's test calls CheckSchemas.
	SchemasOnFirstCall bool
}

// Selection is what one session asks for.
type Selection struct {
	// EnableWrite lets in the tools that change something. Without it a session only reads.
	EnableWrite bool
	// EnableDelete lets the delete tools in as well. A delete is a change, so it is refused without EnableWrite.
	EnableDelete bool
	// Toolsets are the sets asked for, each entry a name or several joined by commas: a curated set, All, or a resource family ("library" for
	// library_*). None is every tool.
	Toolsets []string
	// Allow asks for tools by name: exact, a pattern with one "*" at either end, or Essential. With Toolsets it adds to them; alone it is only these,
	// with no Core. It lets nothing past EnableWrite or EnableDelete.
	Allow []string
	// Deny takes tools out, named the same way, from whatever was asked for.
	Deny []string
	// Ask has each call of a write or delete tool wait for the person at the client to say yes to it first. It lets in no tool: EnableWrite and
	// EnableDelete still say which are there, and Ask without EnableWrite is refused, as there would be nothing to ask about. A client that cannot ask
	// its user is refused the call, and so over HTTP is one on a protocol older than 2026-07-28: the server keeps no session there to ask it
	// through. A read tool is never asked about.
	Ask bool
}

// Info describes a tool a selection would register.
type Info struct {
	Name string
	// Kind is read, write or delete
	Kind string
	// Toolset is the curated set the tool belongs to
	Toolset     string
	Description string
	// Asks is a tool each call of which waits for the person at the client to say yes (Selection.Ask)
	Asks bool
}

type pending struct {
	name        string
	kind        Kind
	description string
	// arguments are the tool's argument names, in declared order
	arguments []string
	// loose are the free-form argument names at any depth, and shown the names the server says hold no credential (Config.ShownArguments);
	// looseInput is a tool whose whole input is free-form
	loose      map[string]bool
	shown      map[string]bool
	looseInput bool
	register   func(*mcp.Server)
	// listed is the tool as a listing shows it, its schemas as text, and answer the description of its answer alone, nil for a tool with none
	listed func() (*mcp.Tool, error)
	answer func() (any, error)
}

// Registry collects an application's tools before any is registered, so a selection is checked against all of them: a pattern that names no tool is
// refused rather than quietly hiding one.
type Registry struct {
	cfg     Config
	pending []pending
	// leave is LeaveAsIs and quoted BlankAddresses, as sets
	leave  map[string]bool
	quoted map[string]bool
	// answers are the JSON names any tool answers under, however deep
	answers map[string]bool
	// quiet hands memory back once a client has asked nothing for a while
	quiet *quiet
	// debug takes the debug lines in place of the shared log, for a test to read them
	debug func(format string, args ...any)
}

// New makes an empty registry.
func New(cfg Config) *Registry {
	r := &Registry{cfg: cfg, leave: map[string]bool{}, quoted: map[string]bool{}, answers: map[string]bool{}, quiet: newQuiet(cfg.FreeMemoryAfter)}
	for _, name := range cfg.LeaveAsIs {
		r.leave[name] = true
	}
	for _, name := range cfg.BlankAddresses {
		r.quoted[name] = true
	}

	return r
}

// Add queues a typed tool with its annotations set from its kind and hints, and wraps it: a panic becomes a tool error, an empty list or map goes out
// as [] or {} rather than null, and the answer is cleaned as the Config asks. A tool whose input is any takes no arguments and now says so in its
// schema, where the SDK's would accept anything. The SDK is not told what the tool answers, or it checks every answer against that, which took more
// memory and time than the answer: the answer is made from the very type the description is, and a server's tests check it (acctest).
func Add[In, Out any](r *Registry, kind Kind, t *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	hints := r.cfg.Hints[t.Name]
	openWorld := hints.SendsOut || hints.Installs
	switch kind {
	case Read:
		t.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: !hints.WritesHere, DestructiveHint: new(false), OpenWorldHint: new(openWorld)}
	case Write:
		t.Annotations = &mcp.ToolAnnotations{DestructiveHint: new(!hints.Additive), IdempotentHint: hints.Idempotent, OpenWorldHint: new(openWorld)}
	case Delete:
		t.Annotations = &mcp.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(openWorld)}
	}

	if reflect.TypeFor[In]() == reflect.TypeFor[any]() && t.InputSchema == nil {
		t.InputSchema = map[string]any{"type": "object", "additionalProperties": false}
	}

	wrapped := func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := recovered(ctx, r, t.Name, h, req, in)
		if err != nil {
			return res, out, r.cleanFailure(err)
		}

		answer := reflect.ValueOf(&out).Elem()
		emptyNils(answer)
		r.cleanAnswer(t.Name, res, answer)

		return res, out, nil
	}

	// what the SDK is given: the tool less its answer's description, which each listing has put back (calls), and the answer as a plain value
	unchecked := *t
	unchecked.OutputSchema = nil
	plain := func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		// a call sent only to have its arguments checked ends here: the SDK has checked them by now, and the tool is not to run
		if taken, checking := ctx.Value(argumentsOnly{}).(*bool); checking {
			*taken = true

			return &mcp.CallToolResult{}, nil, nil
		}

		res, out, err := wrapped(ctx, req, in)

		return res, answerOf(out), err
	}
	answer := func() (any, error) { return schemaText[Out](t.OutputSchema) }

	shown := map[string]bool{}
	for _, name := range r.cfg.ShownArguments[t.Name] {
		shown[name] = true
	}

	answerNames(reflect.TypeFor[Out](), r.answers, map[reflect.Type]bool{})
	r.pending = append(r.pending, pending{
		name:        t.Name,
		kind:        kind,
		description: t.Description,
		arguments:   argumentNames(reflect.TypeFor[In]()),
		loose:       looseNames(reflect.TypeFor[In](), map[string]bool{}, map[reflect.Type]bool{}),
		shown:       shown,
		looseInput:  freeForm(reflect.TypeFor[In]()),
		register:    func(server *mcp.Server) { mcp.AddTool(server, &unchecked, plain) },
		listed: func() (*mcp.Tool, error) {
			in, err := schemaText[In](t.InputSchema)
			if err != nil {
				return nil, fmt.Errorf("the input schema of %s: %w", t.Name, err)
			}
			out, err := answer()
			if err != nil {
				return nil, fmt.Errorf("the output schema of %s: %w", t.Name, err)
			}

			listed := *t
			listed.InputSchema, listed.OutputSchema = in, out

			return &listed, nil
		},
		answer: answer,
	})
}

// argumentsOnly marks, in a call's context, one sent down only to have the SDK check its arguments: the tool sets what it holds and does not run.
type argumentsOnly struct{}

// answerOf is an answer as the SDK sends it: a nil pointer as the empty value it points to, as the SDK did for a typed answer, and not null.
func answerOf[Out any](out Out) any {
	v := reflect.ValueOf(&out).Elem()
	if v.Kind() == reflect.Pointer && v.IsNil() {
		empty := reflect.New(v.Type().Elem())
		emptyNils(empty)

		return empty.Interface()
	}

	return out
}

// answerFault is what is wrong with the description of a tool's answer, nil when nothing is: the SDK found it when it was given the description,
// and is not now.
func answerFault(name string, answer any) error {
	if answer == nil {
		return nil
	}

	text, err := json.Marshal(answer)
	if err != nil {
		return fmt.Errorf("the output schema of %s: %w", name, err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(text, &schema); err != nil {
		return fmt.Errorf("the output schema of %s: %w", name, err)
	}
	if _, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true}); err != nil {
		return fmt.Errorf("the output schema of %s: %w", name, err)
	}

	return nil
}

// schemaText is the schema the SDK would work out for a type, as text: the given one when the application set its own, and none for an untyped value.
func schemaText[T any](given any) (any, error) {
	t := reflect.TypeFor[T]()
	if given != nil || t == reflect.TypeFor[any]() {
		return given, nil
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	schema, err := jsonschema.ForType(t, &jsonschema.ForOptions{})
	if err != nil {
		return nil, err
	}
	text, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}

	return json.RawMessage(text), nil
}

// freeForm reports whether a type carries names of someone else's choosing: a map, an untyped value, or a list of either.
func freeForm(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}

	return t.Kind() == reflect.Map || t.Kind() == reflect.Interface
}

// looseNames adds to names the JSON names of an input's free-form fields, however deep; seen stops a type that holds itself from looping.
func looseNames(t reflect.Type, names map[string]bool, seen map[reflect.Type]bool) map[string]bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return names
	}
	seen[t] = true

	for f := range t.Fields() {
		name := jsonName(f)
		switch {
		case name == "-", !f.IsExported() && !f.Anonymous:
		case freeForm(f.Type):
			names[name] = true
		default:
			looseNames(f.Type, names, seen)
		}
	}

	return names
}

// jsonName is the name a field is answered under: its tag's, its own when untagged, "" for an untagged embedded struct, "-" for one kept out.
func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" && !f.Anonymous {
		return f.Name
	}

	return name
}

// answerNames adds to names the JSON names a type answers under, however deep; seen stops a type that holds itself from looping.
func answerNames(t reflect.Type, names map[string]bool, seen map[reflect.Type]bool) {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		answerNames(t.Elem(), names, seen)
	case reflect.Struct:
		if seen[t] {
			return
		}
		seen[t] = true
		for f := range t.Fields() {
			name := jsonName(f)
			if name == "-" || !f.IsExported() && !f.Anonymous {
				continue
			}
			if name != "" {
				names[name] = true
			}
			answerNames(f.Type, names, seen)
		}
	default:
	}
}

// LeaveAsIsUnused is the names in Config.LeaveAsIs that no tool answers a field under, for a server's test to hold to none: a name left behind by a
// rename protects nothing. Only fields count; a name used as a map key is reported too.
func (r *Registry) LeaveAsIsUnused() []string { return r.unused(r.cfg.LeaveAsIs) }

// BlankAddressesUnused is the same check for Config.BlankAddresses.
func (r *Registry) BlankAddressesUnused() []string { return r.unused(r.cfg.BlankAddresses) }

// unused is the names among these that no tool answers a field under.
func (r *Registry) unused(names []string) []string {
	var unused []string
	for _, name := range names {
		if !r.answers[name] {
			unused = append(unused, name)
		}
	}

	return unused
}

// cleanAnswer cleans a tool's answer in place as the Config asks: every piece of text (CleanAnswers), and the addresses under the named fields
// (BlankAddresses).
func (r *Registry) cleanAnswer(name string, res *mcp.CallToolResult, answer reflect.Value) {
	if r.cfg.CleanAnswers <= 0 && len(r.quoted) == 0 {
		return
	}

	// only while someone is looking is what cleaning changed counted, to say which tool's answers arrive with what should not reach a model
	text, debugf := r.cleaned, r.debugf()
	var cut, changed int
	if debugf != nil {
		text = func(s string) string {
			out := r.cleaned(s)
			switch {
			case out == s:
			case strings.HasSuffix(out, "…") && utf8.RuneCountInString(out) == r.cfg.CleanAnswers:
				cut++
			default:
				changed++
			}

			return out
		}
	}

	if res != nil {
		for _, c := range res.Content {
			if content, ok := c.(*mcp.TextContent); ok {
				content.Text = text(content.Text)
			}
		}
	}
	r.clean(answer, text)

	if cut+changed > 0 {
		debugf("%s answer, by piece of text: %d cut short, %d cleaned of what does not show", name, cut, changed)
	}
}

// debugf is where a line for someone looking into the server goes, or nil when no one is: the shared log once it shows debug lines.
func (r *Registry) debugf() func(format string, args ...any) {
	switch {
	case r.debug != nil:
		return r.debug
	case clog.Log.IsLevelEnabled(logrus.DebugLevel):
		return clog.Log.Debugf
	}

	return nil
}

// cleaned is a piece of text cleaned when CleanAnswers asks, else as it was.
func (r *Registry) cleaned(text string) string {
	if r.cfg.CleanAnswers <= 0 {
		return text
	}

	return outside.Text(text, r.cfg.CleanAnswers)
}

// unquoted is a server's own words cleaned and then with their addresses blanked; cleaned first, so a hidden character cannot keep an address from
// being seen as one.
func (r *Registry) unquoted(text string) string { return outside.BlankAddresses(r.cleaned(text)) }

// clean applies text to every piece of text a value holds, however deep, skipping what is under a LeaveAsIs name and switching to unquoted under a
// BlankAddresses name. Raw JSON a tool passes on is bytes and is left.
func (r *Registry) clean(v reflect.Value, text func(string) string) {
	switch v.Kind() {
	case reflect.String:
		if s := text(v.String()); v.CanSet() && s != v.String() {
			v.SetString(s)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			r.clean(v.Elem(), text)
		}
	case reflect.Interface:
		if !v.CanSet() {
			return
		}
		if cleaned, changed := r.cleanHeld(v, text); changed {
			v.Set(cleaned)
		}
	case reflect.Struct:
		for _, f := range fieldsOf(v.Type()) {
			if !r.leave[f.name] {
				r.clean(v.Field(f.index), r.under(f.name, text))
			}
		}
	case reflect.Slice, reflect.Array:
		if holdsText(v.Type().Elem()) {
			for i := range v.Len() {
				r.clean(v.Index(i), text)
			}
		}
	case reflect.Map:
		r.cleanMap(v, text)
	default:
		// a number, a flag: nothing to clean
	}
}

// field is a struct field an answer is under: where it is in the struct and the name it is answered under.
type field struct {
	index int
	name  string
}

// answered is fieldsOf's work by type, done once for each: reading a type's fields afresh for every value in an answer made garbage of each.
var answered sync.Map

// fieldsOf is the fields of a struct type that are answered, exported or embedded and not kept out, with their names.
func fieldsOf(t reflect.Type) []field {
	if known, ok := answered.Load(t); ok {
		if fields, isFields := known.([]field); isFields {
			return fields
		}
	}

	var out []field
	for i := range t.NumField() {
		f := t.Field(i)
		if name := jsonName(f); name != "-" && (f.IsExported() || f.Anonymous) {
			out = append(out, field{index: i, name: name})
		}
	}
	answered.Store(t, out)

	return out
}

// under is what to do to the text under a name: unquoted for a BlankAddresses name, otherwise whatever was being done above.
func (r *Registry) under(name string, text func(string) string) func(string) string {
	if r.quoted[name] {
		return r.unquoted
	}

	return text
}

// holdsText reports whether a list of these could hold text, so a list of bytes or numbers is not walked for nothing.
func holdsText(elem reflect.Type) bool {
	switch elem.Kind() {
	case reflect.String, reflect.Pointer, reflect.Interface, reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
		return true
	default:
		return false
	}
}

// cleanMap cleans a map's values, and its keys when they are text (a count by title has the title for a key). A key named in LeaveAsIs or
// BlankAddresses counts as a field name. Keys are taken in order so two that clean to one key keep the same one each run.
func (r *Registry) cleanMap(v reflect.Value, text func(string) string) {
	if v.IsNil() {
		return
	}

	named, deep := v.Type().Key().Kind() == reflect.String, holdsText(v.Type().Elem())
	if !named && !deep {
		return
	}

	// each entry is read into these two in turn, rather than copied out afresh
	key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
	var renamed []string
	for entry := v.MapRange(); entry.Next(); {
		key.SetIterKey(entry)
		if named && r.leave[key.String()] {
			continue
		}

		if deep {
			below := text
			if named {
				below = r.under(key.String(), text)
			}

			value.SetIterValue(entry)
			if cleaned, changed := r.cleanHeld(value, below); changed {
				v.SetMapIndex(key, cleaned)
			}
		}

		if named && r.cleaned(key.String()) != key.String() {
			renamed = append(renamed, key.String())
		}
	}

	// keys are renamed once the walk is done, and in order, so two that clean to one key keep the same one each run
	slices.Sort(renamed)
	for _, name := range renamed {
		from, to := reflect.ValueOf(name).Convert(key.Type()), reflect.ValueOf(r.cleaned(name)).Convert(key.Type())
		if !v.MapIndex(to).IsValid() {
			v.SetMapIndex(to, v.MapIndex(from))
			v.SetMapIndex(from, reflect.Value{})
		}
	}
}

// cleanHeld cleans a value that cannot be changed where it is, a map's or an interface's, and gives back what to put in its place, or false when
// nothing needs putting back: what is reached through a map, a pointer or a list is cleaned where it is, and text that comes out the same stays.
func (r *Registry) cleanHeld(v reflect.Value, text func(string) string) (reflect.Value, bool) {
	held := v
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return v, false
		}
		held = v.Elem()
	}

	switch held.Kind() {
	case reflect.Map, reflect.Pointer, reflect.Slice:
		r.clean(held, text)

		return v, false
	case reflect.String:
		s := text(held.String())
		if s == held.String() {
			return v, false
		}

		return reflect.ValueOf(s).Convert(held.Type()), true
	case reflect.Struct, reflect.Array:
		cleaned := reflect.New(held.Type()).Elem()
		cleaned.Set(held)
		r.clean(cleaned, text)

		return cleaned, true
	default:
		// a number, a flag: nothing to clean
		return v, false
	}
}

// cleanedError is a tool's error with its words cleaned: an error quotes what the server said, and is read like an answer.
type cleanedError struct {
	err   error
	limit int
}

func (e cleanedError) Error() string { return outside.Text(e.err.Error(), e.limit) }
func (e cleanedError) Unwrap() error { return e.err }

// cleanFailure is a tool's error cleaned when CleanAnswers asks, or the error itself when there is nothing to clean.
func (r *Registry) cleanFailure(err error) error {
	limit := r.cfg.CleanAnswers
	if limit <= 0 || outside.Text(err.Error(), limit) == err.Error() {
		return err
	}

	return cleanedError{err: err, limit: limit}
}

// argumentNames is the JSON names of an input's fields in declared order, an embedded struct's among them; a non-struct input names none.
func argumentNames(t reflect.Type) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}

	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-", !f.IsExported() && !f.Anonymous:
		case f.Anonymous && name == "":
			names = append(names, argumentNames(f.Type)...)
		case name == "":
			names = append(names, f.Name)
		default:
			names = append(names, name)
		}
	}

	return names
}

// recovered calls a handler and turns a panic into a tool error naming the tool, with the stack logged: nothing above recovers one, so one nil
// dereference would otherwise end the session.
func recovered[In, Out any](ctx context.Context, r *Registry, name string, h mcp.ToolHandlerFor[In, Out], req *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, out Out, err error) {
	defer func() {
		if p := recover(); p != nil {
			r.logError("internal error in %s: %v\n%s", name, p, debug.Stack())
			var zero Out
			res, out, err = nil, zero, fmt.Errorf("internal error in %s: %v", name, p)
		}
	}()

	return h(ctx, req, in)
}

func (r *Registry) logError(format string, args ...any) {
	if r.cfg.LogError != nil {
		r.cfg.LogError(format, args...)

		return
	}
	clog.Log.Errorf(format, args...)
}

// emptyNils replaces every nil slice and map in v with an empty one: null reads as "not fetched" to a client, and the SDK refuses a null where the
// schema says object. What a map holds is not walked.
func emptyNils(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			emptyNils(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() { //nolint:modernize // Fields reads each field's description too, which made garbage of every field of every answer
			emptyNils(v.Field(i))
		}
	case reflect.Slice:
		if v.IsNil() {
			if v.CanSet() {
				v.Set(reflect.MakeSlice(v.Type(), 0, 0))
			}

			return
		}

		// a list of text or numbers has nothing in it to fill
		switch v.Type().Elem().Kind() {
		case reflect.Pointer, reflect.Struct, reflect.Slice, reflect.Map:
			for i := range v.Len() {
				emptyNils(v.Index(i))
			}
		default:
		}
	case reflect.Map:
		if v.IsNil() && v.CanSet() {
			v.Set(reflect.MakeMap(v.Type()))
		}
	default:
	}
}

// Register adds the tools the selection permits and returns their names, sorted. A toolset or pattern that reaches no tool is an error, so a typo
// cannot quietly hide one.
func (r *Registry) Register(server *mcp.Server, sel Selection) ([]string, error) {
	keep, ask, err := r.selected(sel)
	if err != nil {
		return nil, err
	}

	var registered []string
	tools := map[string]pending{}
	first := map[string]*firstCall{}
	answers := map[string]any{}
	for _, p := range r.pending {
		if !keep[p.name] {
			continue
		}

		if r.cfg.SchemasOnFirstCall {
			listed, err := p.listed()
			if err != nil {
				return nil, err
			}
			// what stands in until the first call, which swaps the whole tool in before the call reaches it (calls)
			server.AddTool(listed, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return nil, fmt.Errorf("%s was called before it was made ready", p.name)
			})
			first[p.name] = new(firstCall)
			answers[p.name] = listed.OutputSchema
		} else {
			answer, err := p.answer()
			if err != nil {
				return nil, fmt.Errorf("the output schema of %s: %w", p.name, err)
			}
			if err := answerFault(p.name, answer); err != nil {
				return nil, err
			}
			p.register(server)
			answers[p.name] = answer
		}

		registered = append(registered, p.name)
		tools[p.name] = p
	}
	slices.Sort(registered)

	for name := range r.cfg.BeforeAsk {
		if !slices.ContainsFunc(r.pending, func(p pending) bool { return p.name == name }) {
			return nil, fmt.Errorf("BeforeAsk names %s, which is no tool", name)
		}
	}

	changes, name, asked := saysOfItself(server)
	if asked != nil {
		return nil, fmt.Errorf("could not ask the server what it promises a client: %w", asked)
	}
	if changes && r.cfg.SchemasOnFirstCall {
		return nil, errors.New("SchemasOnFirstCall needs the server made with server.FixedTools() as its Capabilities, or each first call tells every client the tool list changed")
	}

	var listKept time.Duration
	if !changes {
		listKept = keepTools
	}
	server.AddReceivingMiddleware(r.calls(server, tools, first, answers, listKept, newAsking(ask, name)))

	// starting up leaves memory to hand back too, whether or not a client ever asks anything
	r.quiet.started()
	r.quiet.ended()

	return registered, nil
}

// keepTools is how long a client is told it may keep the tool list of a server whose tools are fixed before asking again: until then a client on
// the protocol from 2026-07-28 answers from its own copy. The list only changes when the server starts again, so an hour is the longest a client
// can go on with an old one.
const keepTools = time.Hour

// saysOfItself is whether a server tells a client its tool list may change, and the name it gives itself: its title, which is the one written for a
// person, or else its name. It asks as a client does, over a session of its own: the SDK shows a server's settings to nothing else.
func saysOfItself(server *mcp.Server) (changes bool, name string, err error) {
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = ss.Close() }()

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "registry", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = cs.Close() }()

	said := cs.InitializeResult()
	if said == nil {
		return false, "", nil
	}
	if said.ServerInfo != nil {
		name = cmp.Or(said.ServerInfo.Title, said.ServerInfo.Name)
	}

	return said.Capabilities != nil && said.Capabilities.Tools != nil && said.Capabilities.Tools.ListChanged, name, nil
}

// How a write or delete call ended, as the write line says it. Whether an answered call changed anything or only previewed is the tool's own argument
// (confirm, dry_run), which the line carries.
const (
	// outcomeRefused: the arguments were turned away before the tool ran
	outcomeRefused = "refused"
	// outcomeFailed: the tool ran and answered with an error
	outcomeFailed = "failed"
	// outcomeAnswered: the tool ran and answered
	outcomeAnswered = "answered"
	// outcomeDeclined: the person at the client was asked and did not say yes, so the tool never ran
	outcomeDeclined = "declined"
)

// The most of a call's arguments, and of an error, a write line carries.
const (
	loggedArguments = 2000
	loggedError     = 300
)

// calls stands between a client and every call, the one place that sees a call refused before the tool ran and every failure whoever worded it. It
// names the arguments a tool takes to a caller who sent a wrong one, blanks addresses in a failure (hideAddresses), and writes the line for a write.
// It puts what each tool answers, which the SDK was not told (Add), into every listing of the tools, and tells the client it may keep that listing
// for keep, when that is more than nothing. A call of a tool that asks first (asking) is put to the person at the client before it goes on.
func (r *Registry) calls(server *mcp.Server, tools map[string]pending, first map[string]*firstCall, answers map[string]any, keep time.Duration, asks *asking) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			// whatever a client asks ends the quiet, not a tool call alone: starting up and listing the tools leave memory to hand back too. A ping
			// asks for nothing, and a client that sends them to keep the line open would have the server never quiet.
			if method != "ping" {
				r.quiet.started()
				defer r.quiet.ended()
			}

			if method == "tools/list" {
				result, err := next(ctx, method, req)
				if list, listed := result.(*mcp.ListToolsResult); listed && err == nil {
					describeAnswers(list, answers)

					// a time the server set itself (mcp.ServerOptions.SetCacheable) stands
					if keep > 0 && list.TTLMs == 0 {
						list.TTLMs = int(keep.Milliseconds())
					}
				}

				return result, err
			}

			call, ok := req.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, req)
			}

			p, known := tools[call.Params.Name]
			if !known {
				return next(ctx, method, req)
			}

			// a tool listed by the text of its schemas is made whole the first time it is called, and stays so
			if f := first[p.name]; f != nil {
				f.once.Do(func() {
					start := time.Now()
					f.err = built(p, server)

					if debugf := r.debugf(); debugf != nil && f.err == nil {
						debugf("%s was called for the first time: building its schemas took %s", p.name, time.Since(start).Round(time.Microsecond))
					}
				})
				if f.err != nil {
					r.logError("the schemas of a tool could not be built: %v", f.err)

					return nil, fmt.Errorf("the schemas of a tool could not be built: %w", f.err)
				}
			}

			if asks.about(p.name) {
				// the arguments are checked before anyone is asked, by the SDK as it will check them: a person is not to say yes to a call that
				// was never going to run
				taken := false
				result, err := next(context.WithValue(ctx, argumentsOnly{}, &taken), method, req)
				if !taken {
					r.ended(p, call.Params.Arguments, result, err)

					return result, err
				}

				if answer := r.putToThePerson(ctx, asks, p, call); answer != nil {
					return answer, nil
				}
			}

			result, err := next(ctx, method, req)
			r.ended(p, call.Params.Arguments, result, err)

			return result, err
		}
	}
}

// ended is what follows a call the tool or the SDK answered: a refusal of its arguments says what the tool takes and repeats no credential, a
// failure has its addresses blanked, and a write or delete gets its line.
func (r *Registry) ended(p pending, arguments json.RawMessage, result mcp.Result, err error) {
	outcome, failure := outcomeAnswered, err
	if err != nil {
		outcome = outcomeFailed
	}
	if res, answered := result.(*mcp.CallToolResult); answered && err == nil && res != nil && res.IsError {
		outcome, failure = outcomeFailed, res.GetError()
		if failure != nil && strings.HasPrefix(failure.Error(), `validating "arguments":`) {
			outcome = outcomeRefused
			nameArguments(res, p)
			r.hideCredentials(res, arguments)
		}
		hideAddresses(res)
	}
	if p.kind != Read {
		r.logWrite(p, arguments, outcome, failure)
	}
}

// putToThePerson is nil for a call that is to run: one that only previews, or one the person said yes to. Otherwise it is what the call is answered
// with, and the call's line is written: the question, the tool's own refusal before anyone is asked, or that the person did not say yes.
func (r *Registry) putToThePerson(ctx context.Context, asks *asking, p pending, call *mcp.CallToolRequest) *mcp.CallToolResult {
	asked, refused := r.asked(ctx, p, call.Params.Arguments)
	if refused != nil {
		r.logWrite(p, call.Params.Arguments, outcomeRefused, refused)

		return failed(refused)
	}
	if asked.Preview {
		return nil
	}

	question, outcome := asks.put(ctx, p, call.Session, call.Params, asked.Risk, r.shown(p, call.Params.Arguments))
	if question != nil && outcome != "" {
		r.logWrite(p, call.Params.Arguments, outcome, nil)
	}

	return question
}

// describeAnswers puts each tool's answer description into a listing that lacks it. The SDK's own tools are shared with every listing, so a tool is
// copied before it is changed.
func describeAnswers(list *mcp.ListToolsResult, answers map[string]any) {
	for i, tool := range list.Tools {
		if tool == nil || tool.OutputSchema != nil || answers[tool.Name] == nil {
			continue
		}

		described := *tool
		described.OutputSchema = answers[tool.Name]
		list.Tools[i] = &described
	}
}

// hideAddresses blanks what each address in a failure's words may carry a credential in (outside.BlankAddresses): a server quotes the address it
// called back with its stored key on it, which was never the caller's to see. Answers are left alone unless Config.BlankAddresses names the field.
func hideAddresses(res *mcp.CallToolResult) {
	for i, c := range res.Content {
		text, ok := c.(*mcp.TextContent)
		if !ok || text == nil {
			continue
		}

		if shown := outside.BlankAddresses(text.Text); shown != text.Text {
			rewritten := *text
			rewritten.Text = shown
			res.Content[i] = &rewritten
		}
	}
}

// hideCredentials blanks in a refusal of a call's arguments the credentials the call sent: the SDK quotes the value it refuses, in words a server
// has no say over. One the server shows (Config.ShownArguments) is blanked too, as a refused call was never held to what the tool takes.
func (r *Registry) hideCredentials(res *mcp.CallToolResult, arguments json.RawMessage) {
	h := hider{secret: r.cfg.SecretArguments}
	h.arguments(arguments)

	for i, c := range res.Content {
		text, ok := c.(*mcp.TextContent)
		if !ok || text == nil {
			continue
		}

		if shown := h.failure(text.Text); shown != text.Text {
			rewritten := *text
			rewritten.Text = shown
			res.Content[i] = &rewritten
		}
	}
}

// blanked stands for a value the write line does not show.
const blanked = addresses.Blanked

// notShown stands for arguments that could not be read, and so could not be blanked, and are not written at all.
const notShown = "(arguments that do not read as JSON, not shown)"

// repeated is the shortest blanked value a failure's text is searched for: anything shorter is a word or a number the failure may have had anyway.
const repeated = 6

// hider blanks what the write line may not show of one call, and remembers what it blanked.
type hider struct {
	// loose are the names everything under which is blanked; secret the names a server adds to those that read as a credential's; shown the names
	// a server says hold none, which are blanked for neither reason
	loose  map[string]bool
	secret []string
	shown  map[string]bool
	// all is a tool whose whole input is free-form
	all bool
	// hidden is what was blanked, to blank again where the failure repeats it
	hidden []string
}

// arguments is what a call sent as the write line shows it: credentials by name, everything under a free-form object, and what an address carries
// blanked; the names kept so the line still says what was sent.
func (h *hider) arguments(sent json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(sent))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return notShown
	}

	if h.all {
		v = h.blank(v)
	}

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(h.hide(v)); err != nil {
		return notShown
	}

	return strings.TrimSuffix(out.String(), "\n")
}

// hide blanks what is under a name that hides it, and what an address in any text carries.
func (h *hider) hide(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for name, held := range v {
			if !h.shown[name] && (h.loose[name] || httpc.SecretName(name, h.secret...)) {
				v[name] = h.blank(held)

				continue
			}
			v[name] = h.hide(held)
		}

		return v
	case []any:
		for i, held := range v {
			v[i] = h.hide(held)
		}

		return v
	case string:
		return addresses.Blank(v, h.keep)
	default:
		return v
	}
}

// blank blanks everything in a value and keeps its names; null stays null.
func (h *hider) blank(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for name, held := range v {
			v[name] = h.blank(held)
		}

		return v
	case []any:
		for i, held := range v {
			v[i] = h.blank(held)
		}

		return v
	case string:
		h.keep(v)

		return blanked
	case nil:
		return nil
	default:
		return blanked
	}
}

// keep remembers a blanked piece of text for failure.
func (h *hider) keep(piece string) { h.hidden = append(h.hidden, piece) }

// failure is a call's error as the write line shows it: addresses blanked, and anything blanked in the arguments blanked here too, since an error
// tends to repeat the address it could not reach or the value it refused.
func (h *hider) failure(text string) string {
	text = addresses.Blank(text, h.keep)

	// a value is often repeated in quotes, with a quote or a backslash in it written another way
	for _, secret := range slices.Clone(h.hidden) {
		if quoted := strconv.Quote(secret); quoted != `"`+secret+`"` {
			h.keep(quoted[1 : len(quoted)-1])
		}
	}

	slices.SortFunc(h.hidden, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, secret := range h.hidden {
		if len(secret) >= repeated {
			text = blankWhole(text, secret)
		}
	}

	return text
}

// blankWhole blanks secret where it stands as a whole word: "require" in "sslmode=require", not inside "required".
func blankWhole(text, secret string) string {
	first, _ := utf8.DecodeRuneInString(secret)
	last, _ := utf8.DecodeLastRuneInString(secret)

	var out strings.Builder
	for {
		at := strings.Index(text, secret)
		if at < 0 {
			break
		}
		end := at + len(secret)

		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if (wordy(first) && wordy(before)) || (wordy(last) && wordy(after)) {
			out.WriteString(text[:end])
		} else {
			out.WriteString(text[:at] + blanked)
		}
		text = text[end:]
	}
	out.WriteString(text)

	return out.String()
}

// wordy reports whether a character is part of a word: a letter or a digit.
func wordy(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// nameArguments adds the arguments a tool takes to its refusal of one it does not: the SDK names the wrong one, which alone does not help a caller
// who mistyped it.
func nameArguments(res *mcp.CallToolResult, p pending) {
	refusal := res.GetError().Error()
	if !strings.Contains(refusal, "unexpected additional properties") {
		return
	}

	takes := "no arguments"
	switch n := len(p.arguments); {
	case n == 1:
		takes = p.arguments[0]
	case n > 1:
		takes = strings.Join(p.arguments[:n-1], ", ") + " and " + p.arguments[n-1]
	}
	res.Content = []mcp.Content{&mcp.TextContent{Text: refusal + ": " + p.name + " takes " + takes}}
}

// logWrite writes the line for one write or delete call, with credentials blanked (hider) and hidden characters removed so a line stays one line.
// Blanking comes before cutting to length, or a name could lose its value.
func (r *Registry) logWrite(p pending, arguments json.RawMessage, outcome string, failure error) {
	log := r.cfg.LogWrite
	if log == nil {
		log = clog.Log.Infof
	}

	// what a server shows is shown for a call the tool answered alone: one it refused or failed was never held to the tool's own list of names
	h := hider{loose: p.loose, secret: r.cfg.SecretArguments, all: p.looseInput}
	if outcome == outcomeAnswered {
		h.shown = p.shown
	}

	sent := "{}"
	if len(arguments) > 0 {
		sent = outside.Text(h.arguments(arguments), loggedArguments)
	}
	if failure != nil {
		log("%s %s %s %s: %s", p.kind, p.name, outcome, sent, outside.Text(h.failure(failure.Error()), loggedError))

		return
	}
	log("%s %s %s %s", p.kind, p.name, outcome, sent)
}

// shown is a call's arguments as a person is shown them, one to a line in the order the tool takes them and less the one that only says the call
// is meant (Config.Confirm): the person is being asked that very thing. Credentials are hidden by name, as on the write line, less the names a
// server says hold none (Config.ShownArguments), but a free-form argument is shown: the question goes back to the client the call came from, and a
// person cannot say yes to settings they cannot see.
func (r *Registry) shown(p pending, arguments json.RawMessage) string {
	if len(arguments) == 0 {
		return ""
	}

	h := hider{secret: r.cfg.SecretArguments, shown: p.shown}

	return calledWith(h.arguments(arguments), p.arguments, r.cfg.Confirm)
}

// asked is one call as the person is to be asked about it: as the registry reads it, then as the tool's own say changes it (Config.BeforeAsk). An
// error is a call the tool refuses before anyone is asked.
func (r *Registry) asked(ctx context.Context, p pending, arguments json.RawMessage) (AskedCall, error) {
	call := AskedCall{Arguments: arguments, Preview: r.previews(p, arguments), Risk: r.risk(p)}

	say := r.cfg.BeforeAsk[p.name]
	if say == nil {
		return call, nil
	}

	call, err := say(ctx, call)
	call.Risk = outside.Text(call.Risk, askedArgument)

	return call, err
}

// risk is what a person is told a tool can do: the server's own words for it (Hints.Risk), or else words from its kind and its other hints, the
// same a client is told in its annotations.
func (r *Registry) risk(p pending) string {
	hints := r.cfg.Hints[p.name]

	switch {
	case hints.Risk != "":
		return outside.Text(hints.Risk, askedArgument)
	case p.kind == Delete:
		return "It deletes."
	case hints.Additive:
		return "It only adds."
	default:
		return "It can change or remove what is there."
	}
}

// previews reports whether a call only shows what it would do, by the arguments the server said mean that (Config.DryRun, Config.Confirm).
func (r *Registry) previews(p pending, arguments json.RawMessage) bool {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &sent); err != nil {
		return false
	}
	given := func(name string) bool {
		var yes bool

		return json.Unmarshal(sent[name], &yes) == nil && yes
	}

	if r.cfg.DryRun != "" && slices.Contains(p.arguments, r.cfg.DryRun) && given(r.cfg.DryRun) {
		return true
	}

	return r.cfg.Confirm != "" && slices.Contains(p.arguments, r.cfg.Confirm) && !given(r.cfg.Confirm)
}

// firstCall is the making whole of one tool listed by the text of its schemas, done once, and what went wrong if it could not be.
type firstCall struct {
	once sync.Once
	err  error
}

// CheckSchemas builds every tool whole, as its first call would under SchemasOnFirstCall, checks what each says it answers, and says which could
// not be: for a server's test, so a schema that only building faults fails there and not on a caller.
func (r *Registry) CheckSchemas() error {
	scratch := mcp.NewServer(&mcp.Implementation{Name: "check", Version: "0"}, nil)

	faults := make([]error, 0, 2*len(r.pending))
	for _, p := range r.pending {
		faults = append(faults, built(p, scratch))

		answer, err := p.answer()
		if err != nil {
			faults = append(faults, fmt.Errorf("the output schema of %s: %w", p.name, err))

			continue
		}
		faults = append(faults, answerFault(p.name, answer))
	}

	return errors.Join(faults...)
}

// built registers one tool whole, and gives what the SDK refused it with as an error: it panics.
func built(p pending, server *mcp.Server) (err error) {
	defer func() {
		if refused := recover(); refused != nil {
			err = fmt.Errorf("%s: %v", p.name, refused)
		}
	}()

	p.register(server)

	return nil
}

// Describe lists what a selection would register without registering it, by the same choice Register makes, so help cannot drift from service.
func (r *Registry) Describe(sel Selection) ([]Info, error) {
	keep, ask, err := r.selected(sel)
	if err != nil {
		return nil, err
	}

	set := map[string]string{}
	for name, members := range r.cfg.Toolsets {
		for _, m := range members {
			// core wins: it is the set a tool is reached through most often
			if set[m] == "" || name == Core {
				set[m] = name
			}
		}
	}

	out := make([]Info, 0, len(r.pending))
	for _, p := range r.pending {
		if !keep[p.name] {
			continue
		}
		out = append(out, Info{Name: p.name, Kind: p.kind.String(), Toolset: set[p.name], Description: p.description, Asks: ask[p.name]})
	}
	slices.SortFunc(out, func(a, b Info) int { return cmp.Compare(a.Name, b.Name) })

	return out, nil
}

// Names is every tool added, in the order added.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.pending))
	for _, p := range r.pending {
		out = append(out, p.name)
	}

	return out
}

// ToolsetNames lists the curated toolsets, sorted, for help output.
func (r *Registry) ToolsetNames() []string {
	out := make([]string, 0, len(r.cfg.Toolsets))
	for k := range r.cfg.Toolsets {
		out = append(out, k)
	}
	slices.Sort(out)

	return out
}

// FamilyNames lists the resource families, the part of each tool's name before its first underscore, sorted and read off the tools themselves.
func (r *Registry) FamilyNames() []string { return families(r.Names()) }

// selected applies the kind gates, then the toolsets and allow list together, then the deny list; with no toolsets and no allow list a session gets
// every tool. Under Selection.Ask, ask are the write and delete tools of keep, to be asked about call by call.
func (r *Registry) selected(sel Selection) (keep, ask map[string]bool, err error) {
	if sel.Ask && !sel.EnableWrite {
		return nil, nil, errors.New("asking before a write or delete was chosen for a server that only reads: there is nothing to ask about until writes are turned on")
	}
	if sel.EnableDelete && !sel.EnableWrite {
		return nil, nil, errors.New("deletes were chosen for a server that only reads: a delete is a change, and none is made until writes are turned on")
	}

	names := r.Names()
	sets, err := r.compileToolsets(sel.Toolsets, names)
	if err != nil {
		return nil, nil, err
	}
	allow, err := r.compilePatterns(sel.Allow, names, "allow")
	if err != nil {
		return nil, nil, err
	}
	deny, err := r.compilePatterns(sel.Deny, names, "deny")
	if err != nil {
		return nil, nil, err
	}
	// what was asked for is read off the lists as they were given: an allow list of a preset the application left empty asks for nothing, which is
	// not the same as no allow list
	everything := len(entries(sel.Toolsets)) == 0 && len(entries(sel.Allow)) == 0

	keep, ask = make(map[string]bool, len(r.pending)), map[string]bool{}
	for _, p := range r.pending {
		switch {
		case p.kind == Delete && !sel.EnableDelete:
		case p.kind != Read && !sel.EnableWrite:
		case !everything && !sets[p.name] && !matchesAny(allow, p.name):
		case matchesAny(deny, p.name):
		default:
			keep[p.name] = true
			if sel.Ask && p.kind != Read {
				ask[p.name] = true
			}
		}
	}

	return keep, ask, nil
}

// entries splits entries that may each hold several names joined by commas, as a repeated flag and an environment variable both arrive.
func entries(raw []string) []string {
	var out []string
	for _, entry := range raw {
		for name := range strings.SplitSeq(entry, ",") {
			if name = strings.TrimSpace(name); name != "" {
				out = append(out, name)
			}
		}
	}

	return out
}

// compileToolsets turns the set names asked for into their tools, Core always among them; an unknown name is an error naming the valid ones.
func (r *Registry) compileToolsets(raw, known []string) (map[string]bool, error) {
	asked := entries(raw)
	if len(asked) == 0 {
		return nil, nil
	}

	out := map[string]bool{}
	for _, name := range asked {
		if name == All {
			for _, t := range known {
				out[t] = true
			}

			continue
		}
		if tools, ok := r.cfg.Toolsets[name]; ok {
			for _, t := range tools {
				out[t] = true
			}

			continue
		}
		// not a named set: a resource family, every tool with that prefix
		found := false
		for _, t := range known {
			if strings.HasPrefix(t, name+"_") {
				out[t], found = true, true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown toolset %q (sets: %s, %s; or a resource family: %s)", name, All, strings.Join(r.ToolsetNames(), ", "), strings.Join(families(known), ", "))
		}
	}
	// core is what every other set assumes: without it there is no way to find anything or open it
	for _, t := range r.cfg.Toolsets[Core] {
		out[t] = true
	}

	return out, nil
}

// families lists the resource prefixes in use, sorted.
func families(known []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range known {
		if i := strings.Index(t, "_"); i > 0 && !seen[t[:i]] {
			seen[t[:i]] = true
			out = append(out, t[:i])
		}
	}
	slices.Sort(out)

	return out
}

// compilePatterns expands Essential and checks every other pattern matches at least one tool.
func (r *Registry) compilePatterns(raw, known []string, which string) ([]string, error) {
	var out []string
	for _, pat := range entries(raw) {
		if pat == Essential {
			out = append(out, r.cfg.Essential...)

			continue
		}
		if !slices.ContainsFunc(known, func(n string) bool { return matchPattern(pat, n) }) {
			return nil, fmt.Errorf("%s-tools pattern %q matches no tool (have: %s)", which, pat, strings.Join(known, ", "))
		}
		out = append(out, pat)
	}

	return out, nil
}

func matchesAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return matchPattern(p, name) })
}

// matchPattern matches an exact name, or one with a single "*" at either end.
func matchPattern(pattern, name string) bool {
	switch {
	case pattern == "*":
		return true
	case strings.HasSuffix(pattern, "*"):
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	case strings.HasPrefix(pattern, "*"):
		return strings.HasSuffix(name, strings.TrimPrefix(pattern, "*"))
	default:
		return pattern == name
	}
}
