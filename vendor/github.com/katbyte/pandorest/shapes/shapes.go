// Package shapes works out what a server answers from answers a real one gave, for a server whose document leaves its answers untyped. Live
// tests or a sweep note the shape of every answer they hear, and the import types each untyped answer from it (config.Service's LearnAnswers).
//
// Only the shape is kept, never what was answered: which fields a record has, what kind of value each holds, and whether it was ever null or
// left out. Shapes from many answers merge into one, in any order, so the file they are kept in only changes when an answer does.
//
// A place is where a value sits in an answer: the method answered, or its verb and path ("GET /api/states/{entity_id}"), then the way down,
// with .name into a field, [] into a list's items and {} into the values of a record kept by key.
package shapes

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The kinds of value a shape holds.
const (
	Boolean = "boolean"
	Integer = "integer"
	Number  = "number"
	// Zero is a number only ever seen as 0, which does not say whether it is whole: the import types it as one that may have a fraction. Seen
	// once as any other number, the place is that kind.
	Zero   = "zero"
	String = "string"
	Array  = "array"
	Object = "object"
	// Date is a text that was a date and a time with its zone every time it was seen, which the client then holds as a time. Seen once as
	// any other text, the place is text.
	Date = "date"
	// NotJSON is an answer that is no JSON at all: a picture, a log, a download.
	NotJSON = "file"
)

// DefaultKeyedAfter is how many names a record has before it is taken for a list kept by name, where Rules does not say.
const DefaultKeyedAfter = 40

// DefaultNotField matches a name no field has, where Rules does not say: one with a dot, a space, a colon, a slash or a dash in it, one that
// starts with a digit, or a 32-character id. A record with such a name is kept by key. A server whose keys have capitals and whose fields do
// not (Home Assistant's) adds A-Z; one whose fields have capitals (Emby's) must not.
var DefaultNotField = regexp.MustCompile(`[. :/-]|^\d|^[0-9a-f]{32}$`)

// DashedNotField is DefaultNotField for a server whose fields have dashes in their names, as Proxmox's do (prune-backups): a dash marks no key.
var DashedNotField = regexp.MustCompile(`[. :/]|^\d|^[0-9a-f]{32}$`)

// Rules say what a server's answers are made of where their shape alone cannot: which records are kept by key, which hold whatever they are
// given, and which records several places answer. A place in them is written as the package says. Ends are by the start of the place (a group
// of methods, such as "config/entity_registry/", or one method) and how it ends, such as ".options{}"; "" is the answer itself.
type Rules struct {
	// Keyed are places kept by key whatever their keys look like, where a key reads like a field's name: the services of a domain, an entity's
	// attributes. KeyedEnds are the same, wherever they sit in the answers of a group of methods.
	Keyed     []string
	KeyedEnds map[string][]string
	// FieldEnds are places that are records of fields, though a name in them reads like a key (a name with a dot in it).
	FieldEnds map[string][]string
	// AnythingEnds are places that hold whatever they are given, so no kind is noted for them however alike the ones seen were: what one
	// light can do says nothing of what a thermostat can.
	AnythingEnds map[string][]string
	// Records are the records several places answer, by the name their type takes: an area made, listed or changed is one Area. The import
	// gives each the one shape all its places were seen as.
	Records map[string][]string
	// KeyedAfter is how many names a record has before it is taken for one kept by key: DefaultKeyedAfter when zero. NotField matches a name
	// no field has: DefaultNotField when nil.
	KeyedAfter int
	NotField   *regexp.Regexp
	// Dates are the layouts a text is a date in, as time.Parse takes them: time.RFC3339Nano when empty.
	Dates []string
}

// endsIn reports whether a place is in one of the groups named and ends one of the ways named for it.
func endsIn(ends map[string][]string, place string) bool {
	for group, ends := range ends {
		if !strings.HasPrefix(place, group) {
			continue
		}
		for _, end := range ends {
			if strings.HasSuffix(place, end) {
				return true
			}
		}
	}

	return false
}

