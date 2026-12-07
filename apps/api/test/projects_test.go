package test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
)

func call(t *testing.T, srv *httptest.Server, workosUserID, method, path string, body, out any) int {
	t.Helper()

	return callWithKey(t, srv, workosUserID, "", method, path, body, out)
}

func callWithKey(t *testing.T, srv *httptest.Server, workosUserID, key, method, path string, body, out any) int {
	t.Helper()

	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			t.Fatal(err)
		}
	}

	request, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, &payload)
	if err != nil {
		t.Fatal(err)
	}

	request.Header.Set("Content-Type", "application/json")

	if workosUserID != "" {
		request.Header.Set("X-Test-User", workosUserID)
	}

	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}

	if response.StatusCode >= 400 {
		t.Logf("%s %s: %d %s", method, path, response.StatusCode, raw)
	}

	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}

	return response.StatusCode
}

func expect(t *testing.T, what string, got, want int) {
	t.Helper()

	if got != want {
		t.Fatalf("%s: status %d, want %d", what, got, want)
	}
}

func TestAChatFromStartToDeletion(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})
	content := map[string]string{"content": "hello world"}

	expect(t, "start without credentials", call(t, srv, "", http.MethodPost, "/api/projects", content, nil), 401)

	var w httpapi.ProjectWorkspace

	expect(t, "start", call(t, srv, "alice", http.MethodPost, "/api/projects", content, &w), 201)

	if w.Name != "hello world" || w.NameSource != "default" || w.ChatID == "" {
		t.Fatalf("started %+v", w)
	}

	project, messages := "/api/projects/"+w.ID, "/api/chats/"+w.ChatID+"/messages"

	var listed httpapi.ProjectWorkspacePage

	expect(t, "list", call(t, srv, "alice", http.MethodGet, "/api/projects", nil, &listed), 200)

	if len(listed.Items) != 1 || listed.Items[0].ID != w.ID || listed.Items[0].ChatID != w.ChatID ||
		listed.NextCursor != nil {
		t.Fatalf("listed %+v, want the new Workspace", listed)
	}

	expect(t, "list as another User", call(t, srv, "bob", http.MethodGet, "/api/projects", nil, &listed), 200)

	if len(listed.Items) != 0 {
		t.Fatalf("another User sees %+v", listed)
	}

	var history []httpapi.Message

	expect(t, "messages", call(t, srv, "alice", http.MethodGet, messages, nil, &history), 200)

	if len(history) != 1 || history[0].Role != "user" || history[0].Type != "result" ||
		history[0].Content != "hello world" || history[0].Attachments == nil {
		t.Fatalf("history %+v, want the first Message with no Attachments", history)
	}

	var sent httpapi.Message

	expect(
		t,
		"send",
		call(t, srv, "alice", http.MethodPost, messages, map[string]string{"content": "follow-up"}, &sent),
		201,
	)

	var prompt httpapi.Prompt

	expect(t, "edit-and-resend", call(t, srv, "alice", http.MethodPost, messages+"/"+sent.ID+"/edit-and-resend",
		map[string]string{"content": " changed "}, &prompt), 200)

	if prompt != (httpapi.Prompt{Content: "changed"}) {
		t.Fatalf("edit returned %+v", prompt)
	}

	expect(t, "retry", call(t, srv, "alice", http.MethodPost, messages+"/"+history[0].ID+"/retry", nil, &prompt), 200)
	expect(t, "messages after retry", call(t, srv, "alice", http.MethodGet, messages, nil, &history), 200)

	if prompt.Content != "hello world" || len(history) != 1 {
		t.Fatalf("retry returned %+v and left %+v", prompt, history)
	}

	var renamed httpapi.RenamedProjectWorkspace

	expect(t, "rename before any automatic title",
		call(t, srv, "alice", http.MethodPatch, project, map[string]string{"name": " Mine "}, &renamed), 200)

	if renamed.Name != "Mine" {
		t.Fatalf("renamed to %q, want Mine", renamed.Name)
	}

	expect(t, "delete", call(t, srv, "alice", http.MethodDelete, project, nil, nil), 204)
	expect(t, "get after delete", call(t, srv, "alice", http.MethodGet, project, nil, nil), 404)
	expect(t, "messages after delete", call(t, srv, "alice", http.MethodGet, messages, nil, nil), 404)
}

