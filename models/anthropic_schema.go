package models

import (
	"encoding/json"

	"github.com/rickchristie/gent/schema"
)

// Anthropic accepts integer fields but rejects minimum and maximum. Keep the native shape
// and tell the model the exact range. Only change the provider copy. Output.Process checks
// the original schema, and the recorded request must still show every constraint.
func anthropicOutputSchema(raw map[string]any) (map[string]any, schemaEnforcement) {
	projected, err := schema.Copy(raw)
	if err != nil {
		return nil, schemaEnforcement{Profile: "anthropic", Reason: err.Error()}
	}
	local := false
	walkSchema(projected, func(node map[string]any) {
		if node["type"] != "integer" {
			return
		}
		for _, key := range []string{"minimum", "maximum"} {
			bound, ok := node[key].(json.Number)
			if !ok {
				continue
			}
			description, _ := node["description"].(string)
			label := "Minimum"
			if key == "maximum" {
				label = "Maximum"
			}
			line := label + " " + bound.String() + " (inclusive)."
			if description != "" {
				description += " "
			}
			node["description"] = description + line
			delete(node, key)
			local = true
		}
	})
	decision := checkNativeRoot("anthropic", projected)
	if decision.Native && local {
		decision.Reason = "Gent checks integer bounds locally."
	}
	return projected, decision
}
