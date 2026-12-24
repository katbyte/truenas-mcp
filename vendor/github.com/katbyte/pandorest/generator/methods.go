package generator

import (
	"fmt"
	"go/token"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/katbyte/pandorest/definitions"
)

// methodFile renders one operation: its response struct, its options struct
// when it has options, the method, and the Complete pager for a list.
func (g *gen) methodFile(o *definitions.Operation) string {
	responseType := o.Name + "Response"
	optionsType := o.Name + "Options"
	g.declare(responseType, "operation "+o.Name)

	var b strings.Builder
	g.writeResponse(&b, o, responseType)
	if o.Call != nil {
		g.writeCallMethod(&b, o, responseType)

		return g.fileHeader(b.String())
	}
	if len(o.Options) > 0 {
		g.declare(optionsType, "operation "+o.Name)
		g.writeOptions(&b, o, optionsType)
		g.writeOptionsFrom(&b, o)
	}
	g.writeMethod(&b, o, responseType, optionsType)
	if o.Pageable != nil {
		g.writeCompleteResult(&b, o)
		g.writeCompleteMethod(&b, o, optionsType)
		g.writeEachMethod(&b, o, optionsType)
		g.writeWindowResult(&b, o)
		g.writeWindowMethod(&b, o, optionsType)
	}
	g.writeCommandMethods(&b, o)

	return g.fileHeader(b.String())
}

// operationFile renders, in the types package of the grouped layout, what a
// caller names of one operation: its response struct, its options struct and
// the result type of its pager.
func (g *gen) operationFile(o *definitions.Operation) string {
	responseType := o.Name + "Response"
	optionsType := o.Name + "Options"
	g.declare(responseType, "operation "+o.Name)

	var b strings.Builder
	g.writeResponse(&b, o, responseType)
	if len(o.Options) > 0 {
		g.declare(optionsType, "operation "+o.Name)
		g.writeOptions(&b, o, optionsType)
		g.writeOptionsFrom(&b, o)
	}
	if o.Pageable != nil {
		g.writeCompleteResult(&b, o)
		g.writeWindowResult(&b, o)
	}

	return g.fileHeader(b.String())
}

// groupMethodFile renders, in a tag's package of the grouped layout, one
// operation's method and, for a list, its pager, naming the types as the
// types package's.
func (g *gen) groupMethodFile(o *definitions.Operation) string {
	var b strings.Builder
	if o.Call != nil {
		g.writeCallMethod(&b, o, g.typeName(o.Name+"Response"))

		return g.fileHeader(b.String())
	}
	g.writeMethod(&b, o, g.typeName(o.Name+"Response"), g.typeName(o.Name+"Options"))
	if o.Pageable != nil {
		g.writeCompleteMethod(&b, o, g.typeName(o.Name+"Options"))
		g.writeEachMethod(&b, o, g.typeName(o.Name+"Options"))
		g.writeWindowMethod(&b, o, g.typeName(o.Name+"Options"))
	}
	g.writeCommandMethods(&b, o)

	return g.fileHeader(b.String())
}

// embedded is the struct model a response embeds beside Answer, so that a
// caller may read res.Name where it would read res.Answer.Name; "" for an
// answer that is not a struct model (a list, a string, raw JSON, a union).
func (g *gen) embedded(o *definitions.Operation) string {
	if o.Response == nil || o.Response.Type.Type != definitions.Reference || !g.isStruct(o.Response.Type.ReferenceName) {
		return ""
	}

	return g.typeName(o.Response.Type.ReferenceName)
}

// responseModel is how the response struct holds the model: pointers for a
// struct, a constant or a primitive, the value for slices, maps and raw JSON.
func (g *gen) responseModel(o *definitions.Operation) (typ string, pointer bool) {
	if o.Response == nil || o.Response.Type.Type == definitions.RawFile {
		return "", false
	}
	t := o.Response.Type
	switch t.Type {
	case definitions.List, definitions.Dictionary, definitions.RawObject, definitions.Any:
		return g.goType(t), false
	case definitions.Reference:
		if m := g.models[t.ReferenceName]; m != nil && len(m.Union) > 0 && len(m.Members) == 0 {
			return t.ReferenceName, false
		}
	default:
	}

	return "*" + g.goType(t), true
}

func (g *gen) writeResponse(b *strings.Builder, o *definitions.Operation, responseType string) {
	fmt.Fprintf(b, "// %s is the result of %s.\n", responseType, o.Name)
	file := o.Response != nil && o.Response.Type.Type == definitions.RawFile
	stream := file && o.Response.ContentType == eventStream
	switch {
	case stream:
		fmt.Fprintf(b, "//\n// The operation answers %s, left open in HttpResponse.Body: Reader hands it\n// over for the caller to read event by event and close; it has no end to copy to.\n", o.Response.ContentType)
	case file:
		fmt.Fprintf(b, "//\n// The operation answers %s, left unread in HttpResponse.Body. WriteTo copies\n// it out and Bytes reads it whole up to a size, each closing it; Reader hands it over\n// for the caller to read and close. After any of them the body is spent. A failed call\n// has no open body: the base client reads a refusal and closes it.\n", o.Response.ContentType)
	}
	if o.Response.Text() {
		fmt.Fprintf(b, "//\n// The operation answers text (%s), which Answer holds as it was sent.\n", o.Response.ContentType)
	}
	embedded := g.embedded(o)
	if embedded != "" {
		fmt.Fprintf(b, "//\n// Answer is the %s answered, nil when the server answered none (a 204), which\n// Answered tells. The same record is embedded, so res.Answer.Name may be read as\n// res.Name; when nothing was answered the embedded record is a zero one, so that\n// read is empty rather than a panic. Only the method sets the two; a response built\n// by hand sets both or neither.\n", embedded)
		g.checkEmbedded(o)
	}
	typ, _ := g.responseModel(o)
	var fields []string
	if o.Call == nil {
		// a call has no response beyond its answer
		fields = append(fields, "\tHttpResponse *http.Response\n")
	}
	if typ != "" {
		fields = append(fields, fmt.Sprintf("\tAnswer %s\n", typ))
	}
	if embedded != "" {
		fields = append(fields, fmt.Sprintf("\t*%s\n", embedded))
	}
	if len(fields) == 0 {
		// a call that answers nothing
		fmt.Fprintf(b, "type %s struct{}\n\n", responseType)
	} else {
		fmt.Fprintf(b, "type %s struct {\n%s}\n\n", responseType, strings.Join(fields, ""))
	}
	switch {
	case typ != "" && o.Call != nil:
		fmt.Fprintf(b, "// Answered reports whether the server answered and the answer was decoded:\n// false for a call that failed.\nfunc (r %s) Answered() bool { return r.Answer != nil }\n\n", responseType)
	case typ != "":
		fmt.Fprintf(b, "// Answered reports whether the server answered with a body that was decoded:\n// false for a 204, or a call that failed before one came.\nfunc (r %s) Answered() bool { return r.Answer != nil }\n\n", responseType)
	}
	if embedded != "" {
		fmt.Fprintf(b, "// Record is the %[2]s answered, as a value to change and write back, or an\n// error when the server answered none.\nfunc (r %[1]s) Record() (%[2]s, error) {\n\tif r.Answer == nil {\n\t\treturn %[2]s{}, errors.New(\"no %[2]s answered by %[3]s\")\n\t}\n\n\treturn *r.Answer, nil\n}\n\n", responseType, embedded, o.Name)
	}
	if file {
		fmt.Fprintf(b, readerMethods, responseType)
	}
	if file && !stream {
		fmt.Fprintf(b, copyMethods, responseType)
	}
}

// eventStream is the content type of an operation that answers events as
// they happen, which has no end to copy to.
const eventStream = "text/event-stream"

// readerMethods are the methods of every response that is a file: the body
// handed over with its content type, and its length.
const readerMethods = `// Reader is the file's body, for the caller to read and close, and the content
// type the server named it; an empty body and "" when the operation gave no
// answer, so a deferred Close is always safe. The body stays readable after
// the result goes out of scope, and has no size or time limit of the client's:
// the caller's context is the one bound on a slow read.
func (r %[1]s) Reader() (body io.ReadCloser, contentType string) {
	if r.HttpResponse == nil || r.HttpResponse.Body == nil {
		return http.NoBody, ""
	}

	return r.HttpResponse.Body, r.HttpResponse.Header.Get("Content-Type")
}

// ContentLength is the file's length as the server named it, or -1 when it
// did not, to refuse one too big before reading any of it.
func (r %[1]s) ContentLength() int64 {
	if r.HttpResponse == nil {
		return -1
	}

	return r.HttpResponse.ContentLength
}

// Filename is the name the server gave the file (Content-Disposition), or ""
// when it gave none, for a caller saving it under the server's name.
func (r %[1]s) Filename() string {
	if r.HttpResponse == nil {
		return ""
	}

	return client.Filename(r.HttpResponse.Header)
}

`

