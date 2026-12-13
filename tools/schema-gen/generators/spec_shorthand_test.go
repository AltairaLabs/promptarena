package generators

import (
	"strings"
	"testing"
)

// TestSpecShorthandsAcceptTheStringForm guards pack_requires: a requirement
// written as a bare key is the spec's shorthand, and the arena schema must
// accept it alongside the object form.
//
// Mutation check: drop applySpecShorthands from generate and this fails.
func TestSpecShorthandsAcceptTheStringForm(t *testing.T) {
	defs := defsOf(generatedSchemas(t)["arena.json"])
	for defName := range specShorthandDefs {
		def, ok := defs[defName].(map[string]interface{})
		if !ok {
			t.Fatalf("arena.json has no $defs/%s", defName)
		}
		branches, _ := def["oneOf"].([]interface{})
		if len(branches) != 2 {
			t.Fatalf("$defs/%s: want a oneOf of the string and object forms, got %v", defName, def)
		}
		str, _ := branches[0].(map[string]interface{})
		obj, _ := branches[1].(map[string]interface{})
		if str["type"] != "string" || obj["type"] != "object" {
			t.Errorf("$defs/%s: want [string, object] branches, got %v, %v", defName, str["type"], obj["type"])
		}
		if props, _ := obj["properties"].(map[string]interface{}); len(props) == 0 {
			t.Errorf("$defs/%s: object form lost its properties", defName)
		}
	}
}

func TestSpecStringFormErrors(t *testing.T) {
	spec := map[string]interface{}{
		"$defs": map[string]interface{}{
			"NoString": map[string]interface{}{
				"oneOf": []interface{}{map[string]interface{}{"type": "object"}},
			},
		},
	}
	if _, err := specStringForm(spec, "/$defs/NoString"); err == nil ||
		!strings.Contains(err.Error(), "no string form") {
		t.Errorf("want a no-string-form error, got %v", err)
	}
	if _, err := specStringForm(spec, "/$defs/Missing"); err == nil {
		t.Error("want an error for a pointer that does not resolve")
	}
}
