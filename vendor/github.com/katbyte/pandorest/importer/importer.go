// Package importer turns a vendored OpenAPI document into definitions, the
// way Pandora's importer-rest-api-specs does for Azure: load the document,
// apply the named workarounds for its known bugs, then normalise it into the
// definitions model (Go names, types, status codes, paging, and which tag
// owns each model).
//
// The importer is strict. Anything it cannot normalise faithfully (an
// undeclared path parameter, a GET that does not say what it answers, a
// duplicate operationId) fails the import with every problem listed, and the
// fix is a workaround that documents the bug (see the workarounds package).
package importer

import (
	"fmt"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/config"
	"github.com/katbyte/pandorest/definitions"
	"github.com/katbyte/pandorest/importer/workarounds"
	"github.com/katbyte/pandorest/jsonrpc"
	"github.com/katbyte/pandorest/openapi"
	"github.com/katbyte/pandorest/proxmox"
	"github.com/katbyte/pandorest/shapes"
	"github.com/katbyte/pandorest/swagger"
)

// Import loads a service's document, applies the workarounds among all that
// are for it and returns the definitions. log receives one line per
// workaround applied and per warning.
func Import(cfg config.Service, all []workarounds.Workaround, log func(string)) (*definitions.Service, error) {
	answers, err := seenAnswers(cfg, log)
	if err != nil {
		return nil, err
	}
	spec, err := readDocument(cfg, answers, log)
	if err != nil {
		return nil, err
	}
	applied, err := workarounds.Apply(all, cfg.Name, spec, log)
	if err != nil {
		return nil, err
	}

	// after the workarounds, since one may say an answer is JSON without saying what it holds
	if cfg.Document != config.JSONRPCDocument {
		learnAnswers(spec, answers)
		if cfg.LearnFields {
			learnFields(spec, answers)
		}
	}

	return FromSpec(cfg, spec, applied, log)
}

// LoadDocument reads the service's vendored document as the kind its config says: an OpenAPI document, or a Swagger 2.0 document,
// JSON-RPC method description or Proxmox description read into one, whose notes on what it folded are logged. With LearnAnswers, a JSON-RPC method's untyped answer is what a
// real server was seen to answer; an OpenAPI document's are typed by Import, after the workarounds.
func LoadDocument(cfg config.Service, log func(string)) (*openapi.Spec, error) {
	answers, err := seenAnswers(cfg, log)
	if err != nil {
		return nil, err
	}

	return readDocument(cfg, answers, log)
}

// readDocument is LoadDocument with the answers seen already read.
func readDocument(cfg config.Service, answers shapes.File, log func(string)) (*openapi.Spec, error) {
	var spec *openapi.Spec
	var notes []string
	var err error

	switch cfg.Document {
	case config.JSONRPCDocument:
		spec, notes, err = jsonrpc.LoadWith(cfg.Path(cfg.Spec), cfg.Name, cfg.Version, jsonrpc.Options{Separator: cfg.MethodSeparator, Ungrouped: cfg.Ungrouped, MixedUnions: cfg.MixedUnions, Tuples: cfg.Tuples, IgnoreSpacing: cfg.IgnoreSpacing, Answers: answers})
	case config.ProxmoxDocument:
		spec, notes, err = proxmox.Load(cfg.Path(cfg.Spec), cfg.Name, cfg.Version)
	case config.SwaggerDocument:
		return swagger.Load(cfg.Path(cfg.Spec))
	default:
		return openapi.Load(cfg.Path(cfg.Spec))
	}
	if err != nil {
		return nil, err
	}
	for _, note := range notes {
		if log != nil {
			log(cfg.Name + ": " + note)
		}
	}

	return spec, nil
}

