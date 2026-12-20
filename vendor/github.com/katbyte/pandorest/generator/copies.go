package generator

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/definitions"
)

// how a field of a bigger record is carried into the smaller one
const (
	copyLeft   = iota // of another type: left out
	copySame          // the same type: assigned
	copyRecord        // a record of another type, which has its own copy
	copyList          // a list of such records
	copyAny           // anything, into a field of no particular type: assigned when there is one
)

// checkCopies checks the config's CopiesTo names records, and finds every pair to write a copy for: those named, and the records their
// shared fields hold, followed into their own pairs.
func (g *gen) checkCopies() error {
	g.copies = map[string][]string{}

	var follow func(big, small string)
	follow = func(big, small string) {
		if slices.Contains(g.copies[big], small) {
			return
		}
		g.copies[big] = append(g.copies[big], small)
		bm, sm := g.models[big], g.models[small]
		for i := range sm.Fields {
			if bf := modelField(bm, sm.Fields[i].Name); bf != nil {
				if kind, inner := g.copyKind(bm, bf, sm, &sm.Fields[i]); kind == copyRecord || kind == copyList {
					follow(referenced(bf.Type), inner)
				}
			}
		}
	}

	for _, big := range slices.Sorted(maps.Keys(g.opts.CopiesTo)) {
		small := g.opts.CopiesTo[big]
		for _, name := range []string{big, small} {
			if m := g.models[name]; m == nil || !g.isStruct(name) || len(m.Members) > 0 {
				return fmt.Errorf("CopiesTo names %s, which is not a record the package has", name)
			}
		}
		if big == small {
			return fmt.Errorf("CopiesTo copies %s into itself", big)
		}
		shared := 0
		for i := range g.models[small].Fields {
			if modelField(g.models[big], g.models[small].Fields[i].Name) != nil {
				shared++
			}
		}
		if shared == 0 {
			return fmt.Errorf("CopiesTo copies %s into %s, which share no fields", big, small)
		}
		follow(big, small)
	}

	return nil
}

// referenced is the model a field holds, or a list of: its name, or "" for any other type.
func referenced(t definitions.TypeRef) string {
	if t.Type == definitions.List && t.NestedItem != nil {
		t = *t.NestedItem
	}
	if t.Type != definitions.Reference {
		return ""
	}

	return t.ReferenceName
}

// modelField is the model's field of the Go name, or nil.
func modelField(m *definitions.Model, name string) *definitions.Field {
	for i := range m.Fields {
		if m.Fields[i].Name == name {
			return &m.Fields[i]
		}
	}

	return nil
}

// copyKind is how a field of the bigger record is carried into the same field of the smaller one, and for a record or a list of them
// the smaller record's name.
func (g *gen) copyKind(bm *definitions.Model, bf *definitions.Field, sm *definitions.Model, sf *definitions.Field) (kind int, smaller string) {
	bt, st := g.fieldType(bm, bf), g.fieldType(sm, sf)
	switch {
	case bt == st:
		return copySame, ""
	case st == "any":
		return copyAny, ""
	}

	big, small := referenced(bf.Type), referenced(sf.Type)
	if big == "" || small == "" || !g.isStruct(big) || !g.isStruct(small) || len(g.models[big].Members) > 0 || len(g.models[small].Members) > 0 {
		return copyLeft, ""
	}
	switch {
	case bt == "*"+g.typeName(big) && st == "*"+g.typeName(small):
		return copyRecord, small
	case bt == "[]"+g.typeName(big) && st == "[]"+g.typeName(small):
		return copyList, small
	}

	return copyLeft, ""
}

// copyMethods are the copies of the record into each smaller one the config's CopiesTo makes it, or a record of it, into.
func (g *gen) copyMethods(m *definitions.Model) string {
	var b strings.Builder
	for _, small := range g.copies[m.Name] {
		sm := g.models[small]
		var fields, after, left []string
		for i := range sm.Fields {
			sf := &sm.Fields[i]
			bf := modelField(m, sf.Name)
			if bf == nil {
				// the smaller record's own, which the bigger does not have
				continue
			}
			switch kind, inner := g.copyKind(m, bf, sm, sf); kind {
			case copySame:
				fields = append(fields, fmt.Sprintf("\t\t%s: m.%s,\n", sf.Name, sf.Name))
			case copyAny:
				if bt := g.fieldType(m, bf); !strings.HasPrefix(bt, "*") && !strings.HasPrefix(bt, "[]") && !strings.HasPrefix(bt, "map[") {
					fields = append(fields, fmt.Sprintf("\t\t%s: m.%s,\n", sf.Name, sf.Name))

					continue
				}
				// a nil one would be a value that is not nil, and sent as null
				after = append(after, fmt.Sprintf("\tif m.%[1]s != nil {\n\t\tout.%[1]s = m.%[1]s\n\t}\n", sf.Name))
			case copyRecord:
				after = append(after, fmt.Sprintf("\tif m.%[1]s != nil {\n\t\tv := m.%[1]s.To%[2]s()\n\t\tout.%[1]s = &v\n\t}\n", sf.Name, inner))
			case copyList:
				after = append(after, fmt.Sprintf("\tif m.%[1]s != nil {\n\t\tout.%[1]s = make([]%[2]s, len(m.%[1]s))\n\t\tfor i := range m.%[1]s {\n\t\t\tout.%[1]s[i] = m.%[1]s[i].To%[3]s()\n\t\t}\n\t}\n", sf.Name, g.typeName(inner), inner))
			default:
				left = append(left, sf.Name)
			}
		}

		fmt.Fprintf(&b, "\n// To%[1]s is the record as a %[1]s: every field they share, records in them copied too.\n", small)
		if len(left) > 0 {
			fmt.Fprintf(&b, "// Left out, being of another type: %s.\n", strings.Join(left, ", "))
		}
		fmt.Fprintf(&b, "func (m %s) To%s() %s {\n", m.Name, small, g.typeName(small))
		if len(after) == 0 {
			fmt.Fprintf(&b, "\treturn %s{\n%s\t}\n}\n", g.typeName(small), strings.Join(fields, ""))

			continue
		}
		fmt.Fprintf(&b, "\tout := %s{\n%s\t}\n%s\n\treturn out\n}\n", g.typeName(small), strings.Join(fields, ""), strings.Join(after, ""))
	}

	return b.String()
}
