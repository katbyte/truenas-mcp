package importer

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/katbyte/pandorest/config"
	"github.com/katbyte/pandorest/definitions"
	"github.com/katbyte/pandorest/openapi"
)

// schemaKind classifies a named component schema.
type schemaKind int

const (
	kindObject schemaKind = iota
	kindEnum
	kindUnion
	// kindAlias is a named scalar, array or map; references to it are
	// replaced by the type it names (Emby's ProviderIdDictionary is a map).
	kindAlias
)

func (im *importer) kindOf(schemaName string) schemaKind {
	s := im.spec.Components.Schemas[schemaName]
	switch {
	case s == nil:
		return kindObject
	case s.IsEnum():
		return kindEnum
	case s.IsUnion():
		return kindUnion
	case s.RefName() != "" && len(s.Properties) == 0:
		// a second name for another schema (Forgejo's CreatePullReviewCommentOptions): the one it names, not an empty struct
		return kindAlias
	case len(s.Properties) > 0 && openapi.Labelled(maps.Keys(s.Properties)):
		// a record keyed by labels is a map, resolved where it is referenced
		return kindAlias
	case len(s.Properties) == 0 && len(s.AdditionalProperties) > 0 && string(s.AdditionalProperties) != "false":
		// a named map (Emby's ProviderIdDictionary): the map, not an empty struct
		return kindAlias
	case s.Type == openapi.TypeObject || s.Type == "" || len(s.Properties) > 0:
		return kindObject
	default:
		return kindAlias
	}
}

// namesItself reports whether a schema that is only a second name for another comes back to itself by the names it follows.
func (im *importer) namesItself(name string) bool {
	seen := map[string]bool{}
	for {
		s := im.spec.Components.Schemas[name]
		if s == nil || s.RefName() == "" || len(s.Properties) > 0 {
			return false
		}
		if seen[name] {
			return true
		}
		seen[name], name = true, s.RefName()
	}
}