// Shape is what was seen at one place in an answer.
type Shape struct {
	// Kinds is every kind of value seen there, sorted. None is a place only ever null or empty; more than one is a place that holds whatever
	// it is given, except integer beside number, which is number, and zero beside either, which is that one.
	Kinds []string `json:"kinds,omitempty"`
	// Null is whether it was ever null.
	Null bool `json:"null,omitempty"`
	// Items is what a list holds, from every item seen.
	Items *Shape `json:"items,omitempty"`
	// Fields is what a record holds, by name, and Optional the fields some record came without.
	Fields   map[string]*Shape `json:"fields,omitempty"`
	Optional []string          `json:"optional,omitempty"`
	// Keyed is what a record holds when its names are not fields but keys, such as one entry per device: the shape of every value.
	Keyed *Shape `json:"keyed,omitempty"`
	// Any is a place that holds whatever it is given: no kind is noted for it, and none is borrowed from a field of its name elsewhere.
	Any bool `json:"any,omitempty"`
	// Record is the name of the record this is, for one that several places answer (see Joined). It is not kept in the file.
	Record string `json:"-"`
}

// Kind is the one kind of value the shape holds, or "" when it holds none or several.
func (s *Shape) Kind() string {
	if s == nil || len(s.Kinds) != 1 {
		return ""
	}

	return s.Kinds[0]
}

// Of is the shape of one answer, as the server sent it, at a place: the method answered, or its verb and path.
func (r Rules) Of(place string, answer []byte) (*Shape, error) {
	d := json.NewDecoder(bytes.NewReader(answer))
	d.UseNumber()

	var v any
	if err := d.Decode(&v); err != nil {
		return nil, fmt.Errorf("reading an answer: %w", err)
	}

	return r.shapeAt(place, v), nil
}

// shapeAt is the shape of the value at one place in an answer.
func (r Rules) shapeAt(place string, v any) *Shape {
	if endsIn(r.AnythingEnds, place) {
		return &Shape{Any: true, Null: v == nil}
	}

	switch v := v.(type) {
	case nil:
		return &Shape{Null: true}
	case bool:
		return &Shape{Kinds: []string{Boolean}}
	case json.Number:
		switch text := v.String(); {
		case strings.ContainsAny(text, ".eE"):
			return &Shape{Kinds: []string{Number}}
		case text == "0" || text == "-0":
			return &Shape{Kinds: []string{Zero}}
		default:
			return &Shape{Kinds: []string{Integer}}
		}
	case string:
		if r.isDate(v) {
			return &Shape{Kinds: []string{Date}}
		}

		return &Shape{Kinds: []string{String}}
	case []any:
		s := &Shape{Kinds: []string{Array}}
		for _, item := range v {
			s.Items = Merge(s.Items, r.shapeAt(place+"[]", item))
		}

		return s
	case map[string]any:
		s := &Shape{Kinds: []string{Object}}
		if slices.Contains(r.Keyed, place) || endsIn(r.KeyedEnds, place) || (r.keyed(v) && !endsIn(r.FieldEnds, place)) {
			// a record with nothing in it is still one kept by key, of values not seen yet
			s.Keyed = &Shape{}
			for _, value := range v {
				s.Keyed = Merge(s.Keyed, r.shapeAt(place+"{}", value))
			}

			return s
		}

		s.Fields = map[string]*Shape{}
		for name, value := range v {
			s.Fields[name] = r.shapeAt(place+"."+name, value)
		}

		return s
	default:
		return &Shape{}
	}
}

// isDate reports whether a text is a date in one of the rules' layouts.
func (r Rules) isDate(text string) bool {
	layouts := r.Dates
	if len(layouts) == 0 {
		layouts = []string{time.RFC3339Nano}
	}
	for _, layout := range layouts {
		if _, err := time.Parse(layout, text); err == nil {
			return true
		}
	}

	return false
}

// keyed reports whether a record's names are keys and not fields: any of them is a name no field has, or there are a great many of them.
func (r Rules) keyed(record map[string]any) bool {
	if len(record) > cmp.Or(r.KeyedAfter, DefaultKeyedAfter) {
		return true
	}

	notField := cmp.Or(r.NotField, DefaultNotField)
	for name := range record {
		if notField.MatchString(name) {
			return true
		}
	}

	return false
}

