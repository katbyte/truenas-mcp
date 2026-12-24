// Package proxmox reads the description Proxmox's servers publish of their API, the apidoc.js of Proxmox Backup Server and Proxmox VE,
// into the document the importer takes, so either gets the same generated package as a server with an OpenAPI document.
//
// The description is a tree of paths, each with what each HTTP method takes and answers. What a call takes is one record of values,
// those named in the path among them: the rest go in the query of a GET or DELETE and in a JSON body otherwise, and each is required
// unless marked optional. Every path is put under /api2/json, where the server answers, so a service sets PathPrefix to that and names
// its calls by path. Every answer comes wrapped under "data", which the client reads through when its Service's AnswerIn says so; the
// document describes what is inside. A call is grouped by the first part of its path.
package proxmox

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/openapi"
)

// Prefix is where a Proxmox server answers its API, before the paths the description gives.
const Prefix = "/api2/json"

// jsonMedia is what every call takes and answers; none is what the description calls a value that is nothing.
const (
	jsonMedia = "application/json"
	none      = "null"
)

// node is a path in the description, with what each HTTP method there takes and answers, and the paths below it.
type node struct {
	Path     string             `json:"path"`
	Info     map[string]*method `json:"info"`
	Children []*node            `json:"children"`
}

// method is what one HTTP method on a path takes and answers.
type method struct {
	Description string  `json:"description"`
	Parameters  *schema `json:"parameters"`
	Returns     *schema `json:"returns"`
}

// schema is a value as Proxmox describes one: JSON Schema, with optional in place of a list of required values.
type schema struct {
	Type                 string             `json:"type"`
	Description          string             `json:"description"`
	Title                string             `json:"title"`
	Optional             flag               `json:"optional"`
	Enum                 []json.RawMessage  `json:"enum"`
	Properties           map[string]*schema `json:"properties"`
	Items                *schema            `json:"items"`
	AdditionalProperties json.RawMessage    `json:"additionalProperties"`
	AllOf                []*schema          `json:"allOf"`
	OneOf                []*schema          `json:"oneOf"`
	// KindIn names the value that says which of OneOf's records is meant (a storage's type), and Kind describes it.
	KindIn string  `json:"type-property"`
	Kind   *schema `json:"type-property-schema"`
}

// flag is a yes or no, which Proxmox writes as 1 or 0, as "1", or as true or false.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = s == "1" || s == "true"

	return nil
}

// inPath finds the values a path names: {node}, {vmid}.
var inPath = regexp.MustCompile(`\{([^}]+)\}`)

// Load reads a vendored description, the apidoc.js a server publishes or the JSON tree inside it, and says in notes what it could not
// describe.
func Load(file, title, version string) (*openapi.Spec, []string, error) {
	data, err := os.ReadFile(file) //nolint:gosec // the path the service config names
	if err != nil {
		return nil, nil, err
	}
	spec, notes, err := Parse(data, title, version)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}

	return spec, notes, nil
}

// Parse reads a description into a document. A value that is one of several shapes is left open, and notes say where.
func Parse(data []byte, title, version string) (*openapi.Spec, []string, error) {
	tree, err := treeOf(data)
	if err != nil {
		return nil, nil, err
	}

	spec := &openapi.Spec{OpenAPI: "3.0.1", Paths: map[string]*openapi.PathItem{}}
	spec.Info.Title, spec.Info.Version = title, version
	spec.Components.Schemas = map[string]*openapi.Schema{}

	l := &loader{spec: spec}
	if err := l.walk(tree); err != nil {
		return nil, nil, err
	}
	if len(spec.Paths) == 0 {
		return nil, nil, errors.New("the description has no calls")
	}
	if l.open > 0 {
		l.notes = append(l.notes, fmt.Sprintf("%d values that are one of several shapes are left open", l.open))
	}
	if l.unsaid > 0 {
		l.notes = append(l.notes, fmt.Sprintf("%d reads said to answer nothing have their answers left open", l.unsaid))
	}

	return spec, l.notes, nil
}

// treeOf is the tree of paths in a description: the whole of it, or the apiSchema the published apidoc.js sets.
func treeOf(data []byte) ([]*node, error) {
	start := bytes.IndexByte(data, '[')
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '[' {
		at := bytes.Index(data, []byte("apiSchema = ["))
		if at < 0 {
			return nil, errors.New("the description is neither a list of paths nor an apidoc.js that sets apiSchema")
		}
		start = at + len("apiSchema = ")
	}

	var tree []*node
	if err := json.NewDecoder(bytes.NewReader(data[start:])).Decode(&tree); err != nil {
		return nil, fmt.Errorf("the description is not a list of paths: %w", err)
	}

	return tree, nil
}

