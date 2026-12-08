package openai

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
)

func TestImageRequestUsesInlineHighDetailContentParts(t *testing.T) {
	model := NewModel(http.DefaultClient, "test", "https://mock.invalid/v1", "test")

	params, err := model.params(
		ai.Request{
			Messages: []ai.Message{
				{Role: ai.RoleUser, Content: "describe", Images: []string{"data:image/png;base64,AA=="}},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}

	var body struct {
		Messages []struct {
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ImageURL struct {
					URL    string `json:"url"`
					Detail string `json:"detail"`
				} `json:"image_url"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}

	if len(body.Messages) != 1 || len(body.Messages[0].Content) != 2 {
		t.Fatal("missing multimodal message parts")
	}

	parts := body.Messages[0].Content
	if parts[0].Type != "text" || parts[0].Text != "describe" || parts[1].Type != "image_url" ||
		parts[1].ImageURL.Detail != "high" ||
		parts[1].ImageURL.URL != "data:image/png;base64,AA==" {
		t.Fatal("incorrect provider image payload")
	}
}
