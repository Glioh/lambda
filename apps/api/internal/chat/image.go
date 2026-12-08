package chat

import (
	"context"
	"math"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat/internal/chatdb"
)

func imageTokensFor(m chatdb.CompletionHistoryRow) int {
	total := 0

	for i, w := range m.ImageWidths {
		if i >= len(m.ImageHeights) {
			break
		}

		total += imageTokens(float64(w), float64(m.ImageHeights[i]))
	}

	return total
}

func imageTokens(width, height float64) int {
	if width <= 0 || height <= 0 {
		return 1105
	}

	scale := math.Min(1, 2048/math.Max(width, height))
	width *= scale
	height *= scale
	scale = math.Min(1, 768/math.Min(width, height))

	return 85 + 170*int(math.Ceil(width*scale/512)*math.Ceil(height*scale/512))
}

func imageMarker(m chatdb.CompletionHistoryRow) string {
	if m.HasAttachments {
		return "\n[image attached]"
	}

	return ""
}

func (c *Completion) attachImages(
	ctx context.Context,
	userID uuid.UUID,
	history []chatdb.CompletionHistoryRow,
	request *ai.Request,
) error {
	offset := len(request.Messages) - len(history)
	rows := history
	if len(rows) == 0 {
		return nil
	}

	ids := make([]uuid.UUID, len(rows))
	hasImages := false

	for i, m := range rows {
		ids[i] = m.ID
		hasImages = hasImages || m.HasAttachments
	}

	if !hasImages {
		return nil
	}

	if c.chats.attachments == nil {
		return attachment.ErrNotFound
	}

	images, err := c.chats.attachments.Images(ctx, userID, ids)
	if err != nil {
		return err
	}

	for i, m := range rows {
		for _, img := range images[m.ID] {
			request.Messages[offset+i].Images = append(request.Messages[offset+i].Images, img.DataURL)
		}

		if m.HasAttachments && len(images[m.ID]) < len(m.ImageWidths) {
			request.Messages[offset+i].Content += "\n[older image omitted from context]"
		}
	}

	return nil
}
