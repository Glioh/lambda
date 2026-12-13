// Package storage defines the private object operations used by Attachments and Artifacts and
// owns the durable queue of pending object deletions.
package storage

import (
	"context"
	"net/http"
	"time"
)

// Upload is a short-lived direct upload capability. Headers must be sent unchanged.
type Upload struct {
	URL     string      `json:"url"`
	Headers http.Header `json:"headers"`
}

// Object is the metadata needed for validation and orphan cleanup.
type Object struct {
	Key      string
	Size     int64
	Modified time.Time
}

// Store stores private image bytes. Implementations must bound Get to limit bytes.
type Store interface {
	UploadURL(context.Context, string, string, int64) (Upload, error)
	ReadURL(context.Context, string, time.Time) (string, error)
	Head(context.Context, string) (Object, error)
	Get(context.Context, string, int64) ([]byte, error)
	Put(context.Context, string, string, []byte) error
	Delete(context.Context, string) error
	List(context.Context, func(Object) error) error
}
