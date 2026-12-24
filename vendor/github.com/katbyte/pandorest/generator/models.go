package generator

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/definitions"
	"github.com/katbyte/pandorest/openapi"
)

func (g *gen) modelFile(m *definitions.Model) string {
	g.declare(m.Name, "model "+m.Name)

	var b strings.Builder
	switch {
	case mixed(m):
		said := make([]string, 0, len(m.Members))
		for _, member := range m.Members {
			_, words := g.memberName(member)
			if member.Is != "" {
				words = fmt.Sprintf("%q", member.Is)
			}
			said = append(said, words)
		}
		fmt.Fprintf(&b, "// %s is one of several kinds of value, held as it came: %s.\n", m.Name, strings.Join(said, ", "))
		b.WriteString("// Each As method hands the value over as that kind, or an error for a value of another. One is built from a value with\n// client.UnionOf.\n")
	case len(m.Members) > 0:
		fmt.Fprintf(&b, "// %s is one of several records, held as it came: ", m.Name)
		members := make([]string, 0, len(m.Members))
		for _, member := range m.Members {
			if len(member.Kinds) > 0 {
				members = append(members, fmt.Sprintf("%s (%s %s)", g.typeName(member.Model), m.Discriminator, strings.Join(quotedWords(member.Kinds), ", ")))
			} else {
				members = append(members, g.typeName(member.Model))
			}
		}
		b.WriteString(strings.Join(members, ", ") + ".\n")
		if m.Discriminator != "" {
			fmt.Fprintf(&b, "// Kind is the %q the record names itself by, and each As method hands the record over as that member, or an\n// error for a record of another kind. One is built from a member with client.UnionOf.\n", m.Discriminator)
		} else {
			b.WriteString("// Each As method hands the record over as that member, decoded strictly, so a record of another member's shape is an\n// error naming the key the member has no field for. One is built from a member with client.UnionOf.\n")
		}
	case len(m.Union) > 0:
		fmt.Fprintf(&b, "// %s is the %q schema, a oneOf/anyOf union kept as raw JSON;\n", m.Name, m.SchemaName)
		fmt.Fprintf(&b, "// decode it into one of: %s.\n", strings.Join(m.Union, ", "))
	case m.Tuple:
		fmt.Fprintf(&b, "// %s is a list of %d items read into a record, one field per item in order.\n", m.Name, len(m.Fields))
	case m.Learned:
		fmt.Fprintf(&b, "// %s is what a real server was seen to answer, which the document does not say.\n", m.Name)
	case m.SchemaName != "":
		fmt.Fprintf(&b, "// %s is the %q schema.\n", m.Name, m.SchemaName)
	default:
		fmt.Fprintf(&b, "// %s is an object the document declares inline.\n", m.Name)
	}
	if m.Description != "" {
		b.WriteString("//\n")
		b.WriteString(comment("", m.Description))
	}

	switch {
	case len(m.Members) > 0:
		fmt.Fprintf(&b, "type %s struct {\n\tclient.Union\n}\n", m.Name)
		if m.Discriminator != "" {
			fmt.Fprintf(&b, "\n// Kind is the %q the record names itself by, \"\" for a union holding nothing.\nfunc (u %s) Kind() string { return u.Union.Kind(%q) }\n", m.Discriminator, m.Name, m.Discriminator)
		}
		for _, member := range m.Members {
			if member.Value != nil && member.Is != "" {
				word := isWord(member.Is)
				g.declare(m.Name+".Is"+word, "model "+m.Name)
				g.declare(m.Name+word, "model "+m.Name)
				fmt.Fprintf(&b, "\n// Is%s reports whether the value is %q.\nfunc (u %s) Is%s() bool { return client.UnionIs(u.Union, %q) }\n", word, member.Is, m.Name, word, member.Is)
				fmt.Fprintf(&b, "\n// %s%s is the value %q.\nfunc %s%s() %s { return %s{Union: client.UnionOfValue(%q)} }\n", m.Name, word, member.Is, m.Name, word, m.Name, m.Name, member.Is)

				continue
			}
			if member.Value != nil {
				word, said := g.memberName(member)
				typ := g.goType(*member.Value)
				g.declare(m.Name+".As"+word, "model "+m.Name)
				fmt.Fprintf(&b, "\n// As%s hands the value over as %s.\nfunc (u %s) As%s() (%s, error) { return client.UnionAs[%s](u.Union, \"\") }\n", word, said, m.Name, word, typ, typ)
				if plainValue(*member.Value, g.constants) {
					g.declare(m.Name+"Of"+word, "model "+m.Name)
					fmt.Fprintf(&b, "\n// %sOf%s holds %s.\nfunc %sOf%s(v %s) %s { return %s{Union: client.UnionOfValue(v)} }\n", m.Name, word, said, m.Name, word, typ, m.Name, m.Name)
				}

				continue
			}
			typ := g.typeName(member.Model)
			g.declare(m.Name+".As"+typ, "model "+m.Name)
			kinds := append([]string{fmt.Sprintf("%q", m.Discriminator)}, quotedWords(member.Kinds)...)
			fmt.Fprintf(&b, "\n// As%s hands the record over as a %s.\nfunc (u %s) As%s() (%s, error) { return client.UnionAs[%s](u.Union, %s) }\n", typ, typ, m.Name, typ, typ, typ, strings.Join(kinds, ", "))
		}
	case len(m.Union) > 0:
		fmt.Fprintf(&b, "type %s = json.RawMessage\n", m.Name)
	case len(m.Fields) == 0:
		fmt.Fprintf(&b, "type %s struct{}\n", m.Name) // gofumpt's spelling of an empty struct
	case m.Tuple:
		fmt.Fprintf(&b, "type %s struct {\n", m.Name)
		items, places := make([]string, 0, len(m.Fields)), make([]string, 0, len(m.Fields))
		for i := range m.Fields {
			f := &m.Fields[i]
			if i > 0 && f.Description != "" {
				b.WriteString("\n")
			}
			b.WriteString(comment("\t", f.Description))
			fmt.Fprintf(&b, "\t%s %s\n", f.Name, g.fieldType(m, f))
			items, places = append(items, "m."+f.Name), append(places, "&m."+f.Name)
		}
		b.WriteString("}\n")
		fmt.Fprintf(&b, "\n// MarshalJSON writes the record as the list it came as.\nfunc (m %s) MarshalJSON() ([]byte, error) { return client.MarshalTuple(%s) }\n", m.Name, strings.Join(items, ", "))
		fmt.Fprintf(&b, "\n// UnmarshalJSON reads the list into the record, item by item.\nfunc (m *%s) UnmarshalJSON(data []byte) error { return client.UnmarshalTuple(data, %s) }\n", m.Name, strings.Join(places, ", "))
	default:
		fmt.Fprintf(&b, "type %s struct {\n", m.Name)
		for i := range m.Fields {
			f := &m.Fields[i]
			if i > 0 && f.Description != "" {
				b.WriteString("\n")
			}
			b.WriteString(comment("\t", f.Description))
			if f.Numbered {
				fmt.Fprintf(&b, "\t%s %s `json:\"-\"`\n", f.Name, g.fieldType(m, f))

				continue
			}
			fmt.Fprintf(&b, "\t%s %s `json:%q`\n", f.Name, g.fieldType(m, f), g.fieldTag(m, f))
		}
		if m.ExtraKeys {
			fmt.Fprintf(&b, "\n\t// %s holds the keys the record has beyond the fields above, read and written with the rest; a key a field has is the\n", extraField(m))
			b.WriteString("\t// field's. A number read is a json.Number, so it is written back as it came.\n")
			fmt.Fprintf(&b, "\t%s map[string]any `json:\"-\" pandorest:\"extra\"`\n", extraField(m))
		}
		b.WriteString("}\n")
		b.WriteString(g.extraMethods(m))
		b.WriteString(g.accessors(m))
		b.WriteString(g.commandReaders(m))
		b.WriteString(g.settingHelpers(m))
		b.WriteString(g.copyMethods(m))
	}

	return g.fileHeader(b.String())
}