// copyMethods are the methods of a response that is a file with an end: a
// copy out and a bounded read, each closing the body.
const copyMethods = `// WriteTo copies the file to w and closes the body whatever happens, which is
// the one way to take the answer that cannot leave it open. A writer that
// failed is a client.WriteError, as against the server's side breaking off;
// it fails when the operation gave no answer, and again once the body is spent.
func (r %[1]s) WriteTo(w io.Writer) (int64, error) {
	if r.HttpResponse == nil || r.HttpResponse.Body == nil {
		return 0, errors.New("no answer to write")
	}

	return client.Copy(w, r.HttpResponse.Body)
}

// Bytes reads the file whole, up to limit bytes, and closes the body: a file
// over the limit is a client.TooLargeError rather than cut short without a word.
func (r %[1]s) Bytes(limit int64) ([]byte, error) {
	if r.HttpResponse == nil || r.HttpResponse.Body == nil {
		return nil, errors.New("no answer to read")
	}

	return client.ReadAtMost(r.HttpResponse.Body, limit)
}

`

// embeddedField is the name an embedded type is reached by: its own, without
// the package a tag's package qualifies it with.
func embeddedField(typ string) string {
	if _, name, ok := strings.Cut(typ, "."); ok {
		return name
	}

	return typ
}

// checkEmbedded refuses a struct answer whose own field would hide the
// response's, or whose name the response already uses, since Go would pick
// the response's silently.
func (g *gen) checkEmbedded(o *definitions.Operation) {
	name := o.Response.Type.ReferenceName
	if name == "Answer" || name == "HttpResponse" {
		g.clashes = append(g.clashes, fmt.Sprintf("the model %s is answered by %s, whose response has a field by that name: rename it with a workaround", name, o.Name))
	}
	if m := g.models[name]; m != nil {
		for i := range m.Fields {
			if f := m.Fields[i].Name; f == "Answer" || f == "HttpResponse" || f == "Answered" || f == "Record" {
				g.clashes = append(g.clashes, fmt.Sprintf("%s.%s would be hidden by the field of the same name on %s's response, which embeds the model: rename it with a workaround", name, f, o.Name))
			}
		}
	}
}

// optionType is how the options struct holds an option: a pointer for a
// boolean or a number, so false and 0 can be sent (a series' specials are
// season 0, a backdrop is image 0), and for text the document says is sent
// empty; the plain type for the rest, whose zero value is not sent.
func (g *gen) optionType(opt definitions.Option) string {
	// an option that goes out as 1 or 0 is still a plain yes or no to the caller
	if opt.Type.Type == definitions.Flag {
		return "*bool"
	}
	if pointed(&opt) {
		return "*" + g.goType(opt.Type)
	}

	return g.goType(opt.Type)
}

// pointed reports whether the options struct holds an option by pointer.
func pointed(opt *definitions.Option) bool {
	switch opt.Type.Type {
	case definitions.Boolean, definitions.Flag, definitions.Integer, definitions.Integer64, definitions.Float, definitions.Double:
		return true
	default:
		return opt.SendEmpty
	}
}

// shared is the options of o that from has too, of the same type, so a copy can carry them; an option of the same name and another type
// is an error, since copying it would not build.
func (g *gen) shared(o, from *definitions.Operation) ([]definitions.Option, error) {
	var out []definitions.Option
	for _, opt := range o.Options {
		for _, src := range from.Options {
			if src.Field != opt.Field {
				continue
			}
			if g.optionType(src) != g.optionType(opt) {
				return nil, fmt.Errorf("OptionsFrom makes %s's options from %s's, but %s is %s in one and %s in the other", o.Name, from.Name, opt.Field, g.optionType(opt), g.optionType(src))
			}
			out = append(out, opt)
		}
	}

	return out, nil
}

// checkOptionsFrom checks each pair the config's OptionsFrom names is two operations that take options and share at least one.
func (g *gen) checkOptionsFrom() error {
	for _, name := range slices.Sorted(maps.Keys(g.opts.OptionsFrom)) {
		o, from := g.operationNamed(name), g.operationNamed(g.opts.OptionsFrom[name])
		switch {
		case o == nil:
			return fmt.Errorf("OptionsFrom names %s, an operation the document does not have", name)
		case from == nil:
			return fmt.Errorf("OptionsFrom makes %s's options from %s, an operation the document does not have", name, g.opts.OptionsFrom[name])
		case len(o.Options) == 0 || len(from.Options) == 0:
			return fmt.Errorf("OptionsFrom names %s from %s, and one of them takes no options", name, from.Name)
		}
		shared, err := g.shared(o, from)
		if err != nil {
			return err
		}
		if len(shared) == 0 {
			return fmt.Errorf("OptionsFrom names %s from %s, which share no options", name, from.Name)
		}
	}

	return nil
}

// writeOptionsFrom writes, for an operation the config's OptionsFrom names, the method on the other's options that makes its own.
func (g *gen) writeOptionsFrom(b *strings.Builder, o *definitions.Operation) {
	name, ok := g.opts.OptionsFrom[o.Name]
	if !ok {
		return
	}
	from := g.operationNamed(name)
	shared, _ := g.shared(o, from) // checked when the generator was made

	fmt.Fprintf(b, "// For%[1]s is the options of %[2]s as %[1]s takes them: each option the two share.\n", o.Name, from.Name)
	fmt.Fprintf(b, "func (o %sOptions) For%s() %sOptions {\n\treturn %sOptions{\n", from.Name, o.Name, o.Name, o.Name)
	for _, opt := range shared {
		fmt.Fprintf(b, "\t\t%s: o.%s,\n", opt.Field, opt.Field)
	}
	b.WriteString("\t}\n}\n\n")
}

func (g *gen) writeOptions(b *strings.Builder, o *definitions.Operation, optionsType string) {
	holds := "query and header parameters"
	if uploads(o) {
		holds = "parameters and upload parts"
	}
	fmt.Fprintf(b, "// %s holds the %s of %s.\n", optionsType, holds, o.Name)
	fmt.Fprintf(b, "type %s struct {\n", optionsType)
	for i, opt := range o.Options {
		doc := opt.Description
		if opt.Deprecated {
			doc = strings.TrimSpace(doc + "\n\nDeprecated: the document marks this parameter deprecated.")
		}
		if i > 0 && doc != "" {
			b.WriteString("\n")
		}
		b.WriteString(comment("\t", doc))
		fmt.Fprintf(b, "\t%s %s\n", opt.Field, g.optionType(opt))
	}
	b.WriteString("}\n\n")

	places := []struct{ where, method, typ string }{
		{definitions.InHeader, "ToHeaders", "Headers"},
		{definitions.InQuery, "ToQuery", "QueryParams"},
	}
	if slices.ContainsFunc(o.Options, func(opt definitions.Option) bool { return opt.In == definitions.InForm }) {
		places = append(places, struct{ where, method, typ string }{definitions.InForm, "ToForm", "QueryParams"})
	}
	if uploads(o) {
		places = append(places, struct{ where, method, typ string }{definitions.InMultipart, "ToMultipart", "Parts"})
	}
	for _, in := range places {
		var set strings.Builder
		for _, opt := range o.Options {
			if opt.In == in.where {
				set.WriteString(g.appendOption(o, opt))
			}
		}
		what := strings.ToLower(in.where) + " parameters"
		if in.where == definitions.InMultipart {
			what = "upload parts"
		}
		fmt.Fprintf(b, "// %s returns the %s the options set.\n", in.method, what)
		if set.Len() == 0 {
			// no option of this kind: nothing to build up
			fmt.Fprintf(b, "func (o %s) %s() *client.%s {\n\treturn &client.%s{}\n}\n\n", optionsType, in.method, in.typ, in.typ)

			continue
		}
		fmt.Fprintf(b, "func (o %s) %s() *client.%s {\n\tout := client.%s{}\n", optionsType, in.method, in.typ, in.typ)
		b.WriteString(set.String())
		b.WriteString("\treturn &out\n}\n\n")
	}
	g.writeOptionsByName(b, o, optionsType)
}