// typeRef maps a schema to a definition type. owner and field name the
// enclosing model and property so an inline object becomes a model of its own
// named <Owner><Field>.
func (im *importer) typeRef(s *openapi.Schema, owner, field string) definitions.TypeRef {
	if s == nil {
		return definitions.TypeRef{Type: definitions.Any}
	}
	if s.GoType != nil {
		name := s.GoType.Name
		if name == "" {
			im.fail(fmt.Sprintf("%s.%s: held as a Go type with no name", owner, field))
		}
		if strings.Contains(name, definitions.OwnItem) {
			// the field's own type, or a list's element, as the package names it, so a type wrapping it survives a renaming
			bare := *s
			bare.GoType = nil
			own := im.typeRef(&bare, owner, field)
			if own.Type == definitions.List && own.NestedItem != nil {
				own = *own.NestedItem
			}
			item, ok := ownName(own)
			if !ok {
				im.fail(fmt.Sprintf("%s.%s: %s stands for the field's own type, which is %s, not one a name can stand for", owner, field, definitions.OwnItem, own))
			}
			name = strings.ReplaceAll(name, definitions.OwnItem, item)
		}

		return definitions.TypeRef{Type: definitions.Named, GoType: name, Import: s.GoType.Import}
	}
	if ref := s.RefName(); ref != "" {
		if _, ok := im.spec.Components.Schemas[ref]; !ok {
			im.fail(fmt.Sprintf("%s.%s: $ref to undefined schema %q", owner, field, ref))
			return definitions.TypeRef{Type: definitions.Any}
		}
		if im.namesItself(ref) {
			im.fail(fmt.Sprintf("%s.%s: schema %q names only itself, by way of the schemas it names", owner, field, ref))
			return definitions.TypeRef{Type: definitions.Any}
		}
		if im.kindOf(ref) == kindAlias {
			return im.typeRef(im.spec.Components.Schemas[ref], owner, field)
		}
		return reference(typeName(ref))
	}
	if s.IsUnion() && im.typedUnion(s) {
		// a choice of records declared inline is a union model named for the place it sits in, as an inline object is
		name := owner + field
		im.claimName(name, "inline union "+name)
		if im.models[name] == nil {
			im.models[name] = im.unionModel(name, "", s)
		}

		return reference(name)
	}
	if s.IsUnion() || len(s.AllOf) > 1 {
		return definitions.TypeRef{Type: definitions.RawObject}
	}

	switch s.Type {
	case openapi.TypeString:
		return im.stringType(s)
	case openapi.TypeInteger:
		return im.integerType(s)
	case openapi.TypeNumber:
		switch s.Format {
		case openapi.FormatAsText:
			return definitions.TypeRef{Type: definitions.TextNumber}
		case openapi.FormatUnixFloat:
			return definitions.TypeRef{Type: definitions.UnixFloat}
		case "float":
			return definitions.TypeRef{Type: definitions.Float}
		}
		return definitions.TypeRef{Type: definitions.Double}
	case openapi.TypeBoolean:
		if im.cfg.Flags {
			return definitions.TypeRef{Type: definitions.Flag}
		}

		return definitions.TypeRef{Type: definitions.Boolean}
	case openapi.TypeArray:
		if len(s.PrefixItems) > 0 && im.cfg.Tuples {
			// a list of set length is a record named for the place it sits in, as an inline object is
			name := owner + field
			im.claimName(name, "inline list "+name)
			if im.models[name] == nil {
				im.tupleModel(name, s)
			}

			return reference(name)
		}
		item := im.typeRef(s.Items, owner, field)
		return definitions.TypeRef{Type: definitions.List, NestedItem: &item}
	case openapi.TypeObject, "":
		if len(s.Properties) > 0 && openapi.Labelled(maps.Keys(s.Properties)) {
			// a record keyed by labels, as TrueNAS's "TLS Client (e.g. Syslog, LDAP, KMIP) - EC", is a map of the one shape its values share,
			// or of anything
			item := definitions.TypeRef{Type: definitions.Any}
			if shared := sharedValue(s); shared != nil {
				item = im.typeRef(shared, owner, field)
			}

			return definitions.TypeRef{Type: definitions.Dictionary, NestedItem: &item}
		}
		if len(s.Properties) > 0 {
			name := owner + field
			im.addInlineModel(name, s)
			return reference(name)
		}
		if add, ok := s.Additional(); ok {
			item := im.typeRef(add, owner, field)
			return definitions.TypeRef{Type: definitions.Dictionary, NestedItem: &item}
		}
		if s.Type == openapi.TypeObject {
			return definitions.TypeRef{Type: definitions.Dictionary, NestedItem: &definitions.TypeRef{Type: definitions.Any}}
		}
		return definitions.TypeRef{Type: definitions.Any}
	default:
		im.warn(fmt.Sprintf("unknown schema type %q for %s.%s; using Any", s.Type, owner, field))
		return definitions.TypeRef{Type: definitions.Any}
	}
}

func reference(name string) definitions.TypeRef {
	return definitions.TypeRef{Type: definitions.Reference, ReferenceName: name}
}

// sharedValue is the one schema every property of a record has, and its other keys too when it allows them, or nil when they differ.
func sharedValue(s *openapi.Schema) *openapi.Schema {
	values := make([]*openapi.Schema, 0, len(s.Properties)+1)
	for _, p := range openapi.SortedKeys(s.Properties) {
		values = append(values, s.Properties[p])
	}
	if add, ok := s.Additional(); ok {
		values = append(values, add)
	}

	first, err := json.Marshal(values[0])
	if err != nil {
		return nil
	}
	for _, v := range values[1:] {
		if b, err := json.Marshal(v); err != nil || !bytes.Equal(b, first) {
			return nil
		}
	}

	return values[0]
}