// settingHelpers are, for the record a server keeps one of a thing's settings in, the functions that read one from a list of them by
// name and set them by name, each value made what its setting holds.
func (g *gen) settingHelpers(m *definitions.Model) string {
	if !m.Settings {
		return ""
	}
	option := ""
	for i := range m.Fields {
		if f := &m.Fields[i]; f.JSONName == "selectOptions" && f.Type.NestedItem != nil {
			option = f.Type.NestedItem.ReferenceName
		}
	}
	name, kind, value, options := g.fieldFor(m.Name, "name"), g.fieldFor(m.Name, "type"), g.fieldFor(m.Name, "value"), g.fieldFor(m.Name, "selectOptions")
	optionName, optionValue := g.fieldFor(option, "name"), g.fieldFor(option, "value")

	named, set := m.Name+"Named", "Set"+m.Name+"s"
	for _, fn := range []string{named, m.Name + "Text", m.Name + "Number", m.Name + "Numbers", set} {
		g.declare(fn, "model "+m.Name)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n// %s is the one of the settings with the name, ignoring case and underscores, or nil.\n", named)
	fmt.Fprintf(&b, "func %s(settings []%s, name string) *%s {\n\tfor i := range settings {\n", named, m.Name, m.Name)
	fmt.Fprintf(&b, "\t\tif client.SameSetting(settings[i].%s, name) {\n\t\t\treturn &settings[i]\n\t\t}\n\t}\n\n\treturn nil\n}\n", name)

	for _, reader := range []struct{ suffix, says, returns, call, none string }{
		{"Text", "as text, \"\" when it has none", "string", "SettingText", `""`},
		{"Number", "as a number, and whether it holds one", "(float64, bool)", "SettingNumber", "0, false"},
		{"Numbers", "as a list of whole numbers", "[]int", "SettingNumbers", "nil"},
	} {
		fmt.Fprintf(&b, "\n// %s%s is the value of the one of the settings with the name %s.\n", m.Name, reader.suffix, reader.says)
		fmt.Fprintf(&b, "func %s%s(settings []%s, name string) %s {\n", m.Name, reader.suffix, m.Name, reader.returns)
		fmt.Fprintf(&b, "\tif s := %s(settings, name); s != nil {\n\t\treturn client.%s(s.%s)\n\t}\n\n\treturn %s\n}\n", named, reader.call, value, reader.none)
	}

	fmt.Fprintf(&b, "\n// %s sets each of the settings values names to its value, made what the setting holds as client.SettingValue makes it. A\n", set)
	b.WriteString("// name no setting has is an error listing the ones there are, so a typo cannot quietly save nothing.\n")
	fmt.Fprintf(&b, "func %s(settings []%s, values map[string]any) error {\n\tfor _, name := range slices.Sorted(maps.Keys(values)) {\n", set, m.Name)
	fmt.Fprintf(&b, "\t\ts := %s(settings, name)\n\t\tif s == nil {\n\t\t\thave := make([]string, 0, len(settings))\n", named)
	fmt.Fprintf(&b, "\t\t\tfor i := range settings {\n\t\t\t\tif !strings.EqualFold(settings[i].%s, \"info\") {\n\t\t\t\t\thave = append(have, settings[i].%s)\n\t\t\t\t}\n\t\t\t}\n\n", kind, name)
	b.WriteString("\t\t\treturn fmt.Errorf(\"no setting %q (have: %s)\", name, strings.Join(have, \", \"))\n\t\t}\n\n")
	fmt.Fprintf(&b, "\t\tchoices := make([]client.Choice, 0, len(s.%s))\n\t\tfor _, o := range s.%s {\n", options, options)
	fmt.Fprintf(&b, "\t\t\tchoices = append(choices, client.Choice{Name: o.%s, Value: o.%s})\n\t\t}\n", optionName, optionValue)
	fmt.Fprintf(&b, "\t\tv, err := client.SettingValue(s.%s, choices, values[name])\n\t\tif err != nil {\n\t\t\treturn fmt.Errorf(\"setting %%s: %%w\", s.%s, err)\n\t\t}\n", kind, name)
	fmt.Fprintf(&b, "\t\ts.%s = v\n\t}\n\n\treturn nil\n}\n", value)

	return b.String()
}

// commandReaders are, on the record a command set's Get answers, an As method per command that reads the body the command was queued
// with back as the command's own type, for a set that names the field the body is in.
func (g *gen) commandReaders(m *definitions.Model) string {
	var b strings.Builder
	for _, queue := range g.svc.Operations() {
		set := queue.Commands
		if set == nil || set.Body == "" {
			continue
		}
		get := g.operationNamed(set.Get)
		if get == nil || get.Response == nil || get.Response.Type.ReferenceName != m.Name {
			continue
		}

		name, held := g.valueOf("m", m.Name, g.fieldFor(m.Name, "name"))
		if held != "string" {
			name = "string(" + name + ")"
		}
		body, _ := g.valueOf("m", m.Name, g.fieldFor(m.Name, set.Body))

		var commands []*definitions.Operation
		for _, o := range g.svc.Operations() {
			if o.Command != "" && o.Method == queue.Method && o.Path == queue.Path {
				commands = append(commands, o)
			}
		}
		slices.SortFunc(commands, func(a, b *definitions.Operation) int { return cmp.Compare(a.Command, b.Command) })

		for _, o := range commands {
			typ := g.goType(o.Request.Type)
			g.declare(m.Name+".As"+typ, "model "+m.Name)
			fmt.Fprintf(&b, "\n// As%s reads the body the command was queued with as the %s command, or an error for another command.\n", typ, o.Command)
			fmt.Fprintf(&b, "func (m %s) As%s() (%s, error) {\n\treturn client.CommandAs[%s](%s, %q, %s)\n}\n", m.Name, typ, typ, typ, name, o.Command, body)
		}
	}

	return b.String()
}

// extraField is the field a record keeps its other keys in: Extra, or OtherKeys where the document has a field called Extra.
func extraField(m *definitions.Model) string {
	if slices.ContainsFunc(m.Fields, func(f definitions.Field) bool { return f.Name == "Extra" }) {
		return "OtherKeys"
	}

	return "Extra"
}

// extraMethods read and write a record that keeps keys beyond its fields, or numbered keys, or that sends a list as [] when it holds
// nothing, through a copy of its type with no methods, so the fields are read and written as any record's are.
func (g *gen) extraMethods(m *definitions.Model) string {
	// each list the server must be sent, made an empty one where it is nil: the record is a copy, so the caller's is left as it was
	var filled strings.Builder
	for i := range m.Fields {
		if f := &m.Fields[i]; f.SendsEmpty {
			fmt.Fprintf(&filled, "\tif m.%[1]s == nil {\n\t\tm.%[1]s = %[2]s{}\n\t}\n", f.Name, g.fieldType(m, f))
		}
	}
	fill := filled.String()

	// each field of numbered keys, named for the base client: net0, net1 and so on into m.NetN
	var named strings.Builder
	for _, f := range m.Fields {
		if f.Numbered {
			fmt.Fprintf(&named, ", client.Numbered(%q, &m.%s)", strings.TrimSuffix(f.JSONName, definitions.NumberedMark), f.Name)
		}
	}
	numbered := named.String()

	var b strings.Builder
	switch {
	case m.ExtraKeys:
		extra := extraField(m)
		fmt.Fprintf(&b, "\n// MarshalJSON writes the record's fields and its %s keys.\n", extra)
		fmt.Fprintf(&b, "func (m %s) MarshalJSON() ([]byte, error) {\n\ttype plain %s\n%s\n\treturn client.MarshalExtra(plain(m), m.%s%s)\n}\n", m.Name, m.Name, fill, extra, numbered)
		fmt.Fprintf(&b, "\n// UnmarshalJSON reads the record's fields, and the keys no field has into %s.\n", extra)
		fmt.Fprintf(&b, "func (m *%s) UnmarshalJSON(data []byte) (err error) {\n\ttype plain %s\n\tm.%s, err = client.UnmarshalExtra(data, (*plain)(m)%s)\n\n\treturn err\n}\n", m.Name, m.Name, extra, numbered)
	case numbered != "":
		b.WriteString("\n// MarshalJSON writes the record's fields, and each numbered key under its name and number.\n")
		fmt.Fprintf(&b, "func (m %s) MarshalJSON() ([]byte, error) {\n\ttype plain %s\n%s\n\treturn client.MarshalNumbered(plain(m)%s)\n}\n", m.Name, m.Name, fill, numbered)
		b.WriteString("\n// UnmarshalJSON reads the record's fields, and each key that is a name and a number into that name's field.\n")
		fmt.Fprintf(&b, "func (m *%s) UnmarshalJSON(data []byte) error {\n\ttype plain %s\n\n\treturn client.UnmarshalNumbered(data, (*plain)(m)%s)\n}\n", m.Name, m.Name, numbered)
	case fill != "":
		b.WriteString("\n// MarshalJSON writes the record with each list the server must be sent as [] when it holds nothing.\n")
		fmt.Fprintf(&b, "func (m %s) MarshalJSON() ([]byte, error) {\n\ttype plain %s\n%s\n\treturn json.Marshal(plain(m))\n}\n", m.Name, m.Name, fill)
	}

	return b.String()
}

// quotedWords is each word as a Go string literal.
func quotedWords(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = fmt.Sprintf("%q", w)
	}

	return out
}