// loader builds the document from the tree.
type loader struct {
	spec  *openapi.Spec
	notes []string
	// open counts the values left open because they are one of several shapes, unsaid the reads said to answer nothing
	open, unsaid int
}

// walk adds the calls of each path in the tree, and of the paths below it.
func (l *loader) walk(nodes []*node) error {
	for _, n := range nodes {
		if len(n.Info) > 0 {
			if err := l.add(n); err != nil {
				return err
			}
		}
		if err := l.walk(n.Children); err != nil {
			return err
		}
	}

	return nil
}

// add adds the calls on one path.
func (l *loader) add(n *node) error {
	path := Prefix + n.Path
	if n.Path == "/" {
		path = Prefix
	}
	if l.spec.Paths[path] != nil {
		return fmt.Errorf("%s is described twice", n.Path)
	}

	item := &openapi.PathItem{}
	for _, name := range openapi.SortedKeys(n.Info) {
		op := l.operation(n.Path, name, n.Info[name])
		switch name {
		case http.MethodGet:
			item.Get = op
		case http.MethodPost:
			item.Post = op
		case http.MethodPut:
			item.Put = op
		case http.MethodDelete:
			item.Delete = op
		default:
			return fmt.Errorf("%s %s: a method this reader does not know", name, n.Path)
		}
	}
	l.spec.Paths[path] = item

	return nil
}

// operation is one call: its values in the path, then in the query or the body, and its answer.
func (l *loader) operation(path, verb string, m *method) *openapi.Operation {
	group, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	summary, _, _ := strings.Cut(m.Description, "\n")
	op := &openapi.Operation{Tags: []string{cmp.Or(group, "index")}, Summary: strings.TrimSpace(summary), Description: m.Description, Responses: map[string]*openapi.Response{}}

	// read as one record first: Proxmox Backup Server writes most calls' values as all of several records, with none at the top
	var takes openapi.Schema
	if m.Parameters != nil {
		takes = *l.schema(m.Parameters)
	}

	named := map[string]bool{}
	for _, match := range inPath.FindAllStringSubmatch(path, -1) {
		name := match[1]
		named[name] = true
		value := takes.Properties[name]
		if value == nil {
			value = &openapi.Schema{Type: openapi.TypeString}
		}
		op.Parameters = append(op.Parameters, &openapi.Parameter{Name: name, In: openapi.InPath, Required: true, Description: value.Description, Schema: value})
	}

	body := &openapi.Schema{Type: openapi.TypeObject, Properties: map[string]*openapi.Schema{}}
	for _, name := range openapi.SortedKeys(takes.Properties) {
		if named[name] {
			continue
		}
		value, required := takes.Properties[name], slices.Contains(takes.Required, name)

		if verb == http.MethodGet || verb == http.MethodDelete {
			op.Parameters = append(op.Parameters, &openapi.Parameter{Name: name, In: openapi.InQuery, Required: required, Description: value.Description, Schema: value})
			continue
		}
		body.Properties[name] = value
		if required {
			body.Required = append(body.Required, name)
		}
	}
	if len(body.Properties) > 0 {
		op.RequestBody = &openapi.RequestBody{Required: len(body.Required) > 0, Content: map[string]*openapi.MediaType{jsonMedia: {Schema: body}}}
	}

	// every call answers JSON, so a read said to answer nothing (a list of the paths below it, mostly) is left open
	answer := &openapi.Response{Description: "OK"}
	switch {
	case m.Returns != nil && m.Returns.Type != none:
		answer.Content = map[string]*openapi.MediaType{jsonMedia: {Schema: l.schema(m.Returns)}}
	case verb == http.MethodGet:
		answer.Content = map[string]*openapi.MediaType{jsonMedia: {Schema: &openapi.Schema{}}}
		l.unsaid++
	}
	op.Responses["200"] = answer

	return op
}