// FromSpec normalises an already patched document.
func FromSpec(cfg config.Service, spec *openapi.Spec, applied []string, log func(string)) (*definitions.Service, error) {
	if log == nil {
		log = func(string) {}
	}
	pagings := cfg.Pagings
	if cfg.Paging != nil {
		pagings = append([]config.Paging{*cfg.Paging}, pagings...)
	}
	for _, paging := range pagings {
		if paging.FirstPage != nil && (!paging.ByPage || *paging.FirstPage < 0) {
			return nil, fmt.Errorf("%s: Paging %s has FirstPage %d, which is 0 or more and needs ByPage", cfg.Name, paging.Start, *paging.FirstPage)
		}
	}
	im := &importer{
		cfg:       cfg,
		spec:      spec,
		log:       log,
		models:    map[string]*definitions.Model{},
		constants: map[string]*definitions.Constant{},
		typeNames: map[string]string{},
		methods:   map[string]bool{},
	}

	im.checkWords()
	im.foldParts()
	im.importSchemas()
	groups := im.importOperations()
	im.checkReads()
	// after the operations, since an answer declared inline is a model only once its operation is read (dockhand's document has no components at all)
	im.keepNull(groups)
	for _, g := range groups {
		for i := range g.Operations {
			im.markPageable(&g.Operations[i])
		}
	}
	im.assignOwners(groups)
	kinds := im.applyIDs(groups)

	if len(im.failures) > 0 {
		slices.Sort(im.failures)
		return nil, fmt.Errorf("%s: %s cannot be imported as it stands (fix each with a workaround):\n  %s",
			cfg.Name, cfg.Spec, strings.Join(im.failures, "\n  "))
	}

	svc := &definitions.Service{
		Name:        cfg.Name,
		Package:     cfg.Package,
		Title:       spec.Info.Title,
		APIVersion:  spec.Info.Version,
		Source:      cfg.Spec,
		Auth:        cfg.Auth,
		Workarounds: applied,
		Dates:       cfg.Dates.Layouts(),
		Days:        cfg.Days.Layouts(),

		DatesKeepUnread: cfg.Dates.KeepUnread,
		DaysKeepUnread:  cfg.Days.KeepUnread,
		IDs:             kinds,
	}
	if svc.Workarounds == nil {
		svc.Workarounds = []string{}
	}
	for _, name := range openapi.SortedKeys(groups) {
		svc.Groups = append(svc.Groups, *groups[name])
	}
	if cfg.SendNull {
		sendNull(svc)
	}
	sendEmptyLists(svc)
	if err := definitions.Validate(svc); err != nil {
		return nil, err
	}

	return svc, nil
}

// importer holds the state of one import.
type importer struct {
	cfg  config.Service
	spec *openapi.Spec
	log  func(string)

	models    map[string]*definitions.Model
	constants map[string]*definitions.Constant
	// typeNames maps every Go type name declared so far to where it came from
	typeNames map[string]string
	failures  []string
	// oneIDTexts is each text parameter named like a list (excludeItemIds) a kind typed as one id, to say so
	oneIDTexts []string
	// methods is each JSON-RPC method of the document, so the config's Reads and NotReads are held to it
	methods map[string]bool
}

// checkWords holds the config's Words to spelling only: a key in lower case,
// and a value that is its key's letters, so a slip in one cannot give a
// method another name altogether.
func (im *importer) checkWords() {
	for seg, word := range im.cfg.Words {
		switch {
		case seg != strings.ToLower(seg):
			im.fail(fmt.Sprintf("the config's Words has the key %q, which is not lower case", seg))
		case !strings.EqualFold(word, seg):
			im.fail(fmt.Sprintf("the config's Words spells %q as %q, which is not the same letters", seg, word))
		}
	}
}

// keepNull marks the fields the service config names in KeepNull, which the
// generator holds as pointers. A field the document no longer has, or that is
// neither a string nor a number that is nullable or sent, fails the import: the config then
// names something the SDK cannot keep, and the entry must go or change.
func (im *importer) keepNull(groups map[string]*definitions.Group) {
	if len(im.cfg.KeepNull) == 0 {
		return
	}
	var operations []*definitions.Operation
	for _, g := range groups {
		for i := range g.Operations {
			operations = append(operations, &g.Operations[i])
		}
	}
	sent := definitions.Sent(im.models, operations)

	for _, name := range im.cfg.KeepNull {
		schema, prop, ok := strings.Cut(name, ".")
		var field *definitions.Field
		var model *definitions.Model
		for _, m := range im.models {
			// by the document's schema name, or by the model's own name for a record the document declares inline and the importer named
			if ok && (m.SchemaName == schema || m.Name == schema) {
				field, model = fieldNamed(m.Fields, prop), m
			}
		}

		// every field of the record that a pointer can keep the null of, its records, maps and lists aside: a list named alone keeps
		// the nulls among its items, which is not the list's own null
		if prop == "*" {
			kept := 0
			for i := 0; model != nil && i < len(model.Fields); i++ {
				f := &model.Fields[i]
				if plain(f.Type) && (!f.Type.Numeric() || f.Nullable || sent[model.Name]) {
					f.KeepsNull = true
					kept++
				}
			}
			if kept == 0 {
				im.fail(fmt.Sprintf("the config's KeepNull names %s, a record the document does not have or with no field a pointer can keep: change or remove the entry", name))
			}

			continue
		}

		switch {
		case field == nil:
			im.fail(fmt.Sprintf("the config's KeepNull names %s, a field the document does not have: change or remove the entry", name))
		case field.Type.Type == definitions.List && field.Type.NestedItem != nil && plain(*field.Type.NestedItem):
			// a list of them holds each by pointer, so a null among its items is kept
			field.KeepsNull = true
		case !plain(field.Type):
			im.fail(fmt.Sprintf("the config's KeepNull names %s, which is %s, not a boolean, a string, a number or a list of them: change or remove the entry", name, field.Type))
		case field.Type.Numeric() && !field.Nullable && !sent[model.Name]:
			// in a record a request sends the pointer is how a 0 goes out, whatever the document says of null
			im.fail(fmt.Sprintf("the config's KeepNull names %s, which the document no longer declares nullable: remove the entry", name))
		default:
			field.KeepsNull = true
		}
	}
}