// accessors are GetName and GetId for a record that has a Name and an Id, so
// that code which handles records of several types alike can take them
// through one interface. A record with a field already so named gets none.
func (g *gen) accessors(m *definitions.Model) string {
	var name, id *definitions.Field
	for i := range m.Fields {
		f := &m.Fields[i]
		switch f.Name {
		case "GetName", "GetId":
			return ""
		case "Name":
			name = f
		case "Id":
			id = f
		}
	}
	if name == nil || id == nil {
		return ""
	}
	nameType, idType := g.fieldType(m, name), g.fieldType(m, id)
	if strings.TrimPrefix(nameType, "*") != "string" || strings.HasPrefix(idType, "[") || strings.HasPrefix(idType, "map") {
		return ""
	}

	var b strings.Builder
	b.WriteString("\n// GetName is the record's Name, for code that handles records of several types alike.\n")
	if strings.HasPrefix(nameType, "*") {
		fmt.Fprintf(&b, "func (m %s) GetName() string {\n\tif m.Name == nil {\n\t\treturn \"\"\n\t}\n\n\treturn *m.Name\n}\n", m.Name)
	} else {
		fmt.Fprintf(&b, "func (m %s) GetName() string { return m.Name }\n", m.Name)
	}
	b.WriteString("\n// GetId is the record's Id, for code that handles records of several types alike.\n")
	fmt.Fprintf(&b, "func (m %s) GetId() %s { return m.Id }\n", m.Name, idType)

	return b.String()
}

