package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/config"
	"github.com/katbyte/pandorest/openapi"
	"github.com/katbyte/pandorest/shapes"
)

// seenAnswers are what a real server of the document's version was seen to answer, for a service that sets LearnAnswers, with the records
// several places answer joined and each field only ever empty given the kind it has elsewhere. Without LearnAnswers there are none, and
// without the file a warning says so, since a test that copies the document alone would otherwise just see its answers untyped.
func seenAnswers(cfg config.Service, log func(string)) (shapes.File, error) {
	if !cfg.LearnAnswers {
		return nil, nil
	}

	file := cfg.Path(cfg.AnswersPath(cfg.Version))
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		if log != nil {
			log(cfg.Name + ": warning: LearnAnswers is set but " + cfg.AnswersPath(cfg.Version) + " is not there, so no answer is learned")
		}

		return nil, nil
	}
	answers, err := shapes.Load(file)
	if err != nil {
		return nil, err
	}
	if err := answers.Joined(cfg.AnswerRules.Records); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}

	return answers.Borrowed(), nil
}

// learnAnswers gives each operation of an OpenAPI document whose answer it leaves untyped the answer a real server was seen to give it, by its
// verb and path ("GET /api/states/{entity_id}"). A record several places answer is written once among the components, under its name.
func learnAnswers(spec *openapi.Spec, answers shapes.File) {
	if len(answers) == 0 {
		return
	}
	if spec.Components.Schemas == nil {
		spec.Components.Schemas = map[string]*openapi.Schema{}
	}

	for _, path := range openapi.SortedKeys(spec.Paths) {
		for _, m := range spec.Paths[path].Methods() {
			seen := answers[m.Method+" "+path]
			if seen == nil || slices.Contains(seen.Kinds, shapes.NotJSON) {
				continue
			}
			for _, status := range openapi.SortedKeys(m.Operation.Responses) {
				r := m.Operation.Responses[status]
				if r == nil || !strings.HasPrefix(status, "2") {
					continue
				}
				for mediaType, media := range r.Content {
					if media != nil && openapi.JSONMedia(mediaType) && looseSchema(media.Schema) && !vaguer(seen, media.Schema) {
						media.Schema = answerSchema(seen, spec.Components.Schemas)
					}
				}
			}
		}
	}
}

// leftOut is what a field the document leaves out says of itself in the generated record.
const leftOut = "Not in the document: a real server was seen to send it."

// learnFields gives each record an answer is described as the fields a real server was seen to send there that the description leaves
// out, for a service that sets LearnFields: never required, and typed as answerSchema types them. A record learned whole has them
// already, and one that is a choice, built of parts or has no fields of its own is left as it is.
func learnFields(spec *openapi.Spec, answers shapes.File) {
	if len(answers) == 0 {
		return
	}
	if spec.Components.Schemas == nil {
		spec.Components.Schemas = map[string]*openapi.Schema{}
	}

	for _, path := range openapi.SortedKeys(spec.Paths) {
		for _, m := range spec.Paths[path].Methods() {
			seen := answers[m.Method+" "+path]
			if seen == nil || slices.Contains(seen.Kinds, shapes.NotJSON) {
				continue
			}
			for _, status := range openapi.SortedKeys(m.Operation.Responses) {
				r := m.Operation.Responses[status]
				if r == nil || !strings.HasPrefix(status, "2") {
					continue
				}
				for _, mediaType := range openapi.SortedKeys(r.Content) {
					if media := r.Content[mediaType]; media != nil && openapi.JSONMedia(mediaType) {
						addSeenFields(spec, media.Schema, seen, map[*openapi.Schema]bool{})
					}
				}
			}
		}
	}
}

// addSeenFields walks a described answer beside what was seen there, adding to each record the fields seen that it lacks. A key is a
// field's however it is cased, as the client reads one, and a key that is a numbered field's name and a number is that field's.
func addSeenFields(spec *openapi.Spec, s *openapi.Schema, seen *shapes.Shape, walked map[*openapi.Schema]bool) {
	if s != nil && s.RefName() != "" {
		s = spec.Components.Schemas[s.RefName()]
	}
	if s == nil || seen == nil || walked[s] || s.Learned || s.GoType != nil || s.IsUnion() || len(s.AllOf) > 0 {
		return
	}
	walked[s] = true

	switch seen.Kind() {
	case shapes.Array:
		addSeenFields(spec, s.Items, seen.Items, walked)
	case shapes.Object:
		if len(s.Properties) == 0 {
			return
		}

		held := map[string]*openapi.Schema{}
		for name, p := range s.Properties {
			held[strings.ToLower(name)] = p
		}
		for _, name := range slices.Sorted(maps.Keys(seen.Fields)) {
			switch p := held[strings.ToLower(name)]; {
			case p != nil:
				addSeenFields(spec, p, seen.Fields[name], walked)
			case numberedKey(s, name):
			default:
				added := answerSchema(seen.Fields[name], spec.Components.Schemas)
				if added.Ref == "" {
					added.Description = leftOut
				}
				if slices.ContainsFunc(s.AsTextFrom, func(start string) bool { return strings.HasPrefix(name, start) }) {
					numberAsText(added)
				}
				s.Properties[name] = added
			}
		}
	default:
	}
}