// Merge is the one shape two were both seen as. Either may be nil, for nothing seen yet.
func Merge(a, b *Shape) *Shape {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}

	// a place that holds whatever it is given still does after a sighting of one kind, noted before it was known to
	if a.Any || b.Any {
		return &Shape{Any: true, Null: a.Null || b.Null}
	}

	out := &Shape{Kinds: kinds(a.Kinds, b.Kinds), Null: a.Null || b.Null, Items: Merge(a.Items, b.Items)}

	// a record seen once by name and once by key is kept by key: its names were never fields
	if a.Keyed != nil || b.Keyed != nil {
		out.Keyed = Merge(Merge(a.Keyed, b.Keyed), Merge(folded(a), folded(b)))

		return out
	}

	if a.Fields == nil && b.Fields == nil {
		return out
	}

	out.Fields = map[string]*Shape{}
	optional := map[string]bool{}
	for _, name := range append(slices.Clone(a.Optional), b.Optional...) {
		optional[name] = true
	}

	for name := range a.Fields {
		out.Fields[name] = Merge(a.Fields[name], b.Fields[name])
	}
	for name := range b.Fields {
		out.Fields[name] = Merge(a.Fields[name], b.Fields[name])
	}

	// a field one of two records came without is optional; a record not seen at all yet says nothing of it
	if a.Fields != nil && b.Fields != nil {
		for name := range out.Fields {
			if a.Fields[name] == nil || b.Fields[name] == nil {
				optional[name] = true
			}
		}
	}
	out.Optional = slices.Sorted(maps.Keys(optional))

	return out
}

// folded is the one shape of every field of a record, for a record that turns out to be kept by key.
func folded(s *Shape) *Shape {
	var out *Shape
	for _, name := range slices.Sorted(maps.Keys(s.Fields)) {
		out = Merge(out, s.Fields[name])
	}

	return out
}

// kinds is two sets of kinds as one, sorted, with zero dropped beside any other number, integer beside number and date beside any other text.
func kinds(a, b []string) []string {
	set := map[string]bool{}
	for _, kind := range append(slices.Clone(a), b...) {
		set[kind] = true
	}
	if set[Integer] || set[Number] {
		delete(set, Zero)
	}
	if set[Number] {
		delete(set, Integer)
	}
	if set[String] {
		delete(set, Date)
	}

	return slices.Sorted(maps.Keys(set))
}

// File is the shapes seen so far, by the method that was answered, or its verb and path.
type File map[string]*Shape

// Borrowed is the shapes with each field that was only ever null, and each list that was only ever empty, given the kind the field of the same
// name has everywhere else it was seen: an entity's area_id is text wherever one has an area, so it is text where none had. Only a plain value or
// a list of them is borrowed, and only when every sighting agrees. The shapes kept in the file are not changed. A record that holds itself, as
// one joined with a place inside it does, holds its own copy.
func (f File) Borrowed() File {
	// what each field name was seen as: "" for no sighting yet, a kind, a kind of list ("[]string"), or "?" for more than one
	seen := map[string]string{}
	// the shapes on the way down, so a record that holds itself is gone into once
	down := map[*Shape]bool{}
	var note func(s *Shape)
	note = func(s *Shape) {
		if down[s] {
			return
		}
		down[s] = true
		defer delete(down, s)

		for name, field := range s.Fields {
			if kind := plainKind(field); kind != "" {
				if was, ok := seen[name]; ok && was != kind {
					kind = "?"
				}
				seen[name] = kind
			}
			note(field)
		}
		for _, inner := range []*Shape{s.Items, s.Keyed} {
			if inner != nil {
				note(inner)
			}
		}
	}
	for _, s := range f {
		note(s)
	}

	// the copy of each shape on the way down, which a record that holds itself holds
	copies := map[*Shape]*Shape{}
	var fill func(s *Shape) *Shape
	fill = func(s *Shape) *Shape {
		if s == nil {
			return nil
		}
		if c, ok := copies[s]; ok {
			return c
		}

		out := &Shape{Kinds: s.Kinds, Null: s.Null, Optional: s.Optional, Any: s.Any, Record: s.Record}
		copies[s] = out
		defer delete(copies, s)

		out.Items, out.Keyed = fill(s.Items), fill(s.Keyed)
		if s.Fields == nil {
			return out
		}

		out.Fields = map[string]*Shape{}
		for name, field := range s.Fields {
			field = fill(field)
			kind, list := strings.CutPrefix(seen[name], "[]")

			switch {
			case kind == "" || kind == "?" || field.Any:
			case !list && len(field.Kinds) == 0:
				field.Kinds = []string{kind}
			case list && field.Kind() == Array && (field.Items == nil || len(field.Items.Kinds) == 0):
				field.Items = &Shape{Kinds: []string{kind}}
			}
			out.Fields[name] = field
		}

		return out
	}

	out := File{}
	for method, s := range f {
		out[method] = fill(s)
	}

	return out
}

// plainKind is the kind of a plain value, or of a list of plain values as "[]kind", and "" for anything else or nothing seen.
func plainKind(s *Shape) string {
	switch kind := s.Kind(); kind {
	case Boolean, Integer, Number, String, Date:
		return kind
	case Array:
		if s.Items != nil {
			if inner := s.Items.Kind(); inner == Boolean || inner == Integer || inner == Number || inner == String || inner == Date {
				return "[]" + inner
			}
		}
	}

	return ""
}

