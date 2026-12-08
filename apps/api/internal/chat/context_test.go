package chat

import (
	"context"
	"iter"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
)

type summaryModel struct{}

func (summaryModel) Stream(_ context.Context, _ ai.Request) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) { yield("checkpoint", nil) }
}

func TestContextCompactionRetainsPromptAndRecentMessages(t *testing.T) {
	history := []chatdb.CompletionHistoryRow{}
	for i := range 8 {
		history = append(
			history,
			chatdb.CompletionHistoryRow{
				Position: int32(i + 1),
				Role:     chatdb.MessageRoleUser,
				Type:     chatdb.MessageTypeResult,
				Content:  strings.Repeat("x", 2000),
			},
		)
	}

	history[7].Content = "latest prompt"
	c := &Completion{model: summaryModel{}}

	compacted := false

	prepared, err := c.context(
		t.Context(),
		history,
		func(e Event) bool { compacted = compacted || e.Kind == "compacting"; return true },
	)
	if err != nil {
		t.Fatal(err)
	}

	request, summary, through := prepared.request, prepared.summary, prepared.through

	if !compacted || summary != "checkpoint" || through <= 0 {
		t.Fatalf("compaction: %v %q %d", compacted, summary, through)
	}

	if request.Messages[len(request.Messages)-1].Content != "latest prompt" || len(request.Messages) < 5 {
		t.Fatalf("lost recent context: %+v", request)
	}

	if messageTokens("😀") != 5 {
		t.Fatal("token estimate must match JS UTF-16 length")
	}
}