func TestOtherUsersGetTheSame404AsForMissingResources(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})

	var w httpapi.ProjectWorkspace

	expect(
		t,
		"start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "mine"}, &w),
		201,
	)

	var history []httpapi.Message

	expect(t, "messages", call(t, srv, "alice", http.MethodGet, "/api/chats/"+w.ChatID+"/messages", nil, &history), 200)

	missingProject, missingChat := uuid.NewString(), uuid.NewString()

	for _, tt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/projects/%s", nil},
		{http.MethodPatch, "/api/projects/%s", map[string]string{"name": "taken"}},
		{http.MethodDelete, "/api/projects/%s", nil},
		{http.MethodGet, "/api/chats/%c/messages", nil},
		{http.MethodPost, "/api/chats/%c/messages", map[string]string{"content": "hi"}},
		{http.MethodPost, "/api/chats/%c/messages/%m/edit-and-resend", map[string]string{"content": "hi"}},
		{http.MethodPost, "/api/chats/%c/messages/%m/retry", nil},
	} {
		for _, as := range []struct{ user, project, chat string }{
			{"bob", w.ID, w.ChatID},
			{"alice", missingProject, missingChat},
		} {
			path := strings.NewReplacer("%s", as.project, "%c", as.chat, "%m", history[0].ID).Replace(tt.path)
			expect(t, as.user+" "+tt.method+" "+path, call(t, srv, as.user, tt.method, path, tt.body, nil), 404)
		}
	}

	expect(t, "alice still has her Chat",
		call(t, srv, "alice", http.MethodGet, "/api/chats/"+w.ChatID+"/messages", nil, &history), 200)

	if len(history) != 1 {
		t.Fatalf("history %+v changed by another User", history)
	}
}

func TestRequestsAreRejectedForTheRightReason(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})

	var w httpapi.ProjectWorkspace

	expect(
		t,
		"start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "q"}, &w),
		201,
	)

	messages := "/api/chats/" + w.ChatID + "/messages"

	expect(
		t,
		"empty Message",
		call(t, srv, "alice", http.MethodPost, messages, map[string]string{"content": " "}, nil),
		400,
	)
	expect(
		t,
		"malformed Chat ID",
		call(t, srv, "alice", http.MethodGet, "/api/chats/not-a-uuid/messages", nil, nil),
		422,
	)

	for range 9 {
		expect(
			t,
			"send",
			call(t, srv, "alice", http.MethodPost, messages, map[string]string{"content": "again"}, nil),
			201,
		)
	}

	var problem huma.ErrorModel

	expect(t, "send with no Credits left",
		call(t, srv, "alice", http.MethodPost, messages, map[string]string{"content": "again"}, &problem), 429)

	if problem.Type != httpapi.ProblemCreditsExhausted {
		t.Fatalf("problem type %q, want %q", problem.Type, httpapi.ProblemCreditsExhausted)
	}

	expect(t, "start with no Credits left",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "new"}, nil), 429)
}

func TestARepeatedRequestWithTheSameIdempotencyKeyIsAnsweredFromTheFirst(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})
	content := map[string]string{"content": "only once"}

	var first, repeat httpapi.ProjectWorkspace

	expect(t, "start", callWithKey(t, srv, "alice", "start-1", http.MethodPost, "/api/projects", content, &first), 201)
	expect(
		t,
		"repeat",
		callWithKey(t, srv, "alice", "start-1", http.MethodPost, "/api/projects", content, &repeat),
		201,
	)

	if repeat != first {
		t.Fatalf("repeat answered %+v, want %+v", repeat, first)
	}

	var listed httpapi.ProjectWorkspacePage

	expect(t, "list", call(t, srv, "alice", http.MethodGet, "/api/projects", nil, &listed), 200)

	if len(listed.Items) != 1 {
		t.Fatalf("%d Project Workspaces, want 1", len(listed.Items))
	}

	var problem huma.ErrorModel

	expect(t, "same key, other request", callWithKey(t, srv, "alice", "start-1", http.MethodPost, "/api/projects",
		map[string]string{"content": "something else"}, &problem), 422)

	if problem.Type != httpapi.ProblemIdempotencyMismatch {
		t.Fatalf("problem type %q, want %q", problem.Type, httpapi.ProblemIdempotencyMismatch)
	}

	var usage httpapi.Usage

	expect(t, "usage", call(t, srv, "alice", http.MethodGet, "/api/usage", nil, &usage), 200)

	if usage.CreditsRemaining != 9 {
		t.Fatalf("%d Credits left, want 9", usage.CreditsRemaining)
	}
}