// ownName is a type's name as the package writes it in a field, for a named type to stand in for: a model, enum or id by name,
// a primitive by Go's; a date, a list, a map or raw JSON has no one name and answers false.
func ownName(t definitions.TypeRef) (string, bool) {
	switch t.Type {
	case definitions.Reference, definitions.ID:
		return t.ReferenceName, true
	case definitions.String:
		return "string", true
	case definitions.Integer:
		return "int", true
	case definitions.Integer64:
		return "int64", true
	case definitions.Float:
		return "float32", true
	case definitions.Double:
		return "float64", true
	case definitions.Boolean:
		return "bool", true
	case definitions.Flag:
		return "client.Flag", true
	case definitions.TextInteger:
		return "client.Integer", true
	case definitions.TextNumber:
		return "client.Decimal", true
	default:
		return "", false
	}
}

// importSchemas turns every component schema into a model or constant.
func (im *importer) importSchemas() {
	for _, schemaName := range openapi.SortedKeys(im.spec.Components.Schemas) {
		s := im.spec.Components.Schemas[schemaName]
		name := typeName(schemaName)
		switch im.kindOf(schemaName) {
		case kindEnum:
			im.claimName(name, "schema "+schemaName)
			im.constants[name] = im.constant(name, schemaName, s)
		case kindUnion:
			im.claimName(name, "schema "+schemaName)
			im.models[name] = im.unionModel(name, schemaName, s)
		case kindAlias:
			// resolved where it is referenced
		default:
			im.claimName(name, "schema "+schemaName)
			m := im.objectModel(name, schemaName, s)
			m.WrittenWhole = slices.Contains(im.cfg.WrittenWhole, schemaName)
			im.models[name] = &m
		}
	}

	for _, schemaName := range im.cfg.WrittenWhole {
		if s := im.spec.Components.Schemas[schemaName]; s == nil || im.kindOf(schemaName) != kindObject {
			im.fail(fmt.Sprintf("the config's WrittenWhole names %s, and the document has no object schema by that name: change or remove the entry", schemaName))
		}
	}

	if im.cfg.Settings != "" {
		im.markSettings(im.cfg.Settings)
	}
}

// markSettings marks the record the config's Settings names, failing the import unless it has what the setting helpers read: a text
// name and type, a value of any kind, and selectOptions, a list of records each with a text name and a value.
func (im *importer) markSettings(schemaName string) {
	m := im.models[typeName(schemaName)]
	if im.spec.Components.Schemas[schemaName] == nil || im.kindOf(schemaName) != kindObject || m == nil {
		im.fail(fmt.Sprintf("the config's Settings names %s, and the document has no object schema by that name: change or remove it", schemaName))
		return
	}

	field := func(m *definitions.Model, jsonName string) *definitions.TypeRef {
		for i := range m.Fields {
			if m.Fields[i].JSONName == jsonName {
				return &m.Fields[i].Type
			}
		}

		return nil
	}
	is := func(t *definitions.TypeRef, kind definitions.ObjectType) bool { return t != nil && t.Type == kind }

	var option *definitions.Model
	if options := field(m, "selectOptions"); is(options, definitions.List) && is(options.NestedItem, definitions.Reference) {
		option = im.models[options.NestedItem.ReferenceName]
	}

	switch {
	case !is(field(m, "name"), definitions.String) || !is(field(m, "type"), definitions.String) || !is(field(m, "value"), definitions.Any):
		im.fail(fmt.Sprintf("the config's Settings names %s, which needs a text name and type and a value of any kind", schemaName))
	case option == nil || !is(field(option, "name"), definitions.String) || field(option, "value") == nil:
		im.fail(fmt.Sprintf("the config's Settings names %s, which needs selectOptions, a list of records each with a text name and a value", schemaName))
	default:
		m.Settings = true
	}
}

// claimName records a Go type name, failing the import when two schemas (or
// a schema and an inline object) would declare the same type.
func (im *importer) claimName(name, origin string) {
	if prev, ok := im.typeNames[name]; ok {
		im.fail(fmt.Sprintf("type %s is declared by both %s and %s", name, prev, origin))
		return
	}
	im.typeNames[name] = origin
}