// writeOptionsByName writes, for a service that asks for options by name, the two methods that set an options struct from names and
// text: Names, and With.
func (g *gen) writeOptionsByName(b *strings.Builder, o *definitions.Operation, optionsType string) {
	if !g.opts.OptionsByName {
		return
	}
	named := g.byName(o)

	fmt.Fprintf(b, "// Names are the names %s sends its options by, those With can set from text, in order.\n", o.Name)
	if len(named) == 0 {
		fmt.Fprintf(b, "func (o %s) Names() []string {\n\treturn nil\n}\n\n", optionsType)
		fmt.Fprintf(b, "// With sets none of the options of %s, since text can set none of them.\n", o.Name)
		fmt.Fprintf(b, "func (o %s) With(name, _ string) (%s, error) {\n\treturn o, fmt.Errorf(\"%s takes no option %%s that text can set\", name)\n}\n\n", optionsType, optionsType, o.Name)

		return
	}
	names := make([]string, len(named))
	for i, opt := range named {
		names[i] = strconv.Quote(opt.Name)
	}
	fmt.Fprintf(b, "func (o %s) Names() []string {\n\treturn []string{%s}\n}\n\n", optionsType, strings.Join(names, ", "))

	b.WriteString("// With is the options with the one sent as name set from text: a number, or true or false, as written, and a list as its\n")
	b.WriteString("// values comma separated. Empty text sets nothing, but for text the server reads empty. A name With does not take, or text\n")
	b.WriteString("// that does not fit, is an error.\n")
	fmt.Fprintf(b, "func (o %s) With(name, text string) (%s, error) {\n", optionsType, optionsType)
	if len(named) == 1 {
		fmt.Fprintf(b, "\tif name == %q {\n%s", named[0].Name, g.setFromText(named[0]))
	} else {
		b.WriteString("\tswitch name {\n")
		for _, opt := range named {
			fmt.Fprintf(b, "\tcase %q:\n%s", opt.Name, g.setFromText(opt))
		}
	}
	fmt.Fprintf(b, "\t}\n\n\treturn o, fmt.Errorf(\"%s takes no option %%s that text can set\", name)\n}\n\n", o.Name)
}

// byName are the options text can set, one for each name they are sent by, in the order of their names: a joined list is sent under
// its string's name, and the first of the two is the one set.
func (g *gen) byName(o *definitions.Operation) []definitions.Option {
	var out []definitions.Option
	for _, opt := range o.Options {
		if g.setFromText(opt) != "" && !slices.ContainsFunc(out, func(have definitions.Option) bool { return have.Name == opt.Name }) {
			out = append(out, opt)
		}
	}
	slices.SortFunc(out, func(a, b definitions.Option) int { return strings.Compare(a.Name, b.Name) })

	return out
}

// setFromText is the statements, as Go source, that set one option from the text With was given, and "" for an option text cannot
// set: a dictionary, a date, a file.
func (g *gen) setFromText(opt definitions.Option) string {
	field := "o." + opt.Field
	text := func(typ string) string {
		value := "text"
		if typ != "" {
			value = typ + "(text)"
		}

		return fmt.Sprintf("\t\tif text != \"\" {\n\t\t\t%s = %s\n\t\t}\n\n\t\treturn o, nil\n", field, value)
	}

	switch t := opt.Type; t.Type {
	case definitions.String:
		if opt.SendEmpty {
			return "\t\t" + field + " = &text\n\n\t\treturn o, nil\n"
		}

		return text("")
	case definitions.Boolean, definitions.Flag:
		return "\t\treturn o, client.SetBool(&" + field + ", name, text)\n"
	case definitions.Integer, definitions.Integer64, definitions.Float, definitions.Double:
		return "\t\treturn o, client.SetNumber(&" + field + ", name, text)\n"
	case definitions.Reference:
		return text(g.goType(t))
	case definitions.ID:
		if g.idBase(t.ReferenceName) == definitions.String {
			return text(g.goType(t))
		}

		return "\t\treturn o, client.SetWhole(&" + field + ", name, text)\n"
	case definitions.List:
		switch item := *t.NestedItem; {
		case item.Type == definitions.String, item.Type == definitions.Reference, item.Type == definitions.ID && g.idBase(item.ReferenceName) == definitions.String:
			return "\t\tclient.SetTexts(&" + field + ", text)\n\n\t\treturn o, nil\n"
		case item.Type == definitions.Integer, item.Type == definitions.Integer64, item.Type == definitions.ID:
			return "\t\treturn o, client.SetWholes(&" + field + ", name, text)\n"
		}
	default:
	}

	return ""
}

// appendOption renders the statement that adds one option when it is set. A
// list goes comma-separated or as one parameter per element, as the
// document says; a date goes in the layout the service's own file picks for
// the parameter, when it has one to ask.
func (g *gen) appendOption(o *definitions.Operation, opt definitions.Option) string {
	field := "o." + opt.Field
	if opt.SendEmpty {
		return fmt.Sprintf("\tif %s != nil {\n\t\tout.Append(%q, *%s)\n\t}\n", field, opt.Name, field)
	}

	var cond, value string
	switch t := opt.Type; t.Type {
	case definitions.FilePart:
		return fmt.Sprintf("\tif %s.Content != nil {\n\t\tout.AppendFile(%q, %s)\n\t}\n", field, opt.Name, field)
	case definitions.Boolean:
		cond, value = field+" != nil", "strconv.FormatBool(*"+field+")"
	case definitions.Flag:
		cond, value = field+" != nil", "client.OneOrZero(*"+field+")"
	case definitions.Integer:
		cond, value = field+" != nil", "strconv.Itoa(*"+field+")"
	case definitions.Integer64:
		cond, value = field+" != nil", "strconv.FormatInt(*"+field+", 10)"
	case definitions.Float:
		cond, value = field+" != nil", "strconv.FormatFloat(float64(*"+field+"), 'f', -1, 32)"
	case definitions.Double:
		cond, value = field+" != nil", "strconv.FormatFloat(*"+field+", 'f', -1, 64)"
	case definitions.List:
		if !opt.CommaSeparated {
			item := "v"
			switch t.NestedItem.Type {
			case definitions.Integer:
				item = "strconv.Itoa(v)"
			case definitions.Integer64:
				item = "strconv.FormatInt(v, 10)"
			case definitions.Reference:
				item = "string(v)"
			case definitions.ID:
				item = g.idText(t.NestedItem.ReferenceName, "v")
			default:
			}
			return fmt.Sprintf("\tfor _, v := range %s {\n\t\tout.Append(%q, %s)\n\t}\n", field, opt.Name, item)
		}
		cond, value = "len("+field+") > 0", "client.CSV("+field+")"
		if t.NestedItem.Type == definitions.ID || t.NestedItem.Type == definitions.Reference {
			// a list of a named type, an id or an enum: joined by its text
			value = "client.Joined(" + field + ")"
		}
	case definitions.Dictionary:
		if opt.DeepObject {
			return fmt.Sprintf("\tfor _, kv := range client.DeepObject(%q, %s) {\n\t\tout.Append(kv[0], kv[1])\n\t}\n", opt.Name, field)
		}
		cond, value = "len("+field+") > 0", "client.JSONObject("+field+")"
	case definitions.Reference:
		cond, value = field+` != ""`, "string("+field+")"
	case definitions.DateTime, definitions.Date:
		cond, value = "!"+field+".IsZero()", field+g.dateAs(o, opt.Name)
	case definitions.UnixSeconds, definitions.UnixMillis, definitions.UnixFloat:
		cond, value = "!"+field+".IsZero()", field+".String()"
	case definitions.ID:
		cond, value = g.idCondition(t.ReferenceName, field), g.idText(t.ReferenceName, field)
	default:
		cond, value = field+` != ""`, field
	}

	return fmt.Sprintf("\tif %s {\n\t\tout.Append(%q, %s)\n\t}\n", cond, opt.Name, value)
}

// uploads reports whether an operation takes an upload: a multipart body whose parts are its options.
func uploads(o *definitions.Operation) bool {
	return slices.ContainsFunc(o.Options, func(opt definitions.Option) bool { return opt.In == definitions.InMultipart })
}

// pathExpression renders the path with each placeholder filled from its
// escaped argument, the pieces joined with +.
func (g *gen) pathExpression(o *definitions.Operation) string {
	if len(o.PathParameters) == 0 {
		return strconv.Quote(o.Path)
	}
	byName := map[string]definitions.PathParameter{}
	for _, p := range o.PathParameters {
		byName[p.Name] = p
	}
	var parts []string
	rest := o.Path
	for rest != "" {
		open := strings.IndexByte(rest, '{')
		closeIdx := strings.IndexByte(rest, '}')
		if open < 0 || closeIdx < open {
			parts = append(parts, strconv.Quote(rest))
			break
		}
		if open > 0 {
			parts = append(parts, strconv.Quote(rest[:open]))
		}
		p := byName[rest[open+1:closeIdx]]
		switch p.Type.Type {
		case definitions.Integer:
			parts = append(parts, "strconv.Itoa("+p.Argument+")")
		case definitions.Integer64:
			parts = append(parts, "strconv.FormatInt("+p.Argument+", 10)")
		case definitions.Double:
			parts = append(parts, "strconv.FormatFloat("+p.Argument+", 'f', -1, 64)")
		case definitions.Reference:
			parts = append(parts, "url.PathEscape(string("+p.Argument+"))")
		case definitions.DateTime, definitions.Date:
			parts = append(parts, "url.PathEscape("+p.Argument+g.dateAs(o, p.Name)+")")
		case definitions.UnixSeconds, definitions.UnixMillis, definitions.UnixFloat:
			parts = append(parts, p.Argument+".String()")
		case definitions.ID:
			parts = append(parts, "url.PathEscape("+g.idText(p.Type.ReferenceName, p.Argument)+")")
		default:
			escape := "url.PathEscape("
			if p.RestOfPath {
				escape = "client.EscapePath("
			}
			parts = append(parts, escape+p.Argument+")")
		}
		rest = rest[closeIdx+1:]
	}

	return strings.Join(parts, " + ")
}

