// Package swagger reads a Swagger 2.0 document, the version of OpenAPI before 3, into the document the importer takes, so a server that
// publishes only 2.0, as Forgejo and Gitea do, gets the same generated package as one with an OpenAPI 3 document.
//
// Each part of 2.0 takes its OpenAPI 3 form: definitions are schemas, a body parameter is the request body, form fields are a form body,
// consumes and produces name each body's media types, and a shared parameter or answer is copied where it is used. Every path is put
// under basePath, where the server answers, so a service that names its calls by path sets PathPrefix to it. A list sent in a way
// pandorest cannot send is refused, naming it, rather than sent wrong.
package swagger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/openapi"
)

// document is a Swagger 2.0 document, as far as a client is made from it. Security is left out: a service's Auth says how it signs in.
type document struct {
	Swagger string `json:"swagger"`
	Info    struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	BasePath    string                     `json:"basePath"`
	Consumes    []string                   `json:"consumes"`
	Produces    []string                   `json:"produces"`
	Paths       map[string]*pathItem       `json:"paths"`
	Definitions map[string]json.RawMessage `json:"definitions"`
	Parameters  map[string]*parameter      `json:"parameters"`
	Responses   map[string]*response       `json:"responses"`
}

// pathItem is the operations of one path, and the parameters they all take.
type pathItem struct {
	Parameters []*parameter `json:"parameters"`
	Get        *operation   `json:"get"`
	Put        *operation   `json:"put"`
	Post       *operation   `json:"post"`
	Delete     *operation   `json:"delete"`
	Patch      *operation   `json:"patch"`
}

// operation is one HTTP method on one path. Its Consumes and Produces, when it has them, stand in place of the document's.
type operation struct {
	OperationID string               `json:"operationId"`
	Tags        []string             `json:"tags"`
	Summary     string               `json:"summary"`
	Description string               `json:"description"`
	Deprecated  bool                 `json:"deprecated"`
	Consumes    []string             `json:"consumes"`
	Produces    []string             `json:"produces"`
	Parameters  []*parameter         `json:"parameters"`
	Responses   map[string]*response `json:"responses"`
}

// parameter is one parameter: the body, a form field, or one in the path, query or header, whose type 2.0 writes on the parameter
// itself, kept whole in raw.
type parameter struct {
	Ref              string          `json:"$ref"`
	Name             string          `json:"name"`
	In               string          `json:"in"`
	Description      string          `json:"description"`
	Required         bool            `json:"required"`
	Schema           json.RawMessage `json:"schema"`
	CollectionFormat string          `json:"collectionFormat"`
	RestOfPath       bool            `json:"x-rest-of-path"`
	SendEmpty        bool            `json:"x-send-empty"`

	raw json.RawMessage
}

func (p *parameter) UnmarshalJSON(b []byte) error {
	type plain parameter
	if err := json.Unmarshal(b, (*plain)(p)); err != nil {
		return err
	}
	p.raw = slices.Clone(b)

	return nil
}