// numberAsText makes a learned field one of the numbers its record's NumbersAsText workaround names with a *: seen as text, it is a number
// that may have a fraction, since text does not say, and seen as a number it is that number, read from text as well.
func numberAsText(p *openapi.Schema) {
	switch {
	case p.Format != "":
	case p.Type == openapi.TypeString:
		p.Type, p.Format = openapi.TypeNumber, openapi.FormatAsText
	case p.Type == openapi.TypeInteger || p.Type == openapi.TypeNumber:
		p.Format = openapi.FormatAsText
	}
}

// numberedKey reports whether a key is one of a record's numbered fields' names and a number: net0 for net[n].
func numberedKey(s *openapi.Schema, key string) bool {
	name := strings.TrimRight(key, "0123456789")
	p := s.Properties[name+openapi.NumberedMark]

	return name != key && p != nil && p.Numbered
}

// answerSchema is a shape seen in answers as an OpenAPI document writes it. A place seen as nothing, or as more than one kind of value, is
// left untyped.
func answerSchema(seen *shapes.Shape, components map[string]*openapi.Schema) *openapi.Schema {
	if seen == nil || seen.Any {
		return &openapi.Schema{}
	}

	if seen.Record != "" && seen.Kind() == shapes.Object && len(seen.Fields) > 0 {
		if _, written := components[seen.Record]; !written {
			// held before it is written, so a record that holds itself ends
			components[seen.Record] = &openapi.Schema{}
			whole := *seen
			whole.Record, whole.Null = "", false
			components[seen.Record] = answerSchema(&whole, components)
		}

		return &openapi.Schema{Ref: openapi.SchemaRefPrefix + seen.Record, Nullable: seen.Null}
	}

	out := &openapi.Schema{}
	switch seen.Kind() {
	case shapes.Array:
		out.Type = "array"
		if seen.Items != nil {
			out.Items = answerSchema(seen.Items, components)
		}

	case shapes.Object:
		out.Type = "object"
		switch {
		case seen.Keyed != nil:
			// marshalling a schema cannot fail
			out.AdditionalProperties, _ = json.Marshal(answerSchema(seen.Keyed, components))
		case len(seen.Fields) > 0:
			out.Properties, out.Learned = map[string]*openapi.Schema{}, true
			for _, name := range slices.Sorted(maps.Keys(seen.Fields)) {
				out.Properties[name] = answerSchema(seen.Fields[name], components)
				if !slices.Contains(seen.Optional, name) {
					out.Required = append(out.Required, name)
				}
			}
		}

	case shapes.Date:
		out.Type, out.Format = "string", "date-time"

	case shapes.Zero:
		// 0 was all that was seen, which a fraction's place answers as well as a whole number's
		out.Type = openapi.TypeNumber

	default:
		out.Type = seen.Kind()
	}
	// a value that was null at least once is that value or null
	out.Nullable = seen.Null && out.Type != ""

	return out
}

// vaguer reports whether a shape seen says no more than the document's own loose schema: seen as nothing or as several kinds, or as a list
// only ever empty where the document says what its items are, so the document's []map[string]any does not become []any.
func vaguer(seen *shapes.Shape, s *openapi.Schema) bool {
	switch {
	case seen.Kind() == "":
		return true
	case seen.Kind() != shapes.Array || s == nil || s.Type != "array":
		return false
	case seen.Items == nil:
		return true
	}

	return s.Items != nil && vaguer(seen.Items, s.Items)
}

// looseSchema reports whether a schema says nothing of what a value holds: anything, a record of anything, or a list of those.
func looseSchema(s *openapi.Schema) bool {
	switch {
	case s == nil:
		return true
	case s.Ref != "" || s.GoType != nil || s.Discriminator != nil || len(s.AnyOf) > 0 || len(s.OneOf) > 0 || len(s.AllOf) > 0 || len(s.Enum) > 0 || len(s.PrefixItems) > 0 || len(s.Properties) > 0:
		return false
	case s.Type == "array":
		return looseSchema(s.Items)
	case s.Type == "" || s.Type == "object":
		return s.Items == nil && looseExtra(s.AdditionalProperties)
	}

	return false
}

// looseExtra reports whether a record's additionalProperties say nothing of what it holds: none, true, or a loose schema.
func looseExtra(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("true")):
		return true
	case raw[0] != '{':
		return false
	}

	var s openapi.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return false
	}

	return looseSchema(&s)
}
