package definitions

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Types lists every type an operation mentions directly.
func (o *Operation) Types() []TypeRef {
	var out []TypeRef
	for _, p := range o.PathParameters {
		out = append(out, p.Type)
	}
	for _, a := range o.Arguments {
		out = append(out, a.Type)
	}
	for _, opt := range o.Options {
		out = append(out, opt.Type)
	}
	if o.Request != nil {
		out = append(out, o.Request.Type)
	}
	if o.Response != nil {
		out = append(out, o.Response.Type)
	}

	return out
}

// Validate checks a service's definitions are self-consistent: every
// reference resolves, and no two operations share a name or a method and
// path. The importer runs it on what it produces and the generator on what it
// reads, so hand-edited definitions fail before any code is written.
func Validate(svc *Service) error {
	var problems []string
	models, constants := svc.Models(), svc.Constants()
	var check func(where string, t TypeRef)
	check = func(where string, t TypeRef) {
		switch t.Type {
		case Reference:
			if models[t.ReferenceName] == nil && constants[t.ReferenceName] == nil {
				problems = append(problems, fmt.Sprintf("%s: reference to undefined type %q", where, t.ReferenceName))
			}
		case List, Dictionary:
			if t.NestedItem == nil {
				problems = append(problems, where+": "+string(t.Type)+" without a nested item")
				return
			}
			check(where, *t.NestedItem)
		case Boolean, Flag, Integer, Integer64, Float, Double, TextInteger, TextNumber, String, RawObject, Any, RawFile, FilePart, DateTime, Date, UnixSeconds, UnixMillis, UnixFloat:
		case ID:
			if svc.IDBase(t.ReferenceName) == "" {
				problems = append(problems, fmt.Sprintf("%s: id of a kind the service does not declare %q", where, t.ReferenceName))
			}
		case Named:
			if t.GoType == "" {
				problems = append(problems, where+": a named type with no Go type")
			}
		default:
			problems = append(problems, fmt.Sprintf("%s: unknown type %q", where, t.Type))
		}
	}

	names, keys := map[string]bool{}, map[string]bool{}
	for _, o := range svc.Operations() {
		if names[o.Name] {
			problems = append(problems, "two operations are named "+o.Name)
		}
		if keys[o.Key()] {
			problems = append(problems, "two operations are "+o.Key())
		}
		names[o.Name], keys[o.Key()] = true, true
		for i, t := range o.Types() {
			check(fmt.Sprintf("%s type %d", o.Name, i), t)
		}
		if len(o.ExpectedStatusCodes) == 0 && o.Call == nil {
			problems = append(problems, o.Name+": no expected status codes")
		}
		for _, p := range o.PathParameters {
			if p.RestOfPath && p.Type.Type != String {
				problems = append(problems, fmt.Sprintf("%s: path parameter %s takes the rest of the path and is %s, not a String", o.Name, p.Name, p.Type))
			}
		}
		for _, opt := range o.Options {
			if opt.SendEmpty && opt.Type.Type != String {
				problems = append(problems, fmt.Sprintf("%s: option %s sends an empty value and is %s, not a String", o.Name, opt.Name, opt.Type))
			}
			if opt.Type.Type == FilePart && opt.In != InMultipart {
				problems = append(problems, fmt.Sprintf("%s: option %s is a file and goes in the %s, where only a multipart body carries one", o.Name, opt.Name, strings.ToLower(opt.In)))
			}
		}
		if o.Call != nil && (len(o.PathParameters) > 0 || len(o.Options) > 0 || o.Request != nil) {
			problems = append(problems, o.Name+": a call has arguments alone, not path parameters, options or a request body")
		}
		if o.Call != nil && o.Call.Form != "" && (!o.Call.Filterable || (o.Call.Form != QueryGet && o.Call.Form != QueryCount)) {
			problems = append(problems, fmt.Sprintf("%s: a query form %q, which is %q or %q on a filterable call alone", o.Name, o.Call.Form, QueryGet, QueryCount))
		}
		if p := o.Pageable; p != nil && p.TotalHeader == "" && (p.ItemsField == "" || p.TotalField == "") {
			problems = append(problems, o.Name+": a list that pages names its items and its total, or the header its total comes in")
		}
		if p := o.Pageable; p != nil && p.FirstPage != nil && (!p.ByPage || *p.FirstPage < 0) {
			problems = append(problems, fmt.Sprintf("%s: a first page of %d, which is 0 or more on a list paged by number alone", o.Name, *p.FirstPage))
		}
	}
	for name, m := range models {
		for _, f := range m.Fields {
			check(name+"."+f.Name, f.Type)
			if f.Numbered && (!strings.HasSuffix(f.JSONName, NumberedMark) || f.JSONName == NumberedMark || f.Required || f.KeepsNull || f.SendsNull) {
				problems = append(problems, fmt.Sprintf("%s.%s: a field of numbered keys has a name ending %s and is neither required nor kept apart from null", name, f.Name, NumberedMark))
			}
		}
		if m.ExtraKeys && slices.ContainsFunc(m.Fields, func(f Field) bool { return f.Name == "Extra" }) && slices.ContainsFunc(m.Fields, func(f Field) bool { return f.Name == "OtherKeys" }) {
			problems = append(problems, name+": keeps extra keys and has fields called both Extra and OtherKeys, so they have nowhere to go")
		}
		if m.ExtraKeys && len(m.Fields) == 0 {
			problems = append(problems, name+": keeps extra keys and has no fields, which is a map")
		}
		if m.Tuple && (len(m.Fields) == 0 || m.ExtraKeys) {
			problems = append(problems, name+": is read from a list and has no fields, or keeps extra keys a list has no place for")
		}
		for _, member := range m.Members {
			if (member.Model == "") == (member.Value == nil) {
				problems = append(problems, name+": has a member that is neither a model nor a plain value, or both")
			}
			if member.Value != nil {
				check(name+" member", *member.Value)
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New(svc.Name + ": invalid definitions:\n  " + strings.Join(problems, "\n  "))
	}

	return nil
}
