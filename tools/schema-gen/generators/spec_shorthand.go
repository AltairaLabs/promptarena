package generators

import (
	"fmt"

	"github.com/invopop/jsonschema"
)

// Some PromptPack definitions are a oneOf whose first form is a bare string:
// a shorthand the spec expands (a requirement key, a skill path). PromptKit
// generates one struct per such union, holding the string in a Shorthand field
// that is invisible to JSON reflection, so the reflector emits the object form
// alone and the schema rejects the shorthand the spec allows.
//
// specShorthandDefs maps a generated $defs name to the spec definition whose
// string form it is missing. The string branch is read from the spec on every
// run; a pointer that stops naming a oneOf with a string branch fails
// generation.
var specShorthandDefs = map[string]string{
	// pack_requires.providers entries: "judge" is a required llm requirement.
	"ProviderRequirement": "/$defs/ProviderRequirement",
	// skills entries: "./skills" or "@org/name" is a skill path.
	"SkillSource": "/$defs/SkillSource",
}

// applySpecShorthands turns each definition in specShorthandDefs into a oneOf
// of the spec's string form and the object form the reflector emitted. The
// object form is kept as generated rather than copied from the spec, so the
// arena config can relax it where arena fills a field in (packc infers a
// requirement's role from the provider wiring).
func applySpecShorthands(schema *jsonschema.Schema) error {
	if schema == nil || schema.Definitions == nil {
		return nil
	}
	spec, err := parseEmbeddedSpec()
	if err != nil {
		return err
	}
	for defName, pointer := range specShorthandDefs {
		str, err := specStringForm(spec, pointer)
		if err != nil {
			return fmt.Errorf("resolving %s for $defs/%s: %w", pointer, defName, err)
		}
		for _, def := range definitionsNamed(schema, defName) {
			if len(def.OneOf) > 0 {
				continue // already a union
			}
			object := *def
			*def = jsonschema.Schema{
				Description: object.Description,
				OneOf:       []*jsonschema.Schema{str, &object},
			}
			object.Description = ""
		}
	}
	return nil
}

// specStringForm returns the string branch of the oneOf at pointer.
func specStringForm(spec map[string]interface{}, pointer string) (*jsonschema.Schema, error) {
	node, err := resolvePointer(spec, pointer)
	if err != nil {
		return nil, err
	}
	obj, _ := node.(map[string]interface{})
	branches, _ := obj["oneOf"].([]interface{})
	for _, b := range branches {
		branch, _ := b.(map[string]interface{})
		if branch["type"] == "string" {
			desc, _ := branch["description"].(string)
			return &jsonschema.Schema{Type: "string", Description: desc}, nil
		}
	}
	return nil, fmt.Errorf("no string form in its oneOf")
}