// signature joins a method's parameters, writing neighbours of one type together (id, index string) as gofmt's readers and
// gocritic's paramTypeCombine expect.
func signature(params ...string) string {
	var out []string
	for _, p := range params {
		cut := strings.LastIndex(p, " ")
		name, typ := p[:cut], p[cut+1:]
		if n := len(out); n > 0 {
			if prevCut := strings.LastIndex(out[n-1], " "); out[n-1][prevCut+1:] == typ && !strings.HasPrefix(typ, "...") {
				out[n-1] = out[n-1][:prevCut] + ", " + name + " " + typ
				continue
			}
		}
		out = append(out, p)
	}

	return strings.Join(out, ", ")
}

// arguments renders the method's parameters after ctx, and the call that
// passes them on.
func (g *gen) arguments(o *definitions.Operation, optionsType string) (params, call []string) {
	for _, p := range o.PathParameters {
		params = append(params, p.Argument+" "+g.goType(p.Type))
		call = append(call, p.Argument)
	}
	if o.Request != nil {
		if o.Request.Type.Type == definitions.RawFile {
			params = append(params, "input io.Reader", "contentType string")
			call = append(call, "input", "contentType")
		} else {
			params = append(params, "input "+g.goType(o.Request.Type))
			call = append(call, "input")
		}
	}
	switch {
	case g.inline(o):
		opt := &o.Options[0]
		if opt.Required {
			params = append(params, g.inlineArgument(o)+" "+g.goType(opt.Type))
		} else {
			params = append(params, g.inlineArgument(o)+" ..."+g.inlineType(opt))
		}
		call = append(call, "option")
	case g.optional(o):
		params = append(params, "options ..."+optionsType)
		call = append(call, "option")
	case len(o.Options) > 0:
		params = append(params, "options "+optionsType)
		call = append(call, "options")
	}

	return params, call
}

// inline reports whether an operation's one option is taken as an argument in
// place of the struct (Options.InlineSingleOptions): GetMovieLookup(ctx, term). A
// list's pager sets the page options itself, so a list keeps its struct.
func (g *gen) inline(o *definitions.Operation) bool {
	return g.opts.InlineSingleOptions && len(o.Options) == 1 && o.Pageable == nil
}

// inlineType is the argument's type: the option's own, without the pointer
// the struct holds a boolean or a number by, since an argument left out is
// what the pointer's nil said; an optional list is taken as its elements,
// a required one as the slice.
func (g *gen) inlineType(opt *definitions.Option) string {
	switch opt.Type.Type {
	case definitions.List:
		return g.goType(*opt.Type.NestedItem)
	case definitions.Flag:
		// sent as 1 or 0, and still a plain yes or no to the caller
		return "bool"
	default:
	}

	return g.goType(opt.Type)
}

// localNames are the names a method body uses and the packages it imports,
// which an inlined option's argument keeps clear of.
var localNames = map[string]bool{"ctx": true, "input": true, "contentType": true, "opts": true, "req": true, "resp": true, "result": true, "err": true, "option": true, "options": true, "model": true, "c": true, "client": true, "context": true, "fmt": true, "http": true, "io": true, "url": true, "strconv": true, "strings": true, "json": true, "errors": true}

// inlineArgument names the argument of an inlined option: the field's name
// lower-cased at the front (Term: term), kept clear of the body's own names,
// the packages it uses, Go's keywords and the path parameters by a suffix
// (Type: typeOption, Url: urlOption).
func (g *gen) inlineArgument(o *definitions.Operation) string {
	field := o.Options[0].Field
	first, size := utf8.DecodeRuneInString(field)
	name := string(unicode.ToLower(first)) + field[size:]
	if localNames[name] || name == g.qual || name == g.svc.Package || token.IsKeyword(name) || slices.ContainsFunc(o.PathParameters, func(p definitions.PathParameter) bool { return p.Argument == name }) {
		name += "Option"
	}

	return name
}

// optional reports whether an operation's options may all be left out, so
// that a call can leave the struct out altogether: GetSessions(ctx).
func (g *gen) optional(o *definitions.Operation) bool {
	return len(o.Options) > 0 && !g.inline(o) && !slices.ContainsFunc(o.Options, func(p definitions.Option) bool { return p.Required })
}

// optionsVar is the name the body reads the options by: the one struct a
// variadic call was given, the struct built from an inlined argument, or the
// parameter itself.
func (g *gen) optionsVar(o *definitions.Operation) string {
	if g.optional(o) || g.inline(o) {
		return "option"
	}

	return "options"
}

// writeOptionsPrelude builds the options the body sends: the one struct a
// variadic call was given, or the struct an inlined argument fills, refusing
// more than one before any request is made.
func (g *gen) writeOptionsPrelude(b *strings.Builder, o *definitions.Operation, method, optionsType string) {
	g.writeOptionsPreludeFailing(b, o, method, optionsType, func(expr string) string { return "return result, " + expr })
}

// writeOptionsPreludeFailing is writeOptionsPrelude with fail saying how a
// refusal is returned: assigned to err in a method, yielded in a pager.
func (g *gen) writeOptionsPreludeFailing(b *strings.Builder, o *definitions.Operation, method, optionsType string, fail func(expr string) string) {
	switch {
	case g.inline(o):
		opt := &o.Options[0]
		arg := g.inlineArgument(o)
		fmt.Fprintf(b, "\tvar option %s\n", optionsType)
		switch {
		case opt.Required:
			fmt.Fprintf(b, "\toption.%s = %s\n\n", opt.Field, held(opt, arg))
		case opt.Type.Type == definitions.List:
			fmt.Fprintf(b, "\tif len(%s) > 0 {\n\t\toption.%s = %s\n\t}\n\n", arg, opt.Field, arg)
		default:
			fmt.Fprintf(b, "\tif len(%s) > 1 {\n\t\t%s\n\t}\n", arg, fail(fmt.Sprintf("fmt.Errorf(\"at most one %s for %s, not %%d\", len(%s))", arg, method, arg)))
			fmt.Fprintf(b, "\tif len(%s) == 1 {\n\t\toption.%s = %s\n\t}\n\n", arg, opt.Field, held(opt, arg+"[0]"))
		}
	case g.optional(o):
		fmt.Fprintf(b, "\tif len(options) > 1 {\n\t\t%s\n\t}\n", fail(fmt.Sprintf("fmt.Errorf(\"at most one options struct for %s, not %%d\", len(options))", method)))
		fmt.Fprintf(b, "\tvar option %s\n\tif len(options) == 1 {\n\t\toption = options[0]\n\t}\n\n", optionsType)
	}
}

// writeCommandMethods writes what a command set adds: on the operation that queues, WaitForCommand; on each command's own
// operation, the AndWait form that queues it and waits.
func (g *gen) writeCommandMethods(b *strings.Builder, o *definitions.Operation) {
	switch {
	case o.Commands != nil:
		g.writeWaitForCommand(b, o)
	case o.Command != "":
		g.writeAndWait(b, o)
	}
}