func (im *importer) addInlineModel(name string, s *openapi.Schema) {
	origin := "inline object " + name
	if prev, ok := im.typeNames[name]; ok && prev == origin {
		return // the object references itself, and is already being built
	}
	// a component schema of the same name is a clash to fail on, not a model
	// to silently hand the operation instead of its own
	im.claimName(name, origin)
	if im.models[name] != nil {
		return
	}
	m := &definitions.Model{Name: name, Description: cleanText(s.Description)}
	im.models[name] = m // reserve first: the object may reference itself
	*m = im.objectModel(name, "", s)
}

// objectModel builds the fields of an object schema.
func (im *importer) objectModel(name, schemaName string, s *openapi.Schema) definitions.Model {
	m := definitions.Model{Name: name, SchemaName: schemaName, Description: cleanText(s.Description), Learned: s.Learned}
	seen := map[string]string{}
	// a property with a leading underscore goes last, so that beside its
	// plain twin (TMDB's "_id" and "id") the plain one keeps the plain name
	// and the other takes an Underscore prefix, rather than the plain one
	// being dropped
	underscored := func(p string) int {
		if strings.HasPrefix(p, "_") {
			return 1
		}

		return 0
	}
	props := openapi.SortedKeys(s.Properties)
	slices.SortStableFunc(props, func(a, b string) int { return cmp.Compare(underscored(a), underscored(b)) })
	for _, prop := range props {
		ps := s.Properties[prop]
		fname := fieldName(prop)
		if _, taken := seen[fname]; taken && strings.HasPrefix(prop, "_") {
			fname = "Underscore" + fname
		}
		if prev, ok := seen[fname]; ok {
			im.warn(fmt.Sprintf("%s: properties %q and %q are both field %s; %q skipped", name, prev, prop, fname, prop))
			continue
		}
		seen[fname] = prop
		// a run of numbered keys is a map by number: none of them need be there, so it is never required
		numbered := ps.Numbered && strings.HasSuffix(prop, openapi.NumberedMark) && prop != openapi.NumberedMark
		typ := im.typeRef(ps, name, fname)
		m.Fields = append(m.Fields, definitions.Field{
			Name:        fname,
			JSONName:    prop,
			Description: cleanText(ps.Description),
			Type:        typ,
			Nullable:    ps.Nullable && !numbered,
			Required:    im.cfg.SendRequired && slices.Contains(s.Required, prop) && !numbered,
			Numbered:    numbered,
			// kept only in the records a request sends, once those are known (sendEmptyLists)
			SendsEmpty: im.cfg.SendEmptyLists && typ.Type == definitions.List && slices.Contains(s.Required, prop) && !ps.Nullable && !numbered,
		})
	}
	if _, others := s.Additional(); others && im.cfg.ExtraKeys && len(m.Fields) > 0 {
		m.ExtraKeys = true
	}

	return m
}

// constant builds a string enum.
func (im *importer) constant(name, schemaName string, s *openapi.Schema) *definitions.Constant {
	c := &definitions.Constant{Name: name, SchemaName: schemaName, Description: cleanText(s.Description)}
	seen := map[string]string{}
	for _, v := range s.EnumValues() {
		cname := name + valueWord(v)
		if _, ok := seen[cname]; ok {
			// a value whose plain name another has ("!data" beside "data") is spelled out before it is given up on
			cname = name + spelledWord(v)
		}
		if prev, ok := seen[cname]; ok {
			im.warn(fmt.Sprintf("%s: values %q and %q are both %s; %q skipped", name, prev, v, cname, v))
			continue
		}
		seen[cname] = v
		c.Values = append(c.Values, definitions.ConstantValue{Name: cname, Value: v})
	}

	return c
}

