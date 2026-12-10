package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCodeInvocationExposesAuthorizedContractsAndSingleCall(t *testing.T) {
	for _, read := range []toolDescriptor{recordsDescriptor(), publicReadDescriptor()} {
		definitions, single := invocationToolDefinitions([]toolDescriptor{read, codeDescriptor()})
		if !single || len(definitions) != 2 {
			t.Fatal("Code Mode did not select one parent response")
		}

		description := definitions[1].Description
		if !strings.Contains(description, read.Name) || !strings.Contains(description, string(read.InputSchema)) ||
			!strings.Contains(description, read.OutputContract) {
			t.Fatal("authorized read contract absent from Code Mode interface")
		}

		if read.Name == publicReadTool && strings.Contains(description, recordsToolName) {
			t.Fatal("foreign fixture contract leaked")
		}

		if _, single := invocationToolDefinitions([]toolDescriptor{read}); single {
			t.Fatal("direct reads lost parallel-call support")
		}

		definitions[0].Parameters[0] = '!'

		if !json.Valid(read.InputSchema) {
			t.Fatal("model definition mutated registry schema")
		}
	}
}