func (g *gen) constantsFile(grp *definitions.Group) string {
	var b strings.Builder
	for i := range grp.Constants {
		c := &grp.Constants[i]
		possible := "PossibleValuesFor" + c.Name
		g.declare(c.Name, "constant "+c.Name)
		g.declare(possible, "constant "+c.Name)

		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "// %s is the %q enum.\n", c.Name, c.SchemaName)
		if c.Description != "" {
			b.WriteString("//\n")
			b.WriteString(comment("", c.Description))
		}
		fmt.Fprintf(&b, "type %s string\n\n", c.Name)

		fmt.Fprintf(&b, "// Values of %s.\nconst (\n", c.Name)
		for _, v := range c.Values {
			g.declare(v.Name, "constant "+c.Name)
			fmt.Fprintf(&b, "\t%s %s = %q\n", v.Name, c.Name, v.Value)
		}
		b.WriteString(")\n\n")

		fmt.Fprintf(&b, "// %s returns every value of %s.\n", possible, c.Name)
		fmt.Fprintf(&b, "func %s() []string {\n\treturn []string{\n", possible)
		for _, v := range c.Values {
			fmt.Fprintf(&b, "\t\tstring(%s),\n", v.Name)
		}
		b.WriteString("\t}\n}\n\n")
		fmt.Fprintf(&b, "// Known reports whether the value is one the document lists, or empty; a server may answer one it does not.\nfunc (v %s) Known() bool { return v == \"\" || slices.Contains(%s(), string(v)) }\n", c.Name, possible)
	}

	return g.fileHeader(b.String())
}