// valueWord is the word a value adds to its enum's name: its letters and digits, and Empty for "" (TrueNAS's tls_policy has
// no policy as ""), which would otherwise be the enum's own name.
func valueWord(v string) string {
	if strings.TrimSpace(v) == "" {
		return "Empty"
	}

	return openapi.Camel(v)
}

// spelledWord is a value's word with the signs Camel drops spelled out, for a value its plain word does not tell from another:
// "!" is Not, "+" is Plus, "&" is And, "/" is Or.
func spelledWord(v string) string {
	return openapi.Camel(strings.NewReplacer("!", " not ", "+", " plus ", "&", " and ", "/", " or ").Replace(v))
}

// unionModel records a oneOf/anyOf schema: raw JSON naming the variants, which the caller decodes; for a service with
// TypedUnions whose variants are all records of the document, the members too, each with the value of the field the
// records name themselves by where the document says which (its discriminator), so the generated type hands the record over
// as the member asked for.
func (im *importer) unionModel(name, schemaName string, s *openapi.Schema) *definitions.Model {
	m := &definitions.Model{Name: name, SchemaName: schemaName, Description: cleanText(s.Description)}
	for _, v := range slices.Concat(s.OneOf, s.AnyOf) {
		if ref := v.RefName(); ref != "" {
			m.Union = append(m.Union, typeName(ref))
		} else {
			m.Union = append(m.Union, "<inline "+strings.TrimSpace(v.Type+" "+v.Format)+">")
		}
	}
	if !im.typedUnion(s) {
		return m
	}

	// every kind the document sends to a member, in order, so the output is the same run to run
	byRef := map[string][]string{}
	if s.Discriminator != nil {
		m.Discriminator = s.Discriminator.PropertyName
		for _, kind := range openapi.SortedKeys(s.Discriminator.Mapping) {
			ref := strings.TrimPrefix(s.Discriminator.Mapping[kind], openapi.SchemaRefPrefix)
			byRef[ref] = append(byRef[ref], kind)
		}
	}
	for _, v := range slices.Concat(s.OneOf, s.AnyOf) {
		if ref := v.RefName(); ref == "" || im.kindOf(ref) != kindObject {
			// a plain value, for a service with MixedUnions; a list of records declared inline is named for the union
			value := im.typeRef(v, name, "Item")
			member := definitions.Member{Value: &value}
			if values := v.EnumValues(); value.Type == definitions.String && len(values) == 1 {
				member.Is = values[0]
			}
			m.Members = append(m.Members, member)

			continue
		}
		m.Members = append(m.Members, definitions.Member{Model: typeName(v.RefName()), Kinds: byRef[v.RefName()]})
	}

	return m
}

// typedUnion reports whether a union is a type of its own: every member a record of the document, for a service with
// TypedUnions, or a mix of records and plain values each of its own kind, for one with MixedUnions.
func (im *importer) typedUnion(s *openapi.Schema) bool {
	return im.cfg.TypedUnions && im.memberRefs(s) || im.cfg.MixedUnions && im.mixedMembers(s)
}

// mixedMembers reports whether a union is records and plain values, one or more of them plain, that can be told apart by how
// the value is written: no two plain ones of one kind (text, a number, true or false, a list, a map).
func (im *importer) mixedMembers(s *openapi.Schema) bool {
	seen := map[string]bool{}
	for _, v := range slices.Concat(s.OneOf, s.AnyOf) {
		kind := im.valueKind(v)
		switch {
		case kind == "":
			return false
		case kind == "record":
			continue
		case seen[kind]:
			return false
		}
		seen[kind] = true
	}

	return len(seen) > 0
}