// writeWaitForCommand writes the poll of a queued command until the server says it finished.
func (g *gen) writeWaitForCommand(b *strings.Builder, o *definitions.Operation) {
	set := o.Commands
	get := g.operationNamed(set.Get)
	if get == nil || get.Response == nil || len(get.PathParameters) != 1 {
		return
	}
	g.declare("Client.WaitForCommand", "operation "+o.Name)
	answer := get.Response.Type.ReferenceName
	message := g.fieldFor(answer, "message")
	b.WriteString("\n// CommandPoll is how often WaitForCommand asks after a command.\nvar CommandPoll = 2 * time.Second\n\n")
	fmt.Fprintf(b, "// WaitForCommand asks after the command every CommandPoll until the server says it finished (%s), or ctx ends, or wait\n", strings.Join(set.Finished, ", "))
	b.WriteString("// runs out, and answers it as it stands: a command that failed is an error carrying what the server said, wrapping\n// client.ErrCommandFailed, and one still running when wait ran out wraps client.ErrCommandRunning, for a caller that takes\n// that as an answer. For a command queued by its own method, <Name>AndWait does both at once.\n")
	fmt.Fprintf(b, "func (c Client) WaitForCommand(ctx context.Context, id %s, wait time.Duration) (result %s, err error) {\n", g.goType(get.PathParameters[0].Type), g.typeName(get.Name+"Response"))
	b.WriteString("\tdeadline := time.Now().Add(wait)\n\tfor {\n")
	fmt.Fprintf(b, "\t\tresult, err = c.%s(ctx, id)\n\t\tif err != nil || result.Answer == nil {\n\t\t\treturn result, err\n\t\t}\n", get.Name)
	fmt.Fprintf(b, "\t\tstatus := %s\n", g.asText(answer, g.fieldFor(answer, set.Status)))
	if len(set.Failed) > 0 {
		// what the server said of it: its message, and its exception where the answer has one, since a server may put the useful part there
		var parts []string
		if message != "" {
			parts = append(parts, g.asText(answer, message))
		}
		if exception := g.fieldFor(answer, "exception"); exception != "" {
			parts = append(parts, g.asText(answer, exception))
		}
		said := `""`
		switch len(parts) {
		case 1:
			said = parts[0]
		case 2:
			said = "strings.TrimSpace(" + parts[0] + " + \" \" + " + parts[1] + ")"
		}
		format, args := "the command %v %s: %s: %w", "id, status, "+said
		if name := g.fieldFor(answer, "name"); name != "" {
			format, args = "the command %v %s %s: %s: %w", "id, "+g.asText(answer, name)+", status, "+said
		}
		fmt.Fprintf(b, "\t\tif slices.Contains(%s, status) {\n\t\t\treturn result, fmt.Errorf(%q, %s, client.ErrCommandFailed)\n\t\t}\n", goStrings(set.Failed), format, args)
	}
	fmt.Fprintf(b, "\t\tif slices.Contains(%s, status) {\n\t\t\treturn result, nil\n\t\t}\n", goStrings(set.Finished))
	b.WriteString("\t\tif time.Now().After(deadline) {\n\t\t\treturn result, fmt.Errorf(\"the command %v is still %s after %s: %w\", id, status, wait, client.ErrCommandRunning)\n\t\t}\n")
	b.WriteString("\t\tselect {\n\t\tcase <-ctx.Done():\n\t\t\treturn result, ctx.Err()\n\t\tcase <-time.After(CommandPoll):\n\t\t}\n\t}\n}\n")
}

// asText is the expression reading a model's field as a string: the field itself when it is one, converted when it is an enum or
// another type of string.
func (g *gen) asText(model, field string) string {
	expr, held := g.valueOf("result.Answer", model, field)
	if held == "string" {
		return expr
	}

	return "string(" + expr + ")"
}

// valueOf is the expression reading a model's field off a record, and the Go type it reads as: the field itself, or the value
// inside one that may be null; the type is "" when the model has no such field.
func (g *gen) valueOf(record, model, field string) (expr, held string) {
	expr = record + "." + field
	m := g.models[model]
	if m == nil {
		return expr, ""
	}
	for i := range m.Fields {
		f := &m.Fields[i]
		switch {
		case f.Name != field:
		case f.SendsNull:
			return expr + ".Value()", g.goType(f.Type)
		default:
			return expr, g.fieldType(m, f)
		}
	}

	return expr, ""
}

// writeAndWait writes a command's AndWait: queued by its own method, then waited for.
func (g *gen) writeAndWait(b *strings.Builder, o *definitions.Operation) {
	queue := g.queueing(o)
	if queue == nil {
		return
	}
	get := g.operationNamed(queue.Commands.Get)
	if get == nil || len(get.PathParameters) != 1 || o.Response == nil {
		return
	}
	method := o.Name + "AndWait"
	g.declare("Client."+method, "operation "+o.Name)
	fmt.Fprintf(b, "\n// %s queues the %s command and waits for it as WaitForCommand does, answering it as it stands.\n", method, o.Command)
	fmt.Fprintf(b, "func (c Client) %s(ctx context.Context, input %s, wait time.Duration) (result %s, err error) {\n", method, g.goType(o.Request.Type), g.typeName(get.Name+"Response"))
	fmt.Fprintf(b, "\tqueued, err := c.%s(ctx, input)\n\tif err != nil {\n\t\treturn result, err\n\t}\n", o.Name)
	fmt.Fprintf(b, "\tif queued.Answer == nil {\n\t\treturn result, errors.New(\"no command to wait for answered by %s\")\n\t}\n\n", o.Name)
	// the id as the poll takes it, converted only when the answer holds it as something else
	idType := g.goType(get.PathParameters[0].Type)
	id, held := g.valueOf("queued.Answer", o.Response.Type.ReferenceName, g.fieldFor(o.Response.Type.ReferenceName, "id"))
	if held != idType {
		id = idType + "(" + id + ")"
	}
	fmt.Fprintf(b, "\treturn c.WaitForCommand(ctx, %s, wait)\n}\n", id)
}

// queueing is the operation that queues a command's operation: the same method and path, holding the command set.
func (g *gen) queueing(o *definitions.Operation) *definitions.Operation {
	for _, q := range g.svc.Operations() {
		if q.Commands != nil && q.Method == o.Method && q.Path == o.Path {
			return q
		}
	}

	return nil
}

// operationNamed is the operation with the Go name, or nil.
func (g *gen) operationNamed(name string) *definitions.Operation {
	for _, o := range g.svc.Operations() {
		if o.Name == name {
			return o
		}
	}

	return nil
}

// fieldFor is the Go field a model holds a JSON name in, or "" for none.
func (g *gen) fieldFor(model, jsonName string) string {
	m := g.models[model]
	if m == nil {
		return ""
	}
	for i := range m.Fields {
		if strings.EqualFold(m.Fields[i].JSONName, jsonName) {
			return m.Fields[i].Name
		}
	}

	return ""
}

// goStrings is a []string literal.
func goStrings(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, strconv.Quote(v))
	}

	return "[]string{" + strings.Join(quoted, ", ") + "}"
}

// writeShapeChecks refuses a path parameter or an option that is an id of a kind with a shape and has not got it, before any request.
func (g *gen) writeShapeChecks(b *strings.Builder, o *definitions.Operation) {
	wrote := false
	for i := range o.PathParameters {
		p := &o.PathParameters[i]
		if p.Type.Type == definitions.ID && g.idShape(p.Type.ReferenceName) != "" {
			fmt.Fprintf(b, "\tif err := %s.Check(); err != nil {\n\t\treturn result, err\n\t}\n", p.Argument)
			wrote = true
		}
	}
	ov := g.optionsVar(o)
	for i := range o.Options {
		opt := &o.Options[i]
		field := ov + "." + opt.Field
		switch {
		case opt.Type.Type == definitions.ID && g.idShape(opt.Type.ReferenceName) != "":
			fmt.Fprintf(b, "\tif %s {\n\t\tif err := %s.Check(); err != nil {\n\t\t\treturn result, err\n\t\t}\n\t}\n", g.idCondition(opt.Type.ReferenceName, field), field)
			wrote = true
		case opt.Type.Type == definitions.List && opt.Type.NestedItem != nil && opt.Type.NestedItem.Type == definitions.ID && g.idShape(opt.Type.NestedItem.ReferenceName) != "":
			fmt.Fprintf(b, "\tfor _, id := range %s {\n\t\tif err := id.Check(); err != nil {\n\t\t\treturn result, err\n\t\t}\n\t}\n", field)
			wrote = true
		}
	}
	if wrote {
		b.WriteString("\n")
	}
}

// held is the expression the options struct holds an argument's value by: its
// address for a boolean or a number, the value for the rest (see optionType).
func held(opt *definitions.Option, expr string) string {
	if pointed(opt) {
		return "&" + expr
	}

	return expr
}

var httpMethods = map[string]string{
	"GET": "http.MethodGet", "POST": "http.MethodPost", "PUT": "http.MethodPut", "DELETE": "http.MethodDelete", "PATCH": "http.MethodPatch",
}

// statusNames are the net/http constants whose names are not their status text run together.
var statusNames = map[int]string{
	http.StatusNonAuthoritativeInfo: "http.StatusNonAuthoritativeInfo", http.StatusProxyAuthRequired: "http.StatusProxyAuthRequired", http.StatusTeapot: "http.StatusTeapot",
}

// statusName is the net/http constant for a status code, as Go source, or the number for one the package does not name.
func statusName(code int) string {
	if name, ok := statusNames[code]; ok {
		return name
	}
	text := http.StatusText(code)
	if text == "" {
		return strconv.Itoa(code)
	}

	return "http.Status" + strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}

		return -1
	}, text)
}