// Load reads the shapes kept in a file, none when there is no file yet.
func Load(path string) (File, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the file of answers, named by whoever runs the import or the suites
	if os.IsNotExist(err) {
		return File{}, nil
	}
	if err != nil {
		return nil, err
	}

	f := File{}
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	return f, nil
}

// Save writes the shapes to a file, the same bytes for the same shapes.
func (f File) Save(path string) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(path, append(data, '\n'), 0o644) //nolint:gosec // G306: a file checked into the repository, read by anyone
}

// placeParts splits what follows a method's name in a place into its steps: "[]" into a list, "{}" into a record kept by key, ".name" into a field,
// whatever its spelling ("originalLanguage").
var placeParts = regexp.MustCompile(`\[\]|\{\}|\.[^.\[{]+`)

// placed is a place as the method answered and the steps into its answer, which follow it after a space: "config/area_registry/list []" is
// an item of the list, "config_entries/get_single .config_entry" the field, and "GET /api/states" the whole answer.
func placed(place string) (method string, steps []string) {
	before, after, found := strings.CutLast(place, " ")
	if !found {
		return place, nil
	}

	steps = placeParts.FindAllString(after, -1)
	if len(steps) == 0 || strings.Join(steps, "") != after {
		return place, nil
	}

	return before, steps
}

// child is the shape one step into another, and nil when nothing was seen there.
func child(in *Shape, step string) *Shape {
	switch {
	case in == nil:
		return nil
	case step == "[]":
		return in.Items
	case step == "{}":
		return in.Keyed
	default:
		return in.Fields[step[1:]]
	}
}

// adopt puts a shape one step into another, which becomes a list or a record if it was seen as nothing yet.
func adopt(in *Shape, step string, s *Shape) {
	switch step {
	case "[]":
		in.Kinds, in.Items = kinds(in.Kinds, []string{Array}), s
	case "{}":
		in.Kinds, in.Keyed = kinds(in.Kinds, []string{Object}), s
	default:
		if in.Fields == nil {
			in.Fields = map[string]*Shape{}
		}
		in.Kinds, in.Fields[step[1:]] = kinds(in.Kinds, []string{Object}), s
	}
}

// at is the shape at a place, nil when nothing was seen there.
func (f File) at(place string) *Shape {
	method, steps := placed(place)

	s := f[method]
	for _, step := range steps {
		s = child(s, step)
	}

	return s
}

// put sets the shape at a place, making the steps to it that were not seen yet: a list only ever seen empty still holds the record the other
// places answer.
func (f File) put(place string, s *Shape) {
	method, steps := placed(place)
	if len(steps) == 0 {
		f[method] = s

		return
	}

	in := f[method]
	for _, step := range steps[:len(steps)-1] {
		next := child(in, step)
		if next == nil {
			next = &Shape{}
			adopt(in, step, next)
		}
		in = next
	}
	adopt(in, steps[len(steps)-1], s)
}

// Joined gives every record that several places answer, at each of them, the one shape all of them were seen as, under the record's name: an
// area is the same record made, listed or changed, so a field seen empty in one answer and set in another may be empty in all three. Each
// record is its places, as the package writes them, with a space before the steps into the answer ("config/area_registry/list []"). A place
// whose method was never answered is an error, so that a record is not half joined. The file's shapes are changed.
func (f File) Joined(records map[string][]string) error {
	for _, name := range slices.Sorted(maps.Keys(records)) {
		var one *Shape
		for _, place := range records[name] {
			if method, _ := placed(place); f[method] == nil {
				return fmt.Errorf("%s: %s was never answered, so the record cannot be joined: answer it in a live test", name, place)
			}

			if seen := f.at(place); seen != nil {
				one = Merge(one, &Shape{Kinds: seen.Kinds, Fields: seen.Fields, Optional: seen.Optional, Items: seen.Items, Keyed: seen.Keyed, Any: seen.Any})
			}
		}
		if one == nil || one.Kind() != Object || one.Fields == nil {
			return fmt.Errorf("%s: no place answered a record with fields", name)
		}

		for _, place := range records[name] {
			joined := *one
			joined.Record = name
			// whether the place itself may be empty is the place's own
			if seen := f.at(place); seen != nil {
				joined.Null = seen.Null
			}
			f.put(place, &joined)
		}
	}

	return nil
}