func TestTheSidebarPagesThroughEveryProjectWorkspace(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})

	for i := range 5 {
		expect(t, "start", call(t, srv, "alice", http.MethodPost, "/api/projects",
			map[string]string{"content": fmt.Sprint("chat ", i)}, nil), 201)
	}

	var names []string

	path := "/api/projects?limit=2"

	for pages := 0; ; pages++ {
		var page httpapi.ProjectWorkspacePage

		expect(t, "page", call(t, srv, "alice", http.MethodGet, path, nil, &page), 200)

		for _, w := range page.Items {
			names = append(names, w.Name)
		}

		if page.NextCursor == nil {
			if pages != 2 {
				t.Fatalf("%d pages, want 3", pages+1)
			}

			break
		}

		path = "/api/projects?limit=2&cursor=" + *page.NextCursor
	}

	if want := []string{"chat 4", "chat 3", "chat 2", "chat 1", "chat 0"}; !slices.Equal(names, want) {
		t.Fatalf("pages listed %q, want %q", names, want)
	}

	expect(t, "malformed cursor", call(t, srv, "alice", http.MethodGet, "/api/projects?cursor=nope", nil, nil), 422)
}

func TestARepeatOfARequestStillRunningIsAConflict(t *testing.T) {
	pool := databasetest.New(t)
	srv := newAPIOn(t, pool, headerAuthenticator{})

	var w httpapi.ProjectWorkspace

	expect(
		t,
		"start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "q"}, &w),
		201,
	)

	var messages []httpapi.Message

	expect(t, "list", call(t, srv, "alice", http.MethodGet, "/api/chats/"+w.ChatID+"/messages", nil, &messages), 200)

	first, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(t.Context()) }()

	if _, err := first.Exec(t.Context(), `INSERT INTO chat_requests (user_id, idempotency_key, fingerprint)
		SELECT id, 'running', sha256('x') FROM users WHERE workos_user_id = 'alice'`); err != nil {
		t.Fatal(err)
	}

	content := map[string]string{"content": "again"}
	message := "/api/chats/" + w.ChatID + "/messages/" + messages[0].ID

	for path, body := range map[string]any{
		"/api/projects":                        content,
		"/api/chats/" + w.ChatID + "/messages": content,
		message + "/edit-and-resend":           content,
		message + "/retry":                     nil,
	} {
		var problem huma.ErrorModel

		expect(t, path, callWithKey(t, srv, "alice", "running", http.MethodPost, path, body, &problem), 409)

		if problem.Type != httpapi.ProblemRequestInProgress {
			t.Fatalf("%s: problem type %q, want %q", path, problem.Type, httpapi.ProblemRequestInProgress)
		}
	}
}

func TestTextWithANulCharacterIsABadRequest(t *testing.T) {
	srv, _ := newAPI(t, headerAuthenticator{})

	var w httpapi.ProjectWorkspace

	expect(
		t,
		"start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "q"}, &w),
		201,
	)

	for what, request := range map[string]struct {
		method, path string
		body         map[string]string
	}{
		"start":  {http.MethodPost, "/api/projects", map[string]string{"content": "a\x00b"}},
		"send":   {http.MethodPost, "/api/chats/" + w.ChatID + "/messages", map[string]string{"content": "a\x00b"}},
		"rename": {http.MethodPatch, "/api/projects/" + w.ID, map[string]string{"name": "a\x00b"}},
	} {
		expect(t, what, call(t, srv, "alice", request.method, request.path, request.body, nil), 400)
	}
}
