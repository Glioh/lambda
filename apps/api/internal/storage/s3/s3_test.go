package s3

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSignedCapabilities(t *testing.T) {
	s := New(
		http.DefaultClient,
		"https://account.r2.cloudflarestorage.com",
		"private-bucket",
		"test-access",
		"test-secret",
	)

	upload, err := s.UploadURL(t.Context(), "u/user/image", "image/png", 1234)
	if err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(upload.URL)
	if err != nil {
		t.Fatal(err)
	}

	signed := u.Query().Get("X-Amz-SignedHeaders")
	for _, header := range []string{"content-length", "content-type", "cache-control"} {
		if !strings.Contains(signed, header) {
			t.Fatalf("missing signed %s: %s", header, signed)
		}
	}

	if upload.Headers.Get("Content-Type") != "image/png" || upload.Headers.Get("Content-Length") != "1234" ||
		u.Query().Get("X-Amz-Expires") != "300" {
		t.Fatal("upload constraints are incorrect")
	}

	first := time.Date(2026, 12, 7, 12, 1, 0, 0, time.UTC)

	a, err := s.ReadURL(t.Context(), "u/user/image/ready/version", first)
	if err != nil {
		t.Fatal(err)
	}

	b, err := s.ReadURL(t.Context(), "u/user/image/ready/version", first.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	c, err := s.ReadURL(t.Context(), "u/user/image/ready/version", first.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	if a != b || a == c {
		t.Fatal("read capabilities must be stable within an hourly bucket")
	}
}
