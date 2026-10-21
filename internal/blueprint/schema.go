package blueprint

import (
	"encoding/json"

	"github.com/invopop/jsonschema"
)

//go:generate go run ../../hack/schemagen -out ../../schema/v1alpha1/lab.json

// JSONSchema returns the JSON Schema (draft 2020-12) of the blueprint format.
func JSONSchema() ([]byte, error) {
	r := &jsonschema.Reflector{
		RequiredFromJSONSchemaTags: true,
		ExpandedStruct:             true,
	}
	s := r.Reflect(&Lab{})
	s.ID = jsonschema.ID(SchemaURL)
	s.Title = "hangar lab blueprint"
	s.Description = "Declarative description of a hangar lab (hangar.yaml)."
	out, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
