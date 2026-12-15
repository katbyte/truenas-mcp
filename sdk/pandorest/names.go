package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/katbyte/pandorest/openapi"
)

// keyedRecords makes a record whose field names hold a comma into one read by name, whatever the names are. Such names are labels the NAS shows a
// person, as the certificate request profiles are, and Go cannot give a field a name with a comma in it, so two of them would read as one.
type keyedRecords struct{}

func (keyedRecords) Name() string    { return "truenas-keyed-records" }
func (keyedRecords) Service() string { return "truenas" }

func (keyedRecords) Bug() string {
	return "a record whose field names are labels with commas in them, which no Go field can be named: it is read as whatever is under each name"
}

func (keyedRecords) Apply(spec *openapi.Spec) error {
	var found []string
	for name, schema := range spec.Components.Schemas {
		for field := range schema.Properties {
			if strings.Contains(field, ",") {
				found = append(found, name)

				break
			}
		}
	}
	if len(found) == 0 {
		return errors.New("no record has a field name with a comma in it now")
	}

	slices.Sort(found)
	for _, name := range found {
		spec.Components.Schemas[name] = &openapi.Schema{Type: openapi.TypeObject, Description: spec.Components.Schemas[name].Description, AdditionalProperties: json.RawMessage("true")}

		// the records that were under its names are named after it, and nothing reads into them any more
		for under := range spec.Components.Schemas {
			if under != name && strings.HasPrefix(under, name) {
				delete(spec.Components.Schemas, under)
			}
		}
	}

	return nil
}