func (g *gen) writeMethod(b *strings.Builder, o *definitions.Operation, responseType, optionsType string) {
	g.declare("Client."+o.Name, "operation "+o.Name)
	params, _ := g.arguments(o, optionsType)

	fmt.Fprintf(b, "// %s calls %s %s.", o.Name, o.Method, o.Path)
	if s := firstSentence(o.Description); s != "" {
		b.WriteString(" " + s)
	}
	b.WriteString("\n")
	if o.Request != nil && o.Request.Type.Type == definitions.RawFile {
		if strings.Contains(o.Request.ContentType, "*") {
			fmt.Fprintf(b, "//\n// input is sent as contentType, which must name a concrete type: the\n// operation takes %s.\n", o.Request.ContentType)
		} else {
			fmt.Fprintf(b, "//\n// input is sent as contentType, or as %s when that is empty.\n", o.Request.ContentType)
		}
	}
	if o.Deprecated {
		b.WriteString("//\n// Deprecated: the document marks this operation deprecated.\n")
	}
	fmt.Fprintf(b, "func (c Client) %s(%s) (result %s, err error) {\n",
		o.Name, signature(append([]string{"ctx context.Context"}, params...)...), responseType)
	g.writeOptionsPrelude(b, o, o.Name, optionsType)
	g.writeShapeChecks(b, o)
	if o.Command != "" {
		// the command's name is the method's to set, so a caller cannot send another command through it
		fmt.Fprintf(b, "\tinput.%s = %q\n\n", g.fieldFor(o.Request.Type.ReferenceName, "name"), o.Command)
	}
	if embedded := g.embedded(o); embedded != "" {
		// a zero record until one is decoded, so a promoted field reads empty rather than panicking
		fmt.Fprintf(b, "\tresult.%s = &%s{}\n", embeddedField(embedded), embedded)
	}

	b.WriteString("\topts := client.RequestOptions{\n")
	if asksFor := o.Response.AsksFor(); asksFor != "" {
		// a server may choose its answer by what it is asked for, so a call asks for what its document says it answers
		fmt.Fprintf(b, "\t\tAccept: %q,\n", asksFor)
	}
	if o.Request != nil {
		fmt.Fprintf(b, "\t\tContentType: %q,\n", o.Request.ContentType)
	}
	b.WriteString("\t\tExpectedStatusCodes: []int{\n")
	for _, code := range o.ExpectedStatusCodes {
		fmt.Fprintf(b, "\t\t\t%s,\n", statusName(code))
	}
	b.WriteString("\t\t},\n")
	fmt.Fprintf(b, "\t\tHTTPMethod: %s,\n", httpMethods[o.Method])
	fmt.Fprintf(b, "\t\tOperation: %q,\n", o.Name)
	if len(o.Options) > 0 {
		fmt.Fprintf(b, "\t\tOptionsObject: %s,\n", g.optionsVar(o))
	}
	fmt.Fprintf(b, "\t\tPath: %s,\n", g.pathExpression(o))
	if o.Response != nil && o.Response.Type.Type == definitions.RawFile {
		b.WriteString("\t\tStreamResponse: true,\n")
	}
	b.WriteString("\t}\n\n")

	b.WriteString("\treq, err := c.Client.NewRequest(ctx, opts)\n\tif err != nil {\n\t\treturn result, err\n\t}\n\n")
	if o.Request != nil {
		if o.Request.Type.Type == definitions.RawFile {
			b.WriteString("\tif err := req.SetBody(input, contentType); err != nil {\n\t\treturn result, err\n\t}\n\n")
		} else {
			b.WriteString("\tif err := req.Marshal(input); err != nil {\n\t\treturn result, err\n\t}\n\n")
		}
	}

	b.WriteString("\tvar resp *client.Response\n\tresp, err = req.Execute(ctx)\n")
	b.WriteString("\tif resp != nil {\n\t\tresult.HttpResponse = resp.Response\n\t}\n")
	b.WriteString("\tif err != nil {\n\t\treturn result, err\n\t}\n\n")

	if typ, pointer := g.responseModel(o); typ != "" {
		if slices.Contains(o.ExpectedStatusCodes, http.StatusNoContent) {
			// a 204 is a null result: no model
			b.WriteString("\tif resp.StatusCode == http.StatusNoContent {\n\t\treturn result, nil\n\t}\n\n")
		}
		switch {
		case o.Response.Text():
			// text is held as it was sent, whatever the server calls it
			b.WriteString("\tvar answer string\n\tresult.Answer = &answer\n")
			b.WriteString("\tif err := resp.Text(result.Answer); err != nil {\n\t\treturn result, err\n\t}\n\n")
		case pointer:
			fmt.Fprintf(b, "\tvar answer %s\n\tresult.Answer = &answer\n", strings.TrimPrefix(typ, "*"))
			b.WriteString("\tif err := resp.Unmarshal(result.Answer); err != nil {\n\t\treturn result, err\n\t}\n")
			if embedded := g.embedded(o); embedded != "" {
				fmt.Fprintf(b, "\tresult.%s = result.Answer\n", embeddedField(embedded))
			}
			b.WriteString("\n")
		default:
			b.WriteString("\tif err := resp.Unmarshal(&result.Answer); err != nil {\n\t\treturn result, err\n\t}\n\n")
		}
	}
	b.WriteString("\treturn result, nil\n}\n")
}

// writeCompleteResult declares the result of a list's pager.
func (g *gen) writeCompleteResult(b *strings.Builder, o *definitions.Operation) {
	resultType := o.Name + "CompleteResult"
	g.declare(resultType, "operation "+o.Name)

	fmt.Fprintf(b, "\n// %s is every result %sComplete loaded.\n", resultType, o.Name)
	fmt.Fprintf(b, "type %s struct {\n\tLatestHttpResponse *http.Response\n\tItems []%s\n}\n\n", resultType, g.goType(o.Pageable.ItemType))
}

// writeCompleteMethod writes a list's pager.
func (g *gen) writeCompleteMethod(b *strings.Builder, o *definitions.Operation, optionsType string) {
	p := o.Pageable
	method := o.Name + "Complete"
	resultType := g.typeName(o.Name + "CompleteResult")
	g.declare("Client."+method, "operation "+o.Name)
	params, call := g.arguments(o, optionsType)

	switch {
	case p.ByPage && p.LimitOption == "":
		fmt.Fprintf(b, "// %s calls %s page by page, from the\n", method, o.Name)
		fmt.Fprintf(b, "// page options.%s names (the first when unset), until every result is loaded.\n", p.StartIndexOption)
		b.WriteString("// The page size is the server's: a page shorter than the first is the last.\n")
	case p.ByPage:
		fmt.Fprintf(b, "// %s calls %s page by page, from the\n", method, o.Name)
		fmt.Fprintf(b, "// page options.%s names (the first when unset), until every result is loaded.\n", p.StartIndexOption)
		fmt.Fprintf(b, "// options.%s is the page size, client.DefaultPageSize when unset.\n", p.LimitOption)
	default:
		fmt.Fprintf(b, "// %s calls %s page by page from options.%s until every\n", method, o.Name, p.StartIndexOption)
		fmt.Fprintf(b, "// result is loaded. options.%s is the page size, client.DefaultPageSize when\n// unset.\n", p.LimitOption)
	}
	fmt.Fprintf(b, "func (c Client) %s(%s) (result %s, err error) {\n", method, signature(append([]string{"ctx context.Context"}, params...)...), resultType)
	g.writeOptionsPrelude(b, o, method, optionsType)
	ov := g.optionsVar(o)
	writePageSetup(b, p, ov, "\t")
	b.WriteString("\tfor {\n")
	fmt.Fprintf(b, "\t\tvar page %s\n", g.typeName(o.Name+"Response"))
	fmt.Fprintf(b, "\t\tpage, err = c.%s(%s)\n", o.Name, strings.Join(append([]string{"ctx"}, call...), ", "))
	b.WriteString("\t\tresult.LatestHttpResponse = page.HttpResponse\n")
	b.WriteString("\t\tif err != nil {\n\t\t\treturn result, fmt.Errorf(\"loading results: %w\", err)\n\t\t}\n")
	fmt.Fprintf(b, "\t\tif %s {\n\t\t\treturn result, nil\n\t\t}\n", pageEmpty(p))
	fmt.Fprintf(b, "\t\tresult.Items = append(result.Items, %s...)\n", pageItems(p))
	writePageEnd(b, p, ov, "\t\t", "len(result.Items)", "return result, nil", g.pageTotal(o))
	b.WriteString("\t}\n}\n")
}

// writeWindowResult declares the result of a list's window, for a service that asks for windows.
func (g *gen) writeWindowResult(b *strings.Builder, o *definitions.Operation) {
	if !g.opts.Windows {
		return
	}
	resultType := o.Name + "WindowResult"
	g.declare(resultType, "operation "+o.Name)

	fmt.Fprintf(b, "\n// %s is one window of the results of %s, and how many there are in all.\n", resultType, o.Name)
	fmt.Fprintf(b, "type %s struct {\n\tLatestHttpResponse *http.Response\n\tItems []%s\n\tTotal int\n}\n\n", resultType, g.goType(o.Pageable.ItemType))
}

