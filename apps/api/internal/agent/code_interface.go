package agent

import (
	"encoding/json"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// Only the already authorized discovery page is exposed to the model. This snapshot
// teaches invocation shape; dispatch rechecks authorization on every nested call.
func invocationToolDefinitions(catalog []toolDescriptor) ([]ai.ToolDefinition, bool) {
	definitions := make([]ai.ToolDefinition, 0, len(catalog))

	type readContract struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Input       json.RawMessage `json:"input_schema"`
		Output      string          `json:"output_contract"`
	}

	var nested []readContract

	codeIndex := -1

	for _, tool := range catalog {
		definitions = append(
			definitions,
			ai.ToolDefinition{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  append(json.RawMessage(nil), tool.InputSchema...),
			},
		)
		if tool.Name == "codemode" {
			codeIndex = len(definitions) - 1
		}

		if tool.Effect == "read" {
			nested = append(nested, readContract{tool.Name, tool.Description, tool.InputSchema, tool.OutputContract})
		}
	}

	if codeIndex < 0 {
		return definitions, false
	}

	contracts, _ := json.Marshal(nested)
	definitions[codeIndex].Description += " All reads belong in ONE body and ONE parent call, including independent reads. Use JavaScript syntax only; fixture files are read through tools.invoke, never local fs/require or network. Use only the following authorized read contracts, or tools.discover()/tools.schema(name) for their current metadata. Do not invent tool names, argument keys or result fields. Authorized read contracts: " + string(
		contracts,
	)

	return definitions, true
}