// plain is whether a type is a boolean, a string or a number, which are what a pointer keeps the null of.
func plain(t definitions.TypeRef) bool {
	return t.Numeric() || t.Type == definitions.String || t.Type == definitions.Boolean || t.Type == definitions.Flag
}

// sendNull marks every field the document says may be null, in the records a request sends, for the generator to hold as a
// client.Nullable, so null can be sent where the server reads it as clearing the value.
func sendNull(svc *definitions.Service) {
	models := svc.Models()
	for name := range svc.SentModels() {
		m := models[name]
		for i := range m.Fields {
			m.Fields[i].SendsNull = m.Fields[i].Nullable
		}
	}
}

// sendEmptyLists keeps the mark on a required list only in the records a request sends: a record only ever answered is never written,
// and stays as it was.
func sendEmptyLists(svc *definitions.Service) {
	sent := svc.SentModels()
	for name, m := range svc.Models() {
		for i := range m.Fields {
			m.Fields[i].SendsEmpty = m.Fields[i].SendsEmpty && sent[name]
		}
	}
}

// fieldNamed is the field of a model with a JSON name, or nil.
func fieldNamed(fields []definitions.Field, jsonName string) *definitions.Field {
	for i := range fields {
		if fields[i].JSONName == jsonName {
			return &fields[i]
		}
	}

	return nil
}

func (im *importer) warn(msg string) { im.log(im.cfg.Name + ": warning: " + msg) }

func (im *importer) fail(msg string) { im.failures = append(im.failures, msg) }

// assignOwners puts each model and constant in the group of the one tag whose
// operations use it, and those used by several tags (or none) in the common
// group. There is one package per server, so this decides file names only;
// BaseItemDto, used everywhere, is common.
func (im *importer) assignOwners(groups map[string]*definitions.Group) {
	users := map[string]map[string]bool{} // type name -> group names
	for name, g := range groups {
		seen := map[string]bool{}
		for i := range g.Operations {
			for _, t := range g.Operations[i].Types() {
				im.walk(t, seen)
			}
		}
		for typ := range seen {
			if users[typ] == nil {
				users[typ] = map[string]bool{}
			}
			users[typ][name] = true
		}
	}

	owner := func(typ string) *definitions.Group {
		if len(users[typ]) == 1 {
			for name := range users[typ] {
				return groups[name]
			}
		}
		if groups[definitions.CommonGroup] == nil {
			groups[definitions.CommonGroup] = &definitions.Group{Name: definitions.CommonGroup}
		}

		return groups[definitions.CommonGroup]
	}
	for _, name := range openapi.SortedKeys(im.models) {
		g := owner(name)
		g.Models = append(g.Models, *im.models[name])
	}
	for _, name := range openapi.SortedKeys(im.constants) {
		g := owner(name)
		g.Constants = append(g.Constants, *im.constants[name])
	}
}

// walk adds every model and constant a type reaches to seen.
func (im *importer) walk(t definitions.TypeRef, seen map[string]bool) {
	switch t.Type {
	case definitions.List, definitions.Dictionary:
		if t.NestedItem != nil {
			im.walk(*t.NestedItem, seen)
		}
	case definitions.Reference:
		if seen[t.ReferenceName] {
			return
		}
		seen[t.ReferenceName] = true
		if m := im.models[t.ReferenceName]; m != nil {
			for _, f := range m.Fields {
				im.walk(f.Type, seen)
			}
		}
	default:
	}
}