// writeWindowMethod writes a list's window, for a service that asks for windows: the results from offset to offset+limit and the list's
// total, read through the base client's WindowByNumber or WindowByIndex, which the method hands each page as it loads one.
func (g *gen) writeWindowMethod(b *strings.Builder, o *definitions.Operation, optionsType string) {
	if !g.opts.Windows {
		return
	}
	p := o.Pageable
	method := o.Name + "Window"
	item := g.goType(p.ItemType)
	g.declare("Client."+method, "operation "+o.Name)
	params, call := g.arguments(o, optionsType)

	// the window goes before the options, under names no path argument has
	offset, limit := "offset", "limit"
	if slices.ContainsFunc(o.PathParameters, func(prm definitions.PathParameter) bool { return prm.Argument == offset || prm.Argument == limit }) {
		offset, limit = "windowOffset", "windowLimit"
	}
	params = slices.Insert(params, len(params)-1, offset+", "+limit+" int")

	fmt.Fprintf(b, "\n// %s loads results %s to %s+%s of %s, counted from 0, and how many there are in\n", method, offset, offset, limit, o.Name)
	b.WriteString("// all, asking only for the pages they are on; the page options are set for it. Where the server gives no total that can be\n")
	b.WriteString("// believed, the list is read from its start and counted.\n")
	fmt.Fprintf(b, "func (c Client) %s(%s) (result %s, err error) {\n", method, signature(append([]string{"ctx context.Context"}, params...)...), g.typeName(o.Name+"WindowResult"))
	g.writeOptionsPrelude(b, o, method, optionsType)
	ov := g.optionsVar(o)

	size := "size"
	if p.LimitOption == "" {
		size = "_"
	}
	if p.ByPage {
		// the size asked for first is the window's, or none where the server fixes its own
		ask := limit
		if p.LimitOption == "" {
			ask = "0"
		}
		fmt.Fprintf(b, "\tresult.Items, result.Total, err = client.WindowByNumber(%s, %s, %d, %s, func(number, %s int) (client.Page[%s], error) {\n", offset, limit, p.First(), ask, size, item)
		fmt.Fprintf(b, "\t\t%s.%s = &number\n", ov, p.StartIndexOption)
	} else {
		fmt.Fprintf(b, "\tresult.Items, result.Total, err = client.WindowByIndex(%s, %s, func(start, %s int) (client.Page[%s], error) {\n", offset, limit, size, item)
		fmt.Fprintf(b, "\t\t%s.%s = &start\n", ov, p.StartIndexOption)
	}
	if p.LimitOption != "" {
		fmt.Fprintf(b, "\t\t%s.%s = &size\n", ov, p.LimitOption)
	}
	fmt.Fprintf(b, "\t\tpage, failed := c.%s(%s)\n", o.Name, strings.Join(append([]string{"ctx"}, call...), ", "))
	b.WriteString("\t\tresult.LatestHttpResponse = page.HttpResponse\n")
	fmt.Fprintf(b, "\t\tif failed != nil {\n\t\t\treturn client.Page[%s]{}, failed\n\t\t}\n", item)

	answer := g.pageTotal(o)
	switch {
	case p.TotalHeader != "" && p.ItemsField == "":
		fmt.Fprintf(b, "\t\ttotal, known := client.HeaderCount(page.HttpResponse, %q)\n\n", p.TotalHeader)
		fmt.Fprintf(b, "\t\treturn client.Page[%s]{Items: page.Answer, Total: total, Known: known}, nil\n", item)
	case p.TotalHeader != "":
		fmt.Fprintf(b, "\t\ttotal, known := client.HeaderCount(page.HttpResponse, %q)\n", p.TotalHeader)
		fmt.Fprintf(b, "\t\tif page.Answer == nil {\n\t\t\treturn client.Page[%s]{Total: total, Known: known}, nil\n\t\t}\n", item)
		if p.TotalField != "" {
			b.WriteString("\t\tif !known {\n\t\t\t// the answer's own total, believed when it covers the page it came with\n")
			fmt.Fprintf(b, "\t\t\ttotal, known = %s, %s >= len(%s)\n\t\t}\n", answer, answer, pageItems(p))
		}
		fmt.Fprintf(b, "\n\t\treturn client.Page[%s]{Items: %s, Total: total, Known: known}, nil\n", item, pageItems(p))
	default:
		fmt.Fprintf(b, "\t\tif page.Answer == nil {\n\t\t\treturn client.Page[%s]{Known: true}, nil\n\t\t}\n\n", item)
		b.WriteString("\t\t// a total is believed when it covers the page it came with (a list may report 0 whatever it holds)\n")
		fmt.Fprintf(b, "\t\treturn client.Page[%s]{Items: %s, Total: %s, Known: %s >= len(%s)}, nil\n", item, pageItems(p), answer, answer, pageItems(p))
	}
	b.WriteString("\t})\n\n\treturn result, err\n}\n")
}

// writeEachMethod writes a list's pager that hands out one result at a time
// as a range-over-func, so that a loop which stops ends the paging.
func (g *gen) writeEachMethod(b *strings.Builder, o *definitions.Operation, optionsType string) {
	p := o.Pageable
	method := o.Name + "Each"
	itemType := g.goType(p.ItemType)
	g.declare("Client."+method, "operation "+o.Name)
	params, call := g.arguments(o, optionsType)

	fmt.Fprintf(b, "\n// %s calls %s page by page as its results are ranged over, so a\n", method, o.Name)
	b.WriteString("// loop that stops ends the paging:\n//\n")
	fmt.Fprintf(b, "//\tfor item, err := range c.%s(ctx) {\n//\t\tif err != nil {\n//\t\t\treturn err\n//\t\t}\n//\t\tif found(item) {\n//\t\t\tbreak\n//\t\t}\n//\t}\n//\n", method)
	fmt.Fprintf(b, "// An error is the last pair handed out, with a zero %s. The pages are asked for as %sComplete asks for them.\n", strings.TrimPrefix(itemType, "*"), o.Name)
	fmt.Fprintf(b, "func (c Client) %s(%s) iter.Seq2[%s, error] {\n", method, signature(append([]string{"ctx context.Context"}, params...)...), itemType)
	fmt.Fprintf(b, "\treturn func(yield func(%s, error) bool) {\n", itemType)
	fmt.Fprintf(b, "\t\tvar zero %s\n", itemType)
	g.writeOptionsPreludeFailing(b, o, method, optionsType, func(expr string) string { return "yield(zero, " + expr + ")\n\t\t\treturn" })
	ov := g.optionsVar(o)
	writePageSetup(b, p, ov, "\t\t")
	if countsLoaded(p) {
		b.WriteString("\t\tloaded := 0\n")
	}
	b.WriteString("\t\tfor {\n")
	fmt.Fprintf(b, "\t\t\tpage, err := c.%s(%s)\n", o.Name, strings.Join(append([]string{"ctx"}, call...), ", "))
	b.WriteString("\t\t\tif err != nil {\n\t\t\t\tyield(zero, fmt.Errorf(\"loading results: %w\", err))\n\t\t\t\treturn\n\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\tif %s {\n\t\t\t\treturn\n\t\t\t}\n", pageEmpty(p))
	fmt.Fprintf(b, "\t\t\tfor i := range %[1]s {\n\t\t\t\tif !yield(%[1]s[i], nil) {\n\t\t\t\t\treturn\n\t\t\t\t}\n\t\t\t}\n", pageItems(p))
	if countsLoaded(p) {
		fmt.Fprintf(b, "\t\t\tloaded += len(%s)\n", pageItems(p))
	}
	writePageEnd(b, p, ov, "\t\t\t", "loaded", "return", g.pageTotal(o))
	b.WriteString("\t\t}\n\t}\n}\n")
}

// writePageSetup writes the page size and the first page a walk starts
// from, into the options the walk sends.
func writePageSetup(b *strings.Builder, p *definitions.Pageable, ov, in string) {
	if p.LimitOption == "" {
		// the server's page size, learnt from the first page
		fmt.Fprintf(b, "%slimit := 0\n", in)
	} else {
		fmt.Fprintf(b, "%[3]slimit := client.DefaultPageSize\n%[3]sif %[2]s.%[1]s != nil && *%[2]s.%[1]s > 0 {\n%[3]s\tlimit = *%[2]s.%[1]s\n%[3]s}\n", p.LimitOption, ov, in)
		fmt.Fprintf(b, "%s%s.%s = &limit\n", in, ov, p.LimitOption)
	}
	if p.LimitOption != "" && (p.TotalHeader != "" || !p.ByPage) {
		// how many the server really answers a page, learnt from the first
		fmt.Fprintf(b, "%ssize := 0\n", in)
	}
	if p.ByPage {
		fmt.Fprintf(b, "%[3]snumber := %[4]d\n%[3]sif %[2]s.%[1]s != nil && *%[2]s.%[1]s > 0 {\n%[3]s\tnumber = *%[2]s.%[1]s\n%[3]s}\n", p.StartIndexOption, ov, in, p.First())
		fmt.Fprintf(b, "%s%s.%s = &number\n", in, ov, p.StartIndexOption)
	} else {
		fmt.Fprintf(b, "%[3]sstart := 0\n%[3]sif %[2]s.%[1]s != nil && *%[2]s.%[1]s > 0 {\n%[3]s\tstart = *%[2]s.%[1]s\n%[3]s}\n", p.StartIndexOption, ov, in)
	}
}

