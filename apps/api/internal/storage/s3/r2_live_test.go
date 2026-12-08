package s3

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/config"
)

// TestR2Live runs only when explicitly opted in; it never lists or removes existing objects.
func TestR2Live(t *testing.T) {
	if os.Getenv("RUN_R2_TESTS") != "1" {
		t.Skip("set RUN_R2_TESTS=1 to test the configured private bucket")
	}

	cfg, err := config.LoadR2(os.Getenv)
	if err != nil || cfg.AccountID == "" {
		t.Fatal("complete R2 configuration is required")
	}

	client := &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(client.CloseIdleConnections)
	s := New(client, "https://"+cfg.AccountID+".r2.cloudflarestorage.com", cfg.Bucket, cfg.AccessKey, cfg.SecretKey)
	key := "u/" + uuid.NewString() + "/" + uuid.NewString()
	data := []byte("Lambda private storage integration test")

	upload, err := s.UploadURL(t.Context(), key, "image/png", int64(len(data)))
	if err != nil {
		t.Fatal("could not sign upload")
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, upload.URL, bytes.NewReader(data))
	if err != nil {
		t.Fatal("could not construct upload")
	}

	req.Header = upload.Headers.Clone()

	response, err := client.Do(req)
	if err != nil {
		t.Fatal("direct R2 PUT failed")
	}

	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("R2 PUT status: %d", response.StatusCode)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()

		if err := s.Delete(ctx, key); err != nil {
			t.Error("R2 test object cleanup failed")
		}
	})

	metadata, err := s.Head(t.Context(), key)
	if err != nil || metadata.Size != int64(len(data)) {
		t.Fatal("R2 HEAD failed")
	}

	got, err := s.Get(t.Context(), key, 1024)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("R2 authenticated GET failed")
	}

	signed, err := s.ReadURL(t.Context(), key, time.Now())
	if err != nil {
		t.Fatal("could not sign read")
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, signed, nil)
	if err != nil {
		t.Fatal("could not construct read")
	}

	response, err = client.Do(request)
	if err != nil {
		t.Fatal("signed R2 GET failed")
	}

	_ = response.Body.Close()
	if response.StatusCode != 200 || response.Header.Get("Cache-Control") != "private, immutable" {
		t.Fatalf("signed GET status/cache policy: %d", response.StatusCode)
	}
}

// TestR2CORS verifies browser preflight without changing bucket settings or objects.
func TestR2CORS(t *testing.T) {
	if os.Getenv("RUN_R2_TESTS") != "1" {
		t.Skip("set RUN_R2_TESTS=1 to verify bucket CORS")
	}

	cfg, err := config.LoadR2(os.Getenv)
	if err != nil || cfg.AccountID == "" {
		t.Fatal("complete R2 configuration is required")
	}

	client := &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(client.CloseIdleConnections)
	s := New(client, "https://"+cfg.AccountID+".r2.cloudflarestorage.com", cfg.Bucket, cfg.AccessKey, cfg.SecretKey)

	upload, err := s.UploadURL(t.Context(), "u/"+uuid.NewString()+"/"+uuid.NewString(), "image/png", 10)
	if err != nil {
		t.Fatal("could not sign test upload")
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, upload.URL, nil)
	if err != nil {
		t.Fatal("could not construct preflight")
	}

	request.Header.Set("Origin", cfg.Origins[0])
	request.Header.Set("Access-Control-Request-Method", "PUT")
	request.Header.Set("Access-Control-Request-Headers", "content-type,cache-control")

	response, err := client.Do(request)
	if err != nil {
		t.Fatal("R2 preflight failed")
	}

	_ = response.Body.Close()
	if response.StatusCode >= 300 || response.Header.Get("Access-Control-Allow-Origin") != cfg.Origins[0] {
		t.Fatalf("R2 CORS is not configured for the app origin (status %d)", response.StatusCode)
	}
}
