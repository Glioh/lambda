package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Glioh/lambda/apps/api/internal/secrets"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// secretBodyLimit bounds a put body: the largest value plus JSON framing.
const secretBodyLimit = secrets.MaxValueBytes + 256

type (
	secretPath struct {
		Purpose string `path:"purpose" enum:"github_mcp"`
	}
	// Huma's body validation and decoding errors echo the whole request body in the problem
	// response, so the put body is read raw and decoded here with fixed error messages. The
	// documented request schema is SecretValue, attached after registration.
	putSecretInput struct {
		Purpose string `path:"purpose" enum:"github_mcp"`
		RawBody []byte
	}
)

// SecretValue is the put request body.
type SecretValue struct {
	Value string `json:"value" doc:"The credential: 1 to 4096 visible ASCII characters. Write-only: never returned."`
}

// decodeSecretValue accepts exactly one JSON object with one string "value" and nothing after.
func decodeSecretValue(body []byte) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()

	var in struct {
		Value *string `json:"value"`
	}

	if decoder.Decode(&in) != nil || in.Value == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return "", false
	}

	return *in.Value, true
}

type (
	// Secret is a secret's metadata. No response ever contains a value.
	Secret struct {
		ID             string     `json:"id"                       format:"uuid"`
		Purpose        string     `json:"purpose"                  enum:"github_mcp"`
		Version        int32      `json:"version"                  minimum:"1"`
		Revoked        bool       `json:"revoked"`
		CreatedAt      time.Time  `json:"createdAt"`
		UpdatedAt      time.Time  `json:"updatedAt"`
		LastResolvedAt *time.Time `json:"lastResolvedAt,omitempty"`
	}
	// SecretOutput is one secret's metadata.
	SecretOutput struct{ Body Secret }
	// SecretListOutput lists the caller's secret metadata.
	SecretListOutput struct {
		Body struct {
			Secrets []Secret `json:"secrets"`
		}
	}
)

func secretMetadata(m secrets.Metadata) Secret {
	return Secret{
		ID: m.ID.String(), Purpose: string(m.Purpose), Version: m.Version, Revoked: m.Revoked,
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, LastResolvedAt: m.LastResolvedAt,
	}
}

func (s *Server) secretUser(ctx context.Context) (user.User, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return user.User{}, err
	}

	if s.secrets == nil {
		return user.User{}, huma.Error503ServiceUnavailable("Secret storage is unavailable.")
	}

	return u, nil
}

// secretFailure maps secrets errors to fixed messages; anything else is a logged bare 500.
func (s *Server) secretFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return huma.Error404NotFound("Secret not found.")
	case errors.Is(err, secrets.ErrInvalid):
		return huma.Error400BadRequest("Secret values must be 1 to 4096 visible ASCII characters.")
	}

	return s.failure(ctx, err)
}

func (s *Server) listSecrets(ctx context.Context, _ *struct{}) (*SecretListOutput, error) {
	u, err := s.secretUser(ctx)
	if err != nil {
		return nil, err
	}

	list, err := s.secrets.List(ctx, u.ID)
	if err != nil {
		return nil, s.secretFailure(ctx, err)
	}

	out := &SecretListOutput{}
	out.Body.Secrets = make([]Secret, 0, len(list))

	for _, m := range list {
		out.Body.Secrets = append(out.Body.Secrets, secretMetadata(m))
	}

	return out, nil
}

func (s *Server) putSecret(ctx context.Context, in *putSecretInput) (*SecretOutput, error) {
	u, err := s.secretUser(ctx)
	if err != nil {
		return nil, err
	}

	value, ok := decodeSecretValue(in.RawBody)
	if !ok {
		return nil, huma.Error400BadRequest(`The body must be one JSON object {"value": string}.`)
	}

	m, err := s.secrets.Put(ctx, u.ID, secrets.Purpose(in.Purpose), value)
	if err != nil {
		return nil, s.secretFailure(ctx, err)
	}

	return &SecretOutput{Body: secretMetadata(m)}, nil
}

func (s *Server) revokeSecret(ctx context.Context, in *secretPath) (*SecretOutput, error) {
	u, err := s.secretUser(ctx)
	if err != nil {
		return nil, err
	}

	m, err := s.secrets.Revoke(ctx, u.ID, secrets.Purpose(in.Purpose))
	if err != nil {
		return nil, s.secretFailure(ctx, err)
	}

	return &SecretOutput{Body: secretMetadata(m)}, nil
}

func (s *Server) deleteSecret(ctx context.Context, in *secretPath) (*struct{}, error) {
	u, err := s.secretUser(ctx)
	if err != nil {
		return nil, err
	}

	if err := s.secrets.Delete(ctx, u.ID, secrets.Purpose(in.Purpose)); err != nil {
		return nil, s.secretFailure(ctx, err)
	}

	return nil, nil
}

func (s *Server) secretRoutes(api huma.API) {
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "listSecrets", Method: http.MethodGet, Path: "/api/secrets",
		Summary: "List the caller's secret metadata (never values)", Tags: []string{"secrets"},
		Errors: []int{503},
	}), s.listSecrets)
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "putSecret", Method: http.MethodPut, Path: "/api/secrets/{purpose}",
		Summary: "Create or replace the caller's secret for a purpose",
		Description: "Write-only: the value is encrypted at rest and no endpoint returns it. Replacing " +
			"increments the version and clears a revocation.",
		Tags: []string{"secrets"}, MaxBodyBytes: secretBodyLimit, Errors: []int{400, 413, 503},
	}), s.putSecret)

	// Document the JSON body that putSecret decodes itself (see putSecretInput).
	put := api.OpenAPI().Paths["/api/secrets/{purpose}"].Put
	put.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
		"application/json": {
			Schema: api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[SecretValue](), true, "SecretValue"),
		},
	}}
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "revokeSecret", Method: http.MethodPost, Path: "/api/secrets/{purpose}/revoke",
		Summary: "Revoke the caller's secret until it is replaced", Tags: []string{"secrets"},
		Errors: []int{404, 503},
	}), s.revokeSecret)
	huma.Register(api, s.protected(api, huma.Operation{
		OperationID: "deleteSecret", Method: http.MethodDelete, Path: "/api/secrets/{purpose}",
		Summary: "Delete the caller's secret", Tags: []string{"secrets"},
		DefaultStatus: http.StatusNoContent, Errors: []int{404, 503},
	}), s.deleteSecret)
}
