package importer

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/openapi"
)

// foldParts rewrites the two ways a document builds one record from others, so the rest of the import meets neither. A record made
// of parts (allOf) becomes one plain record. For a service with TypedUnions, a record that only names its members by a field's
// value (a discriminator's mapping with no oneOf, as UniFi writes every choice) becomes that choice of its members.
func (im *importer) foldParts() {
	schemas := im.spec.Components.Schemas
	choices := im.mappedChoices()

	members := map[string]bool{}
	for _, refs := range choices {
		for _, ref := range refs {
			members[ref] = true
		}
	}

	// read from the schemas as the document has them, and only then put the folded ones in their place
	folded := map[string]*openapi.Schema{}
	for name, s := range schemas {
		// one part that is a reference and nothing else is a second name for it, unless a choice names this schema as a member:
		// then it is a record of its own, or the choice would be one of itself
		named := len(s.AllOf) == 1 && s.AllOf[0].Ref != "" && len(s.Properties) == 0 && !members[name]
		if len(s.AllOf) == 0 || named || !im.madeOfRecords(s, map[*openapi.Schema]bool{}) {
			continue
		}
		folded[name] = im.whole(s)
	}

	for name, refs := range choices {
		choice := *schemas[name]
		choice.Type, choice.Properties, choice.Required, choice.OneOf = "", nil, nil, nil
		for _, ref := range refs {
			choice.OneOf = append(choice.OneOf, &openapi.Schema{Ref: openapi.SchemaRefPrefix + ref})
		}
		folded[name] = &choice
	}
	if len(folded) == 0 {
		return
	}

	// in a copy, so the document handed in reads the same to whoever imports it next
	spec := *im.spec
	spec.Components.Schemas = maps.Clone(schemas)
	maps.Copy(spec.Components.Schemas, folded)
	im.spec = &spec
}

// mappedChoices is each record that is really a choice of others, with the members its discriminator names, in the order of the
// values that name them. None without TypedUnions, and a record is left as it is when a member is missing, is not a record, or is
// such a choice itself.
func (im *importer) mappedChoices() map[string][]string {
	schemas, choices := im.spec.Components.Schemas, map[string][]string{}
	if !im.cfg.TypedUnions {
		return choices
	}

	mapped := func(s *openapi.Schema) bool {
		return s != nil && s.Discriminator != nil && len(s.Discriminator.Mapping) > 0 && !s.IsUnion() && len(s.AllOf) == 0
	}
	for _, name := range openapi.SortedKeys(schemas) {
		s := schemas[name]
		if !mapped(s) {
			continue
		}

		var refs []string
		why := ""
		for _, kind := range openapi.SortedKeys(s.Discriminator.Mapping) {
			ref := strings.TrimPrefix(s.Discriminator.Mapping[kind], openapi.SchemaRefPrefix)
			switch member := schemas[ref]; {
			case member == nil:
				why = fmt.Sprintf("%q names %s, which the document does not have", kind, ref)
			case mapped(member):
				why = fmt.Sprintf("%q names %s, which is a choice of records itself", kind, ref)
			case !im.madeOfRecords(member, map[*openapi.Schema]bool{}):
				why = fmt.Sprintf("%q names %s, which is not a record", kind, ref)
			case !slices.Contains(refs, ref):
				refs = append(refs, ref)
			}
		}
		if why != "" {
			im.warn(fmt.Sprintf("%s is read as its own fields, not as the choice of records its %s names: %s", name, s.Discriminator.PropertyName, why))

			continue
		}
		choices[name] = refs
	}

	return choices
}

// madeOfRecords reports whether a schema is a record, or parts that are all records, however deep. within holds the schemas being
// looked into, so parts that come back to themselves are not records.
func (im *importer) madeOfRecords(s *openapi.Schema, within map[*openapi.Schema]bool) bool {
	if s == nil || within[s] || s.IsUnion() || s.IsEnum() || s.GoType != nil || len(s.PrefixItems) > 0 {
		return false
	}
	if s.Ref != "" {
		// a named map or list is no record, though it is written as an object
		to := im.spec.Components.Schemas[s.RefName()]

		return to != nil && (len(to.AllOf) > 0 || im.kindOf(s.RefName()) == kindObject) && im.madeOfRecords(to, within)
	}
	if len(s.AllOf) == 0 {
		return s.Type == openapi.TypeObject || s.Type == ""
	}

	within[s] = true
	defer delete(within, s)

	return !slices.ContainsFunc(s.AllOf, func(part *openapi.Schema) bool { return !im.madeOfRecords(part, within) })
}

// whole is a record made of parts as one plain record holding every part's properties. A property declared in place is the more
// exact, so it wins over one that comes from a part referred to (UniFi's members type what their base leaves open), and among
// those the first part keeps it.
func (im *importer) whole(s *openapi.Schema) *openapi.Schema {
	if len(s.AllOf) == 0 {
		return s
	}

	out := *s
	out.Type, out.AllOf, out.Properties, out.Required = openapi.TypeObject, nil, map[string]*openapi.Schema{}, nil
	add := func(part *openapi.Schema, wins bool) {
		for name, property := range part.Properties {
			if _, has := out.Properties[name]; wins || !has {
				out.Properties[name] = property
			}
		}
		for _, name := range part.Required {
			if !slices.Contains(out.Required, name) {
				out.Required = append(out.Required, name)
			}
		}
	}

	for _, part := range s.AllOf {
		if part.Ref != "" {
			add(im.whole(im.spec.Components.Schemas[part.RefName()]), false)
		}
	}
	for _, part := range s.AllOf {
		if part.Ref == "" {
			add(im.whole(part), true)
		}
	}
	add(s, true)

	return &out
}