// schema is a value as the document describes one: a record's values required unless optional, and one that is one of several shapes
// left open.
func (l *loader) schema(s *schema) *openapi.Schema {
	if s == nil {
		return &openapi.Schema{}
	}

	out := &openapi.Schema{Description: cmp.Or(s.Description, s.Title), Enum: s.Enum}
	switch s.Type {
	case openapi.TypeString, openapi.TypeInteger, openapi.TypeBoolean, openapi.TypeNumber, openapi.TypeArray, openapi.TypeObject:
		out.Type = s.Type
	case "", none, "any":
	default:
		l.notes = append(l.notes, fmt.Sprintf("a value of type %q is left open", s.Type))
	}

	if len(s.OneOf) > 0 {
		if kinds := l.everyKind(s); kinds != nil {
			return l.schema(kinds)
		}
		l.open++

		return &openapi.Schema{Description: out.Description}
	}

	if out.Type == openapi.TypeArray {
		out.Items = l.schema(s.Items)
	}
	for _, name := range openapi.SortedKeys(s.Properties) {
		if out.Properties == nil {
			out.Type, out.Properties = openapi.TypeObject, map[string]*openapi.Schema{}
		}
		out.Properties[name] = l.schema(s.Properties[name])
		// one value written net[n] stands for the keys net0, net1 and so on
		out.Properties[name].Numbered = strings.HasSuffix(name, openapi.NumberedMark)
		if !s.Properties[name].Optional {
			out.Required = append(out.Required, name)
		}
	}
	out.AdditionalProperties = l.others(s.AdditionalProperties)
	for _, part := range s.AllOf {
		out.AllOf = append(out.AllOf, l.schema(part))
	}
	merge(out)

	return out
}

// everyKind makes a choice of records, one for each kind of a thing (Proxmox VE's storage types), the one record that holds every
// kind's values, so a call that takes such a choice can be made. A value is required only where every kind requires it, and the value
// that names the kind is added beside them, never required, since a change to what exists need not say it. Nil for a choice of
// anything but records.
func (l *loader) everyKind(s *schema) *schema {
	all := &schema{Type: openapi.TypeObject, Description: s.Description, Title: s.Title, Properties: map[string]*schema{}}
	for _, kind := range s.OneOf {
		if kind == nil || len(kind.Properties) == 0 || len(kind.OneOf) > 0 || len(kind.AllOf) > 0 {
			return nil
		}
	}

	for _, kind := range s.OneOf {
		for _, name := range openapi.SortedKeys(kind.Properties) {
			value := *kind.Properties[name]
			if held := all.Properties[name]; held != nil {
				if held.Type != value.Type {
					l.notes = append(l.notes, fmt.Sprintf("%s is a %s in one kind of record and a %s in another; the first is kept", name, held.Type, value.Type))
				}
				held.Optional = held.Optional || value.Optional

				continue
			}
			all.Properties[name] = &value
		}
	}
	for name, value := range all.Properties {
		if slices.ContainsFunc(s.OneOf, func(kind *schema) bool { return kind.Properties[name] == nil }) {
			value.Optional = true
		}
	}

	if s.KindIn != "" && all.Properties[s.KindIn] == nil {
		kind := schema{Type: openapi.TypeString}
		if s.Kind != nil {
			kind = *s.Kind
		}
		kind.Optional = true
		all.Properties[s.KindIn] = &kind
	}

	return all
}

// merge makes a record written as all of several records (Proxmox Backup Server's, of one record and the values of another taken in)
// the one record they make together. One with a part that is not a record is left as it is.
func merge(s *openapi.Schema) {
	for _, part := range s.AllOf {
		if part.Type != openapi.TypeObject || len(part.AllOf) > 0 {
			return
		}
	}

	for _, part := range s.AllOf {
		if s.Properties == nil && len(part.Properties) > 0 {
			s.Properties = map[string]*openapi.Schema{}
		}
		maps.Copy(s.Properties, part.Properties)
		for _, name := range part.Required {
			if !slices.Contains(s.Required, name) {
				s.Required = append(s.Required, name)
			}
		}
		if part.AdditionalProperties != nil {
			s.AdditionalProperties = part.AdditionalProperties
		}
	}
	if len(s.AllOf) > 0 {
		s.Type, s.AllOf = openapi.TypeObject, nil
		slices.Sort(s.Required)
	}
}

// others is what a record says of the values it has beyond those it names: any, written true or 1, or each one's shape. Nothing, false
// or 0 is none.
func (l *loader) others(raw json.RawMessage) json.RawMessage {
	switch strings.TrimSpace(string(raw)) {
	case "", "false", "0", none:
		return nil
	case "true", "1":
		return json.RawMessage("true")
	}

	var each schema
	if err := json.Unmarshal(raw, &each); err != nil {
		return json.RawMessage("true")
	}
	shape, err := json.Marshal(l.schema(&each))
	if err != nil {
		return json.RawMessage("true")
	}

	return shape
}