// plainValue reports whether a type always writes as JSON, so a union holds one without an error to check: text, a number, true
// or false, an id or an enum, or a list or map of them.
func plainValue(t definitions.TypeRef, constants map[string]*definitions.Constant) bool {
	switch t.Type {
	case definitions.String, definitions.Integer, definitions.Integer64, definitions.Float, definitions.Double, definitions.TextInteger, definitions.TextNumber, definitions.Boolean, definitions.Flag, definitions.ID:
		return true
	case definitions.Reference:
		return constants[t.ReferenceName] != nil
	case definitions.List, definitions.Dictionary:
		return t.NestedItem != nil && plainValue(*t.NestedItem, constants)
	default:
		return false
	}
}

// isWord is the word a union's one text value is asked for by: IsAny for "any", IsEmpty for "".
func isWord(value string) string {
	return cmp.Or(openapi.Camel(value), "Empty")
}

// mixed reports whether a union has a member that is a plain value, beside or in place of records.
func mixed(m *definitions.Model) bool {
	return slices.ContainsFunc(m.Members, func(member definitions.Member) bool { return member.Value != nil })
}

// memberName is the word a union's member is asked for by (AsString, AsZeroconfEntry) and how a comment names it.
func (g *gen) memberName(member definitions.Member) (word, said string) {
	if member.Value == nil {
		name := g.typeName(member.Model)

		return name, name
	}
	switch t := member.Value; t.Type {
	case definitions.String:
		return "String", "text"
	case definitions.Integer, definitions.Integer64, definitions.TextInteger:
		return "Integer", "a whole number"
	case definitions.Float, definitions.Double, definitions.TextNumber:
		return "Number", "a number"
	case definitions.Boolean, definitions.Flag:
		return "Boolean", "true or false"
	case definitions.List:
		return "List", "a list"
	case definitions.Dictionary:
		return "Map", "a map"
	case definitions.Reference, definitions.ID:
		name := g.typeName(t.ReferenceName)

		return name, name
	default:
		return "Value", "a value"
	}
}