// valueKind is how a union's member is written: "record" for a record of the document, "text", "number", "boolean", "list" or
// "map" for a plain value, and "" for one that cannot be a member (a record declared inline, a union, anything).
func (im *importer) valueKind(v *openapi.Schema) string {
	if ref := v.RefName(); ref != "" {
		switch im.kindOf(ref) {
		case kindObject:
			return "record"
		case kindEnum:
			return "text"
		case kindAlias:
			return im.valueKind(im.spec.Components.Schemas[ref])
		default:
			return ""
		}
	}
	switch {
	case v.IsUnion() || len(v.AllOf) > 0 || v.GoType != nil:
		return ""
	case v.Type == openapi.TypeString:
		return "text"
	case v.Type == openapi.TypeInteger || v.Type == openapi.TypeNumber:
		return "number"
	case v.Type == openapi.TypeBoolean:
		return "boolean"
	case v.Type == openapi.TypeArray:
		return "list"
	case v.Type == openapi.TypeObject && len(v.Properties) == 0:
		if _, ok := v.Additional(); ok || v.AdditionalProperties == nil {
			return "map"
		}
	}

	return ""
}

// tupleModel records a list of set length as a record, one field per item in order, named by the item's name where the
// document gives one and Item1, Item2 otherwise.
func (im *importer) tupleModel(name string, s *openapi.Schema) {
	m := &definitions.Model{Name: name, Description: cleanText(s.Description), Tuple: true}
	im.models[name] = m // reserve first: an item may hold the list itself
	seen := map[string]bool{}
	for i, item := range s.PrefixItems {
		fname := fmt.Sprintf("Item%d", i+1)
		if named := fieldName(item.Name); item.Name != "" && !seen[named] {
			fname = named
		}
		seen[fname] = true
		m.Fields = append(m.Fields, definitions.Field{Name: fname, JSONName: strconv.Itoa(i), Description: cleanText(item.Description), Type: im.typeRef(item, name, fname), Nullable: item.Nullable, Required: true})
	}
}

// memberRefs reports whether every variant of a union is a record of the document, which a typed union needs: one that is a
// string or a list among records stays raw JSON.
func (im *importer) memberRefs(s *openapi.Schema) bool {
	variants := slices.Concat(s.OneOf, s.AnyOf)
	if len(variants) == 0 {
		return false
	}
	for _, v := range variants {
		ref := v.RefName()
		if ref == "" || im.spec.Components.Schemas[ref] == nil || im.kindOf(ref) != kindObject {
			return false
		}
	}

	return true
}

// integerType is an integer schema as the SDK holds it: a date a workaround declared in seconds or milliseconds since 1970 as Unix or
// UnixMilli, an int64 where the document says so, and otherwise an int, or an int64 for one given no size when the service holds those wide.
func (im *importer) integerType(s *openapi.Schema) definitions.TypeRef {
	switch s.Format {
	case openapi.FormatAsText:
		return definitions.TypeRef{Type: definitions.TextInteger}
	case openapi.FormatUnixSeconds:
		return definitions.TypeRef{Type: definitions.UnixSeconds}
	case openapi.FormatUnixMillis:
		return definitions.TypeRef{Type: definitions.UnixMillis}
	case "int64":
		return definitions.TypeRef{Type: definitions.Integer64}
	case "":
		return definitions.TypeRef{Type: im.plainInteger()}
	}

	return definitions.TypeRef{Type: definitions.Integer}
}

// plainInteger is what holds a whole number the document gives no size: an int, or an int64 for a service that sets Int64 and for a Proxmox
// document, whose sizes and counts are 64-bit on the server.
func (im *importer) plainInteger() definitions.ObjectType {
	if im.cfg.Int64 || im.cfg.Document == config.ProxmoxDocument {
		return definitions.Integer64
	}

	return definitions.Integer
}

// stringType is a string schema as the SDK holds it: a date-time or a date
// as Time or Day when the service gives the layouts, a string otherwise.
func (im *importer) stringType(s *openapi.Schema) definitions.TypeRef {
	switch {
	case s.Format == "date-time" && im.cfg.Dates.Send != "":
		return definitions.TypeRef{Type: definitions.DateTime}
	case s.Format == "date" && im.cfg.Days.Send != "":
		return definitions.TypeRef{Type: definitions.Date}
	}

	return definitions.TypeRef{Type: definitions.String}
}