// writePageEnd writes how a walk ends after a page, and moves to the next:
// a short page is the last, and so is reaching the total when the server
// reports one. A server may answer fewer a page than asked for without saying so (UniFi never more than 200), so a first page short
// of both the limit and the total is not the last. loaded is the expression for how many results the walk has
// handed out, which the walk by page number without a page size compares; ret is the return statement that ends the walk, and total
// the answer's own total as an int.
func writePageEnd(b *strings.Builder, p *definitions.Pageable, ov, in, loaded, ret, total string) {
	if p.TotalHeader != "" {
		writeHeaderPageEnd(b, p, ov, in, loaded, ret)

		return
	}

	switch {
	case p.ByPage && p.LimitOption == "":
		fmt.Fprintf(b, "%s// the first page says how long a page is; a shorter one is the last, and\n", in)
		fmt.Fprintf(b, "%s// so is the page that reaches the total, when the server reports one\n", in)
		fmt.Fprintf(b, "%[2]sif limit == 0 {\n%[2]s\tlimit = len(page.Answer.%[1]s)\n%[2]s}\n", p.ItemsField, in)
		fmt.Fprintf(b, "%[3]sif len(page.Answer.%[1]s) < limit || %[2]s > 0 && %[4]s >= %[2]s {\n%[3]s\t%[5]s\n%[3]s}\n", p.ItemsField, total, in, loaded, ret)
		fmt.Fprintf(b, "%snumber++\n", in)
	case p.ByPage:
		fmt.Fprintf(b, "%s// a short page is the last, unless it is the list's first and short of the total: the server then answers fewer a page\n", in)
		fmt.Fprintf(b, "%s// than asked for, and the rest are asked for by that length\n", in)
		fmt.Fprintf(b, "%[3]sif len(page.Answer.%[1]s) < limit {\n%[3]s\tif number != %[4]d || %[2]s <= len(page.Answer.%[1]s) {\n%[3]s\t\t%[5]s\n%[3]s\t}\n%[3]s\tlimit = len(page.Answer.%[1]s)\n%[3]s}\n", p.ItemsField, total, in, p.First(), ret)
		fmt.Fprintf(b, "%s// so is the page that reaches the total, when the server reports one\n", in)
		fmt.Fprintf(b, "%[2]sif %[1]s > 0 && %[3]s*limit >= %[1]s {\n%[2]s\t%[4]s\n%[2]s}\n", total, in, pagesLoaded(p), ret)
		// options holds a pointer to number, so the next call asks for the next page
		fmt.Fprintf(b, "%snumber++\n", in)
	default:
		fmt.Fprintf(b, "%[4]sstart += len(page.Answer.%[1]s)\n%[4]s%[2]s.%[3]s = &start\n", p.ItemsField, ov, p.StartIndexOption, in)
		fmt.Fprintf(b, "%s// the first page says how long a page is, which may be fewer than asked for: a shorter one is the last, and so is\n", in)
		fmt.Fprintf(b, "%s// reaching the total. With no total (a list may report 0 whatever it holds) a page short of the limit is the last.\n", in)
		fmt.Fprintf(b, "%[2]sif size == 0 {\n%[2]s\tsize = len(page.Answer.%[1]s)\n%[2]s}\n", p.ItemsField, in)
		fmt.Fprintf(b, "%[3]sif len(page.Answer.%[1]s) < size || %[2]s > 0 && start >= %[2]s || %[2]s <= 0 && len(page.Answer.%[1]s) < limit {\n%[3]s\t%[4]s\n%[3]s}\n", p.ItemsField, total, in, ret)
	}
}

// pageTotal is the total a list's answer gives, as Go source for an int: a wide count is narrowed, since a walk counts in ints.
func (g *gen) pageTotal(o *definitions.Operation) string {
	p, total := o.Pageable, "page.Answer."+o.Pageable.TotalField
	if m := g.models[o.Response.Type.ReferenceName]; m != nil && slices.ContainsFunc(m.Fields, func(f definitions.Field) bool { return f.Name == p.TotalField && f.Type.Type == definitions.Integer64 }) {
		return "int(" + total + ")"
	}

	return total
}

// pageItems is a page's results as Go source: the list its answer holds, or the answer itself when the list is all of it.
func pageItems(p *definitions.Pageable) string {
	if p.ItemsField == "" {
		return "page.Answer"
	}

	return "page.Answer." + p.ItemsField
}

// pageEmpty is the condition, as Go source, that a page holds no results.
func pageEmpty(p *definitions.Pageable) string {
	if p.ItemsField == "" {
		return "len(page.Answer) == 0"
	}

	return fmt.Sprintf("page.Answer == nil || len(page.Answer.%s) == 0", p.ItemsField)
}

// countsLoaded reports whether a walk that hands results out one at a time counts them: one by page number that learns the page size
// from the first page, or that ends on the total a header gives.
func countsLoaded(p *definitions.Pageable) bool {
	return p.ByPage && (p.LimitOption == "" || p.TotalHeader != "")
}

// writeHeaderPageEnd is writePageEnd for a list whose total comes in a response header. Such a server may answer fewer a page than
// asked for (Forgejo never more than 50), and need not send the header on every list, so the first page says how long a page really
// is: a shorter one is the last, and so is the one that reaches the total. A first page that is itself the last is followed by one empty
// page, which ends the walk.
func writeHeaderPageEnd(b *strings.Builder, p *definitions.Pageable, ov, in, loaded, ret string) {
	items, size := pageItems(p), pageSize(p)
	fmt.Fprintf(b, "%stotal := client.HeaderTotal(page.HttpResponse, %q)\n", in, p.TotalHeader)
	if !p.ByPage {
		fmt.Fprintf(b, "%[4]sstart += len(%[1]s)\n%[4]s%[2]s.%[3]s = &start\n", items, ov, p.StartIndexOption, in)
		loaded = "start"
	}
	fmt.Fprintf(b, "%s// the first page says how long a page is, which may be fewer than asked for;\n", in)
	fmt.Fprintf(b, "%s// a shorter one is the last, and so is the one that reaches the total\n", in)
	fmt.Fprintf(b, "%[2]sif %[3]s == 0 {\n%[2]s\t%[3]s = len(%[1]s)\n%[2]s}\n", items, in, size)
	fmt.Fprintf(b, "%[2]sif len(%[1]s) < %[5]s || total > 0 && %[3]s >= total {\n%[2]s\t%[4]s\n%[2]s}\n", items, in, loaded, ret, size)
	if p.ByPage {
		fmt.Fprintf(b, "%snumber++\n", in)
	}
}

// pageSize names the variable a walk of a list whose total comes in a header keeps the first page's length in: limit where the server
// chooses the page size, since nothing else is held there, and size beside the limit asked for otherwise.
func pageSize(p *definitions.Pageable) string {
	if p.LimitOption == "" {
		return "limit"
	}

	return "size"
}

// pagesLoaded is how many pages a walk by number has loaded once it holds page number, as Go source: the number itself when pages count from 1.
func pagesLoaded(p *definitions.Pageable) string {
	switch first := p.First(); {
	case first == 1:
		return "number"
	case first < 1:
		return fmt.Sprintf("(number+%d)", 1-first)
	default:
		return fmt.Sprintf("(number-%d)", first-1)
	}
}

// dateAs is the call that renders a date for one parameter: in the layout the
// service's own file picks for it when there is one to ask, else the usual.
func (g *gen) dateAs(o *definitions.Operation, parameter string) string {
	if g.opts.ClientService == "" {
		return ".String()"
	}

	return fmt.Sprintf(".As(sendDateAs(%q, %q))", o.Name, parameter)
}

// idCondition is when an id option is sent: when it is not the zero of its
// base, which no server mints as an id.
func (g *gen) idCondition(kind, field string) string {
	if g.idBase(kind) == definitions.String {
		return field + ` != ""`
	}

	return field + " != 0"
}

// idText is an id as a query or a path carries it.
func (g *gen) idText(kind, expr string) string {
	switch g.idBase(kind) {
	case definitions.String:
		return "string(" + expr + ")"
	case definitions.Integer64:
		return "strconv.FormatInt(int64(" + expr + "), 10)"
	default:
		return "strconv.Itoa(int(" + expr + "))"
	}
}
