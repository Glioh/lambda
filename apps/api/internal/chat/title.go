package chat

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

func (c *Completion) generateTitle(ctx context.Context, userID, workspaceID uuid.UUID, prompt string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	request := ai.Request{MaxTokens: 32, Messages: []ai.Message{
		{
			Role:    ai.RoleSystem,
			Content: "Write a concise title for this chat in at most six words. Output only the title, without quotes or punctuation at the end.",
		},
		{Role: ai.RoleUser, Content: prompt},
	}}

	var title strings.Builder
	for token, err := range c.title.Stream(ctx, request) {
		if err != nil {
			return
		}

		title.WriteString(token)
	}
	// A failed title leaves the default name; the User can always rename it.
	_, _ = c.chats.projects.SetGeneratedName(ctx, userID, workspaceID, strings.Trim(title.String(), " \n\t\"'"))
}