// response is one answer of an operation, or a reference to one the document shares.
type response struct {
	Ref         string          `json:"$ref"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Where a 2.0 parameter goes, beside OpenAPI 3's path, query and header.
const (
	inBody = "body"
	inForm = "formData"
)

// Media types a body is sent as when nothing says otherwise.
const (
	jsonMedia      = "application/json"
	formMedia      = "application/x-www-form-urlencoded"
	multipartMedia = "multipart/form-data"
	fileMedia      = "application/octet-stream"
)

// binary is the format OpenAPI 3 gives a file, which 2.0 writes as a type of its own.
const binary = "binary"

// Load reads a vendored Swagger 2.0 document.
func Load(file string) (*openapi.Spec, error) {
	data, err := os.ReadFile(file) //nolint:gosec // the path the service config names
	if err != nil {
		return nil, err
	}
	spec, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}

	return spec, nil
}

// Parse reads a Swagger 2.0 document into an OpenAPI 3 one, refusing what it cannot carry over, every problem at once.
func Parse(data []byte) (*openapi.Spec, error) {
	var doc document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decoding the document: %w", err)
	}
	if doc.Swagger != "2.0" {
		return nil, fmt.Errorf("unsupported swagger version %q (want 2.0)", doc.Swagger)
	}

	spec := &openapi.Spec{OpenAPI: "3.0.1", Paths: map[string]*openapi.PathItem{}}
	spec.Info.Title, spec.Info.Version = doc.Info.Title, doc.Info.Version
	spec.Components.Schemas = map[string]*openapi.Schema{}

	var problems []error
	for _, name := range openapi.SortedKeys(doc.Definitions) {
		s, err := schemaOf(doc.Definitions[name])
		if err != nil {
			problems = append(problems, fmt.Errorf("definition %s: %w", name, err))
			continue
		}
		spec.Components.Schemas[name] = s
	}

	base := strings.TrimSuffix(doc.BasePath, "/")
	for _, path := range openapi.SortedKeys(doc.Paths) {
		item := doc.Paths[path]
		if item == nil {
			problems = append(problems, fmt.Errorf("%s: the path is null", path))
			continue
		}
		out := &openapi.PathItem{}
		for _, m := range []struct {
			name string
			op   *operation
			to   **openapi.Operation
		}{{"GET", item.Get, &out.Get}, {"PUT", item.Put, &out.Put}, {"POST", item.Post, &out.Post}, {"DELETE", item.Delete, &out.Delete}, {"PATCH", item.Patch, &out.Patch}} {
			if m.op == nil {
				continue
			}
			op, err := doc.operation(item, m.op)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s %s: %w", m.name, path, err))
				continue
			}
			*m.to = op
		}
		spec.Paths[base+path] = out
	}
	if len(spec.Paths) == 0 {
		problems = append(problems, errors.New("the document has no paths"))
	}

	if err := errors.Join(problems...); err != nil {
		return nil, err
	}

	return spec, nil
}

// operation is one operation as OpenAPI 3 has it: its body and form fields as the request body, its other parameters as they are, and
// each answer under the media types it is produced as.
func (doc *document) operation(item *pathItem, op *operation) (*openapi.Operation, error) {
	out := &openapi.Operation{OperationID: op.OperationID, Tags: op.Tags, Summary: op.Summary, Description: op.Description, Deprecated: op.Deprecated, Responses: map[string]*openapi.Response{}}
	consumes, produces := doc.Consumes, doc.Produces
	if op.Consumes != nil {
		consumes = op.Consumes
	}
	if op.Produces != nil {
		produces = op.Produces
	}

	params, err := doc.parameters(item.Parameters, op.Parameters)
	if err != nil {
		return nil, err
	}

	// a form goes as plain fields when the call takes them so, and in parts only when it must: it takes no other, or sends a file
	var form *openapi.Schema
	multipart := slices.Contains(consumes, multipartMedia) && !slices.Contains(consumes, formMedia)
	for _, p := range params {
		switch p.In {
		case inBody:
			if out.RequestBody != nil {
				return nil, fmt.Errorf("parameter %q is a second body", p.Name)
			}
			if len(p.Schema) == 0 {
				return nil, fmt.Errorf("parameter %q is the body and has no schema", p.Name)
			}
			s, err := schemaOf(p.Schema)
			if err != nil {
				return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
			}
			out.RequestBody = &openapi.RequestBody{Required: p.Required, Content: content(media(consumes), s)}
		case inForm:
			s, err := p.typed()
			if err != nil {
				return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
			}
			if s.Type == openapi.TypeArray && p.CollectionFormat != "" && p.CollectionFormat != "csv" {
				return nil, fmt.Errorf("form field %q is a list sent %s, and a form's lists are sent joined by commas", p.Name, p.CollectionFormat)
			}
			if form == nil {
				form = &openapi.Schema{Type: openapi.TypeObject, Properties: map[string]*openapi.Schema{}}
			}
			s.Description = p.Description
			form.Properties[p.Name] = s
			if p.Required {
				form.Required = append(form.Required, p.Name)
			}
			multipart = multipart || s.Format == binary
		case openapi.InPath, openapi.InQuery, openapi.InHeader:
			prm, err := p.asOpenAPI()
			if err != nil {
				return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
			}
			out.Parameters = append(out.Parameters, prm)
		default:
			return nil, fmt.Errorf("parameter %q is in %q, which 2.0 does not have", p.Name, p.In)
		}
	}
	if form != nil {
		if out.RequestBody != nil {
			return nil, errors.New("it takes both a body and form fields")
		}
		formType := formMedia
		if multipart {
			formType = multipartMedia
		}
		out.RequestBody = &openapi.RequestBody{Content: map[string]*openapi.MediaType{formType: {Schema: form}}}
	}

	for _, code := range openapi.SortedKeys(op.Responses) {
		resp, err := doc.answer(op.Responses[code], produces)
		if err != nil {
			return nil, fmt.Errorf("answer %s: %w", code, err)
		}
		out.Responses[code] = resp
	}

	return out, nil
}

// parameters are the parameters an operation takes: those of its path, then its own, one of its own standing in place of the path's
// of the same name and place. A reference to one the document shares is that one.
func (doc *document) parameters(shared, own []*parameter) ([]*parameter, error) {
	var out []*parameter
	for _, p := range slices.Concat(shared, own) {
		if p == nil {
			return nil, errors.New("a parameter is null")
		}
		if p.Ref != "" {
			name, ok := strings.CutPrefix(p.Ref, "#/parameters/")
			if !ok || doc.Parameters[name] == nil {
				return nil, fmt.Errorf("a parameter refers to %s, which the document does not have", p.Ref)
			}
			p = doc.Parameters[name]
		}
		if i := slices.IndexFunc(out, func(q *parameter) bool { return q.Name == p.Name && q.In == p.In }); i >= 0 {
			out[i] = p
			continue
		}
		out = append(out, p)
	}

	return out, nil
}

// answer is one answer as OpenAPI 3 has it, its schema under the media types it is produced as. 2.0 names those for the whole call, not
// for each answer, so a file is put under those that are not JSON, and anything but text or a file, which only JSON can carry, under
// those that are. A reference to one the document shares is a copy of that one, so a change to it in one place stays there.
func (doc *document) answer(r *response, produces []string) (*openapi.Response, error) {
	if r == nil {
		return nil, errors.New("it is null")
	}
	if r.Ref != "" {
		name, ok := strings.CutPrefix(r.Ref, "#/responses/")
		if !ok || doc.Responses[name] == nil {
			return nil, fmt.Errorf("it refers to %s, which the document does not have", r.Ref)
		}
		r = doc.Responses[name]
	}
	out := &openapi.Response{Description: r.Description}
	if len(r.Schema) == 0 {
		return out, nil
	}

	s, err := schemaOf(r.Schema)
	if err != nil {
		return nil, err
	}
	types := media(produces)
	switch {
	case s.Type == openapi.TypeString && s.Format == binary:
		types = slices.DeleteFunc(slices.Clone(types), openapi.JSONMedia)
		if len(types) == 0 {
			types = []string{fileMedia}
		}
	case s.Type != openapi.TypeString && slices.ContainsFunc(types, openapi.JSONMedia):
		types = slices.DeleteFunc(slices.Clone(types), func(t string) bool { return !openapi.JSONMedia(t) })
	}
	out.Content = content(types, s)

	return out, nil
}

// media is the media types a body goes as: those named, or JSON when none is.
func media(types []string) []string {
	if len(types) == 0 {
		return []string{jsonMedia}
	}

	return types
}

// content is a schema under each media type.
func content(types []string, s *openapi.Schema) map[string]*openapi.MediaType {
	out := make(map[string]*openapi.MediaType, len(types))
	for _, t := range types {
		out[t] = &openapi.MediaType{Schema: s}
	}

	return out
}

// asOpenAPI is a path, query or header parameter as OpenAPI 3 has it: its type as a schema, and how a list is sent as its style.
func (p *parameter) asOpenAPI() (*openapi.Parameter, error) {
	s, err := p.typed()
	if err != nil {
		return nil, err
	}
	out := &openapi.Parameter{Name: p.Name, In: p.In, Description: p.Description, Required: p.Required, Schema: s, RestOfPath: p.RestOfPath, SendEmpty: p.SendEmpty}
	if s.Type != openapi.TypeArray {
		return out, nil
	}

	// 2.0 joins a list with commas unless it says otherwise, where OpenAPI 3 sends a query's one key per value
	switch p.CollectionFormat {
	case "", "csv":
		out.Explode = new(false)
	case "multi":
		if p.In != openapi.InQuery {
			return nil, fmt.Errorf("a list sent one key per value in the %s, which only a query can do", p.In)
		}
		out.Explode = new(true)
	default:
		return nil, fmt.Errorf("a list sent %s, which pandorest cannot send", p.CollectionFormat)
	}

	return out, nil
}

// typed is the type 2.0 writes on a parameter other than the body, as a schema.
func (p *parameter) typed() (*openapi.Schema, error) {
	var fields map[string]any
	if err := json.Unmarshal(p.raw, &fields); err != nil {
		return nil, err
	}
	for _, k := range []string{"name", "in", "description", "required", "collectionFormat", "allowEmptyValue", "schema", "$ref"} {
		delete(fields, k)
	}
	if items, ok := fields["items"].(map[string]any); ok && items["items"] != nil {
		return nil, errors.New("a list of lists, which pandorest cannot send")
	}

	return schemaFrom(fields)
}

// schemaOf reads a 2.0 schema as OpenAPI 3 has it.
func schemaOf(raw json.RawMessage) (*openapi.Schema, error) {
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}

	return schemaFrom(tree)
}

// schemaFrom is a schema read from its JSON as converted says.
func schemaFrom(tree any) (*openapi.Schema, error) {
	data, err := json.Marshal(converted(tree))
	if err != nil {
		return nil, err
	}
	var s openapi.Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}

	return &s, nil
}

// converted is a 2.0 schema written the OpenAPI 3 way: a reference to a definition points into components, a discriminator names its
// property, x-nullable is nullable, a file is binary text, and the marks other tools leave are dropped, x-send-empty aside. Examples,
// defaults and enum values are left as they are.
func converted(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = converted(v[i])
		}

		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			switch {
			case k == "properties":
				if props, ok := item.(map[string]any); ok {
					for name, p := range props {
						props[name] = converted(p)
					}
				}
				out[k] = item
			case k == "example" || k == "default" || k == "enum":
				out[k] = item
			case k == "$ref":
				if ref, ok := item.(string); ok {
					item = strings.Replace(ref, "#/definitions/", openapi.SchemaRefPrefix, 1)
				}
				out[k] = item
			case k == "discriminator":
				if name, ok := item.(string); ok {
					item = map[string]any{"propertyName": name}
				}
				out[k] = item
			case k == "x-nullable":
				out["nullable"] = item
			case strings.HasPrefix(k, "x-") && k != "x-send-empty":
			default:
				out[k] = converted(item)
			}
		}
		if v["type"] == "file" {
			out["type"], out["format"] = openapi.TypeString, binary
		}

		return out
	default:
		return v
	}
}
