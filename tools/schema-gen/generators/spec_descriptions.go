package generators

import (
	"fmt"

	"github.com/invopop/jsonschema"
)

// Arena's own types get their schema descriptions from Go doc comments (see
// goCommentDirs). The packspec types promptkit generates do not: the reflector
// only reads comments from source directories under the arena module, so a
// packspec definition reaches the schema as bare property names. That left an
// author completing `workflow:` or `compositions:` with field names and nothing
// to say what they do.
//
// The descriptions already exist, in the PromptPack spec those types were
// generated from. This copies them from the embedded spec rather than restating
// them, the same way specOpenObjects and specPatterns carry openness and
// patterns, so the two cannot drift.

// specDescriptionSources maps a generated $defs name to the spec nodes that
// document it. The first pointer documents the definition itself; every pointer
// is searched, in order, for a description of each property. A spec union (a
// Step's five kinds, a Predicate's five shapes) is flattened into one generated
// type, so its property descriptions live on the variants.
//
// Each pointer is re-read on every run; one that stops resolving fails
// generation rather than silently dropping descriptions.
var specDescriptionSources = map[string][]string{
	"WorkflowConfig":       {"/$defs/WorkflowConfig"},
	"WorkflowConfigEngine": {"/$defs/WorkflowConfig/properties/engine"},
	"WorkflowBudget":       {"/$defs/WorkflowBudget"},
	"WorkflowState":        {"/$defs/WorkflowState"},
	"ArtifactDef":          {"/$defs/ArtifactDef"},
	"Composition":          {"/$defs/Composition"},
	"Step": {
		"/$defs/Step", "/$defs/PromptStep", "/$defs/AgentStep",
		"/$defs/ToolStep", "/$defs/BranchStep", "/$defs/ParallelStep",
	},
	"StepInput":            {"/$defs/StepInput"},
	"StepModifiers":        {"/$defs/StepModifiers"},
	"StepModifiersRetry":   {"/$defs/StepModifiers/properties/retry"},
	"TerminationPredicate": {"/$defs/TerminationPredicate"},
	"Reducer":              {"/$defs/Reducer"},
	"Predicate": {
		"/$defs/Predicate", "/$defs/ComparePredicate", "/$defs/ExistsPredicate",
		"/$defs/AllOfPredicate", "/$defs/AnyOfPredicate", "/$defs/NotPredicate",
	},
}

// specDescriptionFallbacks documents properties the spec leaves undescribed;
// the "" key documents the definition itself. Only used when no spec node has a
// description, so a spec that later documents one of these takes over without a
// change here.
var specDescriptionFallbacks = map[string]map[string]string{
	"TerminationPredicate": {
		"max_steps": "Deprecated: the step's loop is bounded by runtime policy.",
	},
	"StepModifiersRetry": {
		"":             "Declares that the step may be retried; the number of attempts is runtime policy.",
		"max_attempts": "Deprecated: the number of attempts is runtime policy.",
	},
	"StepModifiers": {
		"retry": "Declares that the step may be retried; the number of attempts is runtime policy.",
	},
	"Step": {
		"description": "Human-readable description of what this step does.",
		"branches":    "Parallel steps only: the steps to run concurrently (at least two).",
		"reduce":      "Parallel steps only: how the branch outputs are merged.",
		"predicate":   "Branch steps only: the condition that selects then or else.",
		// The kinds below arrive with PromptPack v1.11.0. Once go.mod reaches a
		// PromptKit release that embeds it, add /$defs/ForeachStep and
		// /$defs/AwaitEventStep to specDescriptionSources so the spec's own text
		// is used; until then those pointers would not resolve.
		"items":          "Foreach steps only: a reference to the list to run the inner step over.",
		"as":             "Foreach steps only: the name the inner step reads the current item by.",
		"key":            "Foreach steps only: an optional reference to a unique string that names each item.",
		"max_items":      "Foreach steps only: the longest list the step accepts.",
		"step":           "Foreach steps only: the step to run for each item.",
		"event":          "Await_event steps only: the name of the event the step waits for.",
		"payload_schema": "Await_event steps only: a reference to the JSON Schema the event's payload must match.",
	},
	"Predicate": {
		"op":     "Comparison operator for a compare predicate (path, op, value).",
		"exists": "For an exists predicate: true if path must resolve to a value, false if it must not.",
		"all_of": "Composite predicate: true when every listed predicate is true.",
		"any_of": "Composite predicate: true when at least one listed predicate is true.",
		"not":    "Composite predicate: true when the nested predicate is false.",
	},
}

// applySpecDescriptions fills in missing descriptions on the definitions in
// specDescriptionSources. A description already present is kept. A definition
// absent from the schema is skipped: not every schema reaches every type.
func applySpecDescriptions(schema *jsonschema.Schema) error {
	if schema == nil || schema.Definitions == nil {
		return nil
	}

	spec, err := parseEmbeddedSpec()
	if err != nil {
		return err
	}

	for defName, pointers := range specDescriptionSources {
		nodes := make([]map[string]interface{}, 0, len(pointers))
		for _, pointer := range pointers {
			node, err := resolvePointer(spec, pointer)
			if err != nil {
				return fmt.Errorf("resolving %s for $defs/%s: %w", pointer, defName, err)
			}
			obj, ok := node.(map[string]interface{})
			if !ok {
				return fmt.Errorf("%s for $defs/%s does not name an object", pointer, defName)
			}
			nodes = append(nodes, obj)
		}
		for _, def := range definitionsNamed(schema, defName) {
			describeDefinition(def, nodes, specDescriptionFallbacks[defName])
		}
	}
	return nil
}

