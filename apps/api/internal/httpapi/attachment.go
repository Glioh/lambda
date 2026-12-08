package httpapi

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type (
	attachmentPath struct {
		AttachmentID string `path:"attachmentId" format:"uuid"`
	}
	requestAttachmentInput struct {
		Body struct {
			MimeType string `json:"mimeType" enum:"image/png,image/jpeg,image/webp"`
			ByteSize int64  `json:"byteSize" minimum:"1" maximum:"4194304"`
		}
	}
)

// AttachmentUploadOutput is a direct PUT capability; no upload bytes pass through Lambda.
type (
	AttachmentUploadOutput struct{ Body attachment.Upload }
	// AttachmentOutput is validated metadata for a ready image.
	AttachmentOutput struct{ Body attachment.Metadata }
	// AttachmentReadOutput is an owner-only, expiring GET capability.
	AttachmentReadOutput struct {
		CacheControl string `header:"Cache-Control"`
		Body         struct {
			URL string `json:"url"`
		}
	}
)

func (s *Server) attachmentUser(ctx context.Context) (user.User, error) {
	u, err := requestUser(ctx)
	if err != nil {
		return user.User{}, err
	}

	if s.attachments == nil {
		return user.User{}, huma.Error503ServiceUnavailable("Attachment storage is unavailable.")
	}

	return u, nil
}

func (s *Server) requestAttachment(ctx context.Context, in *requestAttachmentInput) (*AttachmentUploadOutput, error) {
	u, err := s.attachmentUser(ctx)
	if err != nil {
		return nil, err
	}

	upload, err := s.attachments.Request(ctx, u.ID, in.Body.MimeType, in.Body.ByteSize)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &AttachmentUploadOutput{Body: upload}, nil
}

func (s *Server) completeAttachment(ctx context.Context, in *attachmentPath) (*AttachmentOutput, error) {
	u, id, err := s.attachmentIDs(ctx, in)
	if err != nil {
		return nil, err
	}

	a, err := s.attachments.Complete(ctx, u.ID, id)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	return &AttachmentOutput{Body: a}, nil
}

func (s *Server) readAttachment(ctx context.Context, in *attachmentPath) (*AttachmentReadOutput, error) {
	u, id, err := s.attachmentIDs(ctx, in)
	if err != nil {
		return nil, err
	}

	url, err := s.attachments.Read(ctx, u.ID, id)
	if err != nil {
		return nil, s.failure(ctx, err)
	}

	out := &AttachmentReadOutput{CacheControl: "private, no-store"}
	out.Body.URL = url

	return out, nil
}

func (s *Server) deleteAttachment(ctx context.Context, in *attachmentPath) (*struct{}, error) {
	u, id, err := s.attachmentIDs(ctx, in)
	if err != nil {
		return nil, err
	}

	if err := s.attachments.Delete(ctx, u.ID, id); err != nil {
		return nil, s.failure(ctx, err)
	}

	return nil, nil
}

func (s *Server) attachmentIDs(ctx context.Context, in *attachmentPath) (user.User, uuid.UUID, error) {
	u, err := s.attachmentUser(ctx)
	if err != nil {
		return user.User{}, uuid.Nil, err
	}

	id, err := parseID(in.AttachmentID)

	return u, id, err
}

func (s *Server) attachmentRoutes(api huma.API) {
	huma.Register(
		api,
		s.protected(
			api,
			huma.Operation{
				OperationID:   "requestAttachmentUpload",
				Method:        "POST",
				Path:          "/api/attachments",
				Summary:       "Reserve an image and get a direct upload URL",
				Tags:          []string{"attachments"},
				DefaultStatus: 201,
				Errors:        []int{400, 429, 503},
			},
		),
		s.requestAttachment,
	)
	huma.Register(
		api,
		s.protected(
			api,
			huma.Operation{
				OperationID: "completeAttachment",
				Method:      "POST",
				Path:        "/api/attachments/{attachmentId}/complete",
				Summary:     "Decode and validate an uploaded image",
				Tags:        []string{"attachments"},
				Errors:      []int{400, 404, 503},
			},
		),
		s.completeAttachment,
	)
	huma.Register(
		api,
		s.protected(
			api,
			huma.Operation{
				OperationID: "getAttachmentURL",
				Method:      "GET",
				Path:        "/api/attachments/{attachmentId}",
				Summary:     "Get an owner-only signed image URL",
				Tags:        []string{"attachments"},
				Errors:      []int{404, 503},
			},
		),
		s.readAttachment,
	)
	huma.Register(
		api,
		s.protected(
			api,
			huma.Operation{
				OperationID:   "deleteAttachment",
				Method:        "DELETE",
				Path:          "/api/attachments/{attachmentId}",
				Summary:       "Discard an unused Attachment",
				Tags:          []string{"attachments"},
				DefaultStatus: 204,
				Errors:        []int{404, 503},
			},
		),
		s.deleteAttachment,
	)
}
