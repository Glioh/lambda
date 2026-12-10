package openai

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

func TestCachedUsagePreservesAbsentZeroAndRejectsInvalidSplit(t *testing.T) {
	for _, row := range []struct {
		name, details string
		want          *int64
		invalid       bool
	}{
		{name: "absent"},
		{name: "zero", details: `,"prompt_tokens_details":{"cached_tokens":0}`, want: new(int64(0))},
		{name: "cached subset", details: `,"prompt_tokens_details":{"cached_tokens":8}`, want: new(int64(8))},
		{name: "too many", details: `,"prompt_tokens_details":{"cached_tokens":11}`, invalid: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream := fmt.Sprintf(
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2%s}}\n\ndata: [DONE]\n\n",
				row.details,
			)
			result, err := DecodeOpenAIStream(strings.NewReader(stream), "invocation", "attempt")
			if row.invalid {
				if err == nil {
					t.Fatal("invalid cached usage accepted")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if result.Usage.Certainty != ai.UsageFinal || result.Usage.Input != 10 || !result.Usage.InputKnown ||
				!result.Usage.OutputKnown {
				t.Fatalf("normalized usage: %+v", result.Usage)
			}

			if (result.Usage.CachedInput == nil) != (row.want == nil) {
				t.Fatal("absent cache converted to zero")
			}

			if row.want != nil && *result.Usage.CachedInput != *row.want {
				t.Fatal("cached input changed")
			}
		})
	}
}
