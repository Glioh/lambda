package httpapi

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/project"
)

// ProjectWorkspace is a Project Workspace in API responses. Huma names its OpenAPI schema
// after this type, so renaming it changes the public contract and the generated client.
type ProjectWorkspace struct {
	ID         string    `json:"id" format:"uuid"`
	ChatID     string    `json:"chatId" format:"uuid" doc:"The Project Workspace's Chat"`
	Name       string    `json:"name"`
	NameSource string    `json:"nameSource" enum:"default,generated,user" doc:"Where the name came from; default may still be replaced by an automatic title"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt" doc:"Last activity; the sidebar is ordered by it"`
}

func projectWorkspace(w project.Workspace) ProjectWorkspace {
	return ProjectWorkspace{
		ID: w.ID.String(), ChatID: w.ChatID.String(), Name: w.Name, NameSource: string(w.NameSource),
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

// ProjectWorkspaceOutput is the Huma output for one Project Workspace.
type ProjectWorkspaceOutput struct {
	Body ProjectWorkspace
}

// ProjectWorkspacePage is one page of the sidebar, most recently active first.
type ProjectWorkspacePage struct {
	Items      []ProjectWorkspace `json:"items"`
	NextCursor *string            `json:"nextCursor" nullable:"true" doc:"Pass as cursor for the next page; null on the last page"`
}

// ProjectWorkspacePageOutput is the Huma output for the sidebar list.
type ProjectWorkspacePageOutput struct {
	Body ProjectWorkspacePage
}

type listProjectsInput struct {
	Cursor string `query:"cursor" doc:"nextCursor from the previous page"`
	Limit  int    `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

type projectPath struct {
	ProjectID string `path:"projectId" format:"uuid"`
}

// CreateProjectRequest starts a Chat in a new Project Workspace.
type CreateProjectRequest struct {
	AttachmentIDs []uuid.UUID `json:"attachmentIds,omitempty" maxItems:"4"`
	Content       string      `json:"content" maxLength:"10000" doc:"The first Message of the new Chat"`
}

type createProjectInput struct {
	IdempotencyKey string `header:"Idempotency-Key" maxLength:"255" pattern:"^[!-~]+$" doc:"Repeat a lost request without starting a second Chat"`
	Body           CreateProjectRequest
}

type renameProjectInput struct {
	ProjectID string `path:"projectId" format:"uuid"`
	Body      RenameProjectRequest
}

// RenameProjectRequest gives a Project Workspace a manual name.
type RenameProjectRequest struct {
	Name string `json:"name" doc:"Trimmed; 1 to 100 characters"`
}

// RenamedProjectWorkspace is the name a rename saved.
type RenamedProjectWorkspace struct {
	ID   string `json:"id" format:"uuid"`
	Name string `json:"name"`
}

// RenamedProjectWorkspaceOutput is the Huma output for a rename.
type RenamedProjectWorkspaceOutput struct {
	Body RenamedProjectWorkspace
}

func encodeCursor(c project.Cursor) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(c.UpdatedAt.UTC().Format(time.RFC3339Nano) + " " + c.ID.String()),
	)
}

func decodeCursor(s string) (*project.Cursor, error) {
	if s == "" {
		return nil, nil //nolint:nilnil // No cursor is the first page, not an error.
	}

	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		at, id, _ := strings.Cut(string(raw), " ")

		var c project.Cursor
		if c.UpdatedAt, err = time.Parse(time.RFC3339Nano, at); err == nil {
			if c.ID, err = uuid.Parse(id); err == nil {
				return &c, nil
			}
		}
	}

	return nil, huma.Error422UnprocessableEntity("Invalid cursor.")
}

func (s *Server) listProjects(ctx context.Context, in *listProjectsInput) (*ProjectWorkspacePageOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	after, err := decodeCursor(in.Cursor)
	if err != nil {
		return nil, err
	}

	page, err := s.projects.List(ctx, u.ID, after, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	out := &ProjectWorkspacePageOutput{
		Body: ProjectWorkspacePage{Items: make([]ProjectWorkspace, len(page.Workspaces))},
	}
	for i, w := range page.Workspaces {
		out.Body.Items[i] = projectWorkspace(w)
	}

	if page.Next != nil {
		next := encodeCursor(*page.Next)
		out.Body.NextCursor = &next
	}

	return out, nil
}

func (s *Server) createProject(ctx context.Context, in *createProjectInput) (*ProjectWorkspaceOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	w, err := s.chats.Start(ctx, u, in.Body.Content, in.IdempotencyKey, in.Body.AttachmentIDs...)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &ProjectWorkspaceOutput{Body: projectWorkspace(w)}, nil
}

func (s *Server) getProject(ctx context.Context, in *projectPath) (*ProjectWorkspaceOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseID(in.ProjectID)
	if err != nil {
		return nil, err
	}

	w, err := s.projects.Get(ctx, u.ID, id)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &ProjectWorkspaceOutput{Body: projectWorkspace(w)}, nil
}

func (s *Server) renameProject(ctx context.Context, in *renameProjectInput) (*RenamedProjectWorkspaceOutput, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseID(in.ProjectID)
	if err != nil {
		return nil, err
	}

	name, err := s.projects.Rename(ctx, u.ID, id, in.Body.Name)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &RenamedProjectWorkspaceOutput{Body: RenamedProjectWorkspace{ID: id.String(), Name: name}}, nil
}

func (s *Server) deleteProject(ctx context.Context, in *projectPath) (*struct{}, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return nil, err
	}

	id, err := parseID(in.ProjectID)
	if err != nil {
		return nil, err
	}

	if err := s.projects.Delete(ctx, u.ID, id); err != nil {
		return nil, s.failure(ctx, err)
	}

	return nil, nil //nolint:nilnil // huma answers a nil output with the 204 DefaultStatus.
}