// describeDefinition sets def's own description from the first spec node, and
// each property's from the first node that documents it, else the fallback.
func describeDefinition(def *jsonschema.Schema, nodes []map[string]interface{}, fallbacks map[string]string) {
	if def.Description == "" {
		def.Description, _ = nodes[0]["description"].(string)
	}
	if def.Description == "" {
		def.Description = fallbacks[""]
	}
	if def.Properties == nil {
		return
	}
	for pair := def.Properties.Oldest(); pair != nil; pair = pair.Next() {
		name, prop := pair.Key, pair.Value
		if prop != nil && prop.Description != "" {
			continue
		}
		desc := specPropertyDescription(nodes, name)
		if desc == "" {
			desc = fallbacks[name]
		}
		if desc == "" {
			continue
		}
		// An unconstrained property (Go `any`) is the shared TrueSchema value;
		// writing to it would describe every such property in every schema.
		// An empty schema with a description accepts the same values.
		if prop == nil || prop == jsonschema.TrueSchema {
			def.Properties.Set(name, &jsonschema.Schema{Description: desc})
			continue
		}
		prop.Description = desc
	}
}

// specPropertyDescription returns the first description of property name
// across the spec nodes, or "".
func specPropertyDescription(nodes []map[string]interface{}, name string) string {
	for _, node := range nodes {
		props, _ := node["properties"].(map[string]interface{})
		prop, _ := props[name].(map[string]interface{})
		if desc, _ := prop["description"].(string); desc != "" {
			return desc
		}
	}
	return ""
}

// specDeprecation names a definition (or one of its properties) the spec marks
// deprecated, and the spec node that says so.
type specDeprecation struct {
	defs    []string // generated definition names carrying the node
	prop    string   // property to mark; "" marks the definition itself
	pointer string   // spec JSON Pointer to the deprecated node
}

// specDeprecations lists the RFC 0020 limit fields the spec deprecated in
// v1.10.0. The marker and the description come from the spec, so a field the
// spec later drops from this list fails generation here rather than staying
// flagged.
var specDeprecations = []specDeprecation{
	{[]string{"PackspecToolPolicy"}, "max_rounds", "/$defs/ToolPolicy/properties/max_rounds"},
	{[]string{"PackspecToolPolicy"}, "max_tool_calls_per_turn", "/$defs/ToolPolicy/properties/max_tool_calls_per_turn"},
	{[]string{"WorkflowBudget"}, "", "/$defs/WorkflowBudget"},
	{[]string{"WorkflowConfigEngine", "WorkflowConfig"}, "budget",
		"/$defs/WorkflowConfig/properties/engine/properties/budget"},
	{[]string{"StepModifiersRetry"}, "max_attempts", "/$defs/StepModifiers/properties/retry/properties/max_attempts"},
	{[]string{"TerminationPredicate"}, "max_steps", "/$defs/TerminationPredicate/properties/max_steps"},
}

// applySpecDeprecations marks the deprecated limit fields. rename maps a
// table definition name to the one a schema uses, for a schema where the pack's tool policy is
// reflected under another name (prompt configs call it ToolPolicy).
func applySpecDeprecations(schema *jsonschema.Schema, rename map[string]string) error {
	if schema == nil || schema.Definitions == nil {
		return nil
	}
	spec, err := parseEmbeddedSpec()
	if err != nil {
		return err
	}
	for _, d := range specDeprecations {
		desc, err := deprecatedSpecDescription(spec, d.pointer)
		if err != nil {
			return err
		}
		for _, name := range d.defs {
			if to, ok := rename[name]; ok {
				name = to
			}
			for _, def := range definitionsNamed(schema, name) {
				markDeprecated(def, d.prop, desc)
			}
		}
	}
	return nil
}

// markDeprecated flags def, or its named property, as deprecated and fills a
// missing description from the spec. A definition without the property is left
// alone: not every schema reaches every field.
func markDeprecated(def *jsonschema.Schema, prop, desc string) {
	target := def
	if prop != "" {
		if def.Properties == nil {
			return
		}
		p, ok := def.Properties.Get(prop)
		if !ok || p == nil {
			return
		}
		target = p
	}
	target.Deprecated = true
	if target.Description == "" {
		target.Description = desc
	}
}

// deprecatedSpecDescription returns the description of the spec node at
// pointer, failing if the spec no longer marks it deprecated.
func deprecatedSpecDescription(spec map[string]interface{}, pointer string) (string, error) {
	node, err := resolvePointer(spec, pointer)
	if err != nil {
		return "", fmt.Errorf("resolving %s: %w", pointer, err)
	}
	obj, _ := node.(map[string]interface{})
	if dep, _ := obj["deprecated"].(bool); !dep {
		return "", fmt.Errorf("%s is no longer deprecated in the spec; update specDeprecations", pointer)
	}
	desc, _ := obj["description"].(string)
	return desc, nil
}
