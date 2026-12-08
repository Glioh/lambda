package httpapi

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// Routes registers every operation and returns the router with the Huma API that
// documents it. This is the single place where routes are composed.
func (s *Server) Routes() (http.Handler, huma.API) {
	mux := http.NewServeMux()
	config := huma.DefaultConfig("Lambda API", "0.1.0")
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		bearerScheme: {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	api := humago.New(mux, config)
	api.UseMiddleware(s.logRequest)

	huma.Register(api, huma.Operation{
		OperationID: "getHealth",
		Method:      http.MethodGet,
		Path:        "/api/health",
		Summary:     "Check API health",
		Tags:        []string{"health"},
	}, s.getHealth)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "getUsage",
		Method:      http.MethodGet,
		Path:        "/api/usage",
		Summary:     "Get the caller's Credits in the current Usage Window",
		Tags:        []string{"usage"},
	}), s.getUsage)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "listProjects",
		Method:      http.MethodGet,
		Path:        "/api/projects",
		Summary:     "List the caller's most recently active Project Workspaces",
		Description: "Pages newest first by last activity. A Project Workspace that becomes active while " +
			"you page moves ahead of the cursor: later pages can miss it but never repeat it, so " +
			"reload from the first page after a change.",
		Tags: []string{"projects"},
	}), s.listProjects)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID:   "createProject",
		Method:        http.MethodPost,
		Path:          "/api/projects",
		Summary:       "Start a Chat in a new Project Workspace, spending one Credit",
		Tags:          []string{"projects"},
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusBadRequest, http.StatusConflict, http.StatusTooManyRequests},
	}), s.createProject)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "getProject",
		Method:      http.MethodGet,
		Path:        "/api/projects/{projectId}",
		Summary:     "Get a Project Workspace",
		Tags:        []string{"projects"},
		Errors:      []int{http.StatusNotFound},
	}), s.getProject)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "renameProject",
		Method:      http.MethodPatch,
		Path:        "/api/projects/{projectId}",
		Summary:     "Rename a Project Workspace",
		Description: "Allowed at any time; no automatic title replaces a name the User chose.",
		Tags:        []string{"projects"},
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound},
	}), s.renameProject)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID:   "deleteProject",
		Method:        http.MethodDelete,
		Path:          "/api/projects/{projectId}",
		Summary:       "Delete a Project Workspace and everything in it",
		Tags:          []string{"projects"},
		DefaultStatus: http.StatusNoContent,
		Errors:        []int{http.StatusNotFound},
	}), s.deleteProject)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "listMessages",
		Method:      http.MethodGet,
		Path:        "/api/chats/{chatId}/messages",
		Summary:     "List a Chat's Messages, oldest first",
		Tags:        []string{"messages"},
		Errors:      []int{http.StatusNotFound},
	}), s.listMessages)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID:   "sendMessage",
		Method:        http.MethodPost,
		Path:          "/api/chats/{chatId}/messages",
		Summary:       "Send a Message, spending one Credit for its answer",
		Tags:          []string{"messages"},
		DefaultStatus: http.StatusCreated,
		Errors: []int{
			http.StatusBadRequest,
			http.StatusNotFound,
			http.StatusConflict,
			http.StatusTooManyRequests,
		},
	}), s.sendMessage)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "editAndResendMessage",
		Method:      http.MethodPost,
		Path:        "/api/chats/{chatId}/messages/{messageId}/edit-and-resend",
		Summary:     "Edit a Message and delete everything after it, spending one Credit for the new answer",
		Tags:        []string{"messages"},
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests},
	}), s.editMessage)

	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "retryMessage",
		Method:      http.MethodPost,
		Path:        "/api/chats/{chatId}/messages/{messageId}/retry",
		Summary:     "Ask again: delete a Message's answer and what follows, spending one Credit",
		Tags:        []string{"messages"},
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests},
	}), s.retryMessage)

	huma.Register(
		api,
		s.protected(
			api,
			huma.Operation{
				OperationID: "completeChat",
				Responses: map[string]*huma.Response{
					"200": {
						Description: "SSE: status (thinking/compacting), token, error and [DONE] frames",
						Content: map[string]*huma.MediaType{
							"text/event-stream": {Schema: &huma.Schema{Type: "string"}},
						},
					},
				},
				Method:  http.MethodPost,
				Path:    "/api/chats/{chatId}/completions",
				Summary: "Stream the Chat's paid generation",
				Tags:    []string{"messages"},
				Errors:  []int{404, 409, 503},
			},
		),
		s.completeChat,
	)

	s.attachmentRoutes(api)

	return mux, api
}
