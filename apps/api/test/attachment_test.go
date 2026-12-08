package test

import (
	"bytes"
	"image"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func TestDirectAttachmentAPI(t *testing.T) {
	pool := databasetest.New(t)
	store := storagetest.New()
	logger := slog.New(slog.DiscardHandler)
	attachments := attachment.NewService(pool, store, logger)
	credits := usage.NewService(pool)
	projects := project.NewService(pool, attachments)
	handler, _ := httpapi.NewServer(httpapi.Dependencies{Authenticator: headerAuthenticator{}, Users: user.NewService(pool, linkedDirectory{}, logger), Usage: credits, Projects: projects, Chats: chat.NewService(pool, projects, credits, attachments), Attachments: attachments, Logger: logger}).
		Routes()

	srv := httptest.NewServer(handler)
	defer srv.Close()

	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}

	body := map[string]any{"mimeType": "image/png", "byteSize": data.Len()}
	expect(t, "unauthenticated upload", call(t, srv, "", http.MethodPost, "/api/attachments", body, nil), 401)
	expect(
		t,
		"invalid MIME",
		call(
			t,
			srv,
			"alice",
			http.MethodPost,
			"/api/attachments",
			map[string]any{"mimeType": "image/gif", "byteSize": 100},
			nil,
		),
		422,
	)

	var upload attachment.Upload
	expect(t, "reserve", call(t, srv, "alice", http.MethodPost, "/api/attachments", body, &upload), 201)
	path := "/api/attachments/" + upload.ID.String()
	expect(t, "pending read", call(t, srv, "alice", http.MethodGet, path, nil, nil), 404)
	expect(t, "other complete", call(t, srv, "bob", http.MethodPost, path+"/complete", nil, nil), 404)
	// The API has received only metadata. Upload bytes go directly to the object store.
	if len(store.Keys()) != 0 {
		t.Fatal("reserve unexpectedly uploaded image bytes")
	}

	key := strings.TrimPrefix(upload.URL, "https://objects.invalid/")
	if err := store.Put(t.Context(), key, "image/png", data.Bytes()); err != nil {
		t.Fatal(err)
	}

	var ready attachment.Metadata
	expect(t, "complete", call(t, srv, "alice", http.MethodPost, path+"/complete", nil, &ready), 200)

	if ready.Width != 2 || ready.Height != 3 {
		t.Fatal("dimensions were not derived from image bytes")
	}

	expect(t, "other read", call(t, srv, "bob", http.MethodGet, path, nil, nil), 404)
	expect(t, "owner read", call(t, srv, "alice", http.MethodGet, path, nil, nil), 200)

	var workspace httpapi.ProjectWorkspace
	expect(
		t,
		"image-only start",
		call(
			t,
			srv,
			"alice",
			http.MethodPost,
			"/api/projects",
			map[string]any{"content": "", "attachmentIds": []string{upload.ID.String()}},
			&workspace,
		),
		201,
	)
	expect(t, "cannot delete linked image", call(t, srv, "alice", http.MethodDelete, path, nil, nil), 404)
	expect(
		t,
		"delete workspace",
		call(t, srv, "alice", http.MethodDelete, "/api/projects/"+workspace.ID, nil, nil),
		204,
	)

	if len(store.Keys()) != 0 {
		t.Fatal("deleted workspace left object bytes")
	}
}
