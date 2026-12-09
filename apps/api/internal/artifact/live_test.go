package artifact_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
	"github.com/Glioh/lambda/apps/api/internal/storage"
	"github.com/Glioh/lambda/apps/api/internal/storage/s3"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

// TestArtifactLive exercises only ordinary file processing in a newly created sandbox and
// deletes only this test's objects. Opt in under the owner's E2B test ceiling (ADR 0015).
func TestArtifactLive(t *testing.T) {
	if os.Getenv("LAMBDA_ARTIFACT_SMOKE") != "1" {
		t.Skip("set LAMBDA_ARTIFACT_SMOKE=1 with E2B, R2 and TEST_DATABASE_URL configured")
	}

	f := newFixture(t, artifact.Limits{})
	cfg, err := config.LoadR2(os.Getenv)
	if err != nil || cfg.AccountID == "" || os.Getenv("E2B_API_KEY") == "" {
		t.Fatal("E2B and complete R2 configuration are required")
	}

	client := &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(client.CloseIdleConnections)
	store := s3.New(
		client,
		"https://"+cfg.AccountID+".r2.cloudflarestorage.com",
		cfg.Bucket,
		cfg.AccessKey,
		cfg.SecretKey,
	)
	logger := slog.New(slog.DiscardHandler)
	f.atts = attachment.NewService(f.pool, store, logger)
	f.chats = chat.NewService(f.pool, project.NewService(f.pool, f.atts), usage.NewService(f.pool), f.atts)
	f.runs = agent.NewService(f.pool, f.chats)

	provider, err := e2b.New(e2b.Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	sandboxes, err := sandbox.NewService(f.pool, provider, sandbox.Config{
		TemplateID: "rki5dems9wqfm4r03t7g", ConfigVersion: "e2b-restricted-v1", Env: "artifact-smoke",
		MaxLifetime: 90 * time.Second,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := artifact.NewService(f.pool, sandboxes, f.atts, store, artifact.Limits{}, logger)
	if err != nil {
		t.Fatal(err)
	}

	u, other := f.newUser(t), f.newUser(t)
	image := pngBytes(t)

	upload, err := f.atts.Request(t.Context(), u.ID, "image/png", int64(len(image)))
	if err != nil {
		t.Fatal(err)
	}

	keys := []string{"u/" + u.ID.String() + "/" + upload.ID.String()}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		for _, key := range keys {
			if err := store.Delete(ctx, key); err != nil {
				t.Error("live artifact object cleanup failed")
			}
		}
	})

	if err := store.Put(t.Context(), keys[0], "image/png", image); err != nil {
		t.Fatal("R2 input upload failed")
	}

	if _, err := f.atts.Complete(t.Context(), u.ID, upload.ID); err != nil {
		t.Fatal("R2 input finalization failed")
	}

	var readyKey string
	if err := f.pool.QueryRow(t.Context(), `SELECT object_key FROM attachments WHERE id=$1`, upload.ID).
		Scan(&readyKey); err != nil {
		t.Fatal(err)
	}

	keys = append(keys, readyKey)
	run := f.newRun(t, u, upload.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := sandboxes.ReleaseRun(ctx, run.ID); err != nil {
			t.Errorf("live sandbox cleanup: %v", err)
		}
	})

	input, err := svc.CopyInput(t.Context(), u.ID, run.ID, upload.ID)
	if err != nil {
		t.Fatalf("input transfer: %v", err)
	}

	command := fmt.Sprintf("mkdir -p /home/user/output; wc -c < '%s' > /home/user/output/size.txt", input)

	exec, err := sandboxes.Exec(t.Context(), run.ID, sandbox.ExecRequest{Command: command, Timeout: 15 * time.Second})
	if err != nil || exec.ExitCode != 0 || exec.Outcome != sandbox.OutcomeCompleted {
		t.Fatalf("file processing: outcome=%s exit=%d error=%v", exec.Outcome, exec.ExitCode, err)
	}

	want := []byte(fmt.Sprintf("%d\n", len(image)))
	sum := sha256.Sum256(want)

	results, err := svc.Publish(t.Context(), run.ID, []artifact.Output{{Path: "size.txt", SHA256: sum[:]}})
	if err != nil || len(results) != 1 || !results[0].Committed {
		t.Fatalf("publication: %+v, %v", results, err)
	}

	var key string
	if err := f.pool.QueryRow(t.Context(), `SELECT object_key FROM artifacts WHERE id=$1`, results[0].ArtifactID).
		Scan(&key); err != nil {
		t.Fatal(err)
	}

	keys = append(keys, key)

	got, err := svc.Read(t.Context(), u.ID, results[0].ArtifactID)
	if err != nil || !bytes.Equal(got.Data, want) {
		t.Fatal("owner artifact retrieval failed")
	}

	if _, err := svc.Read(t.Context(), other.ID, results[0].ArtifactID); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatal("foreign user could retrieve artifact")
	}
	// Prove that the real storage listing includes artifact keys, without sweeping existing data.
	found := false
	if err := store.List(t.Context(), func(object storage.Object) error {
		found = found || object.Key == key
		return nil
	}); err != nil || !found {
		t.Fatal("artifact object is invisible to orphan cleanup")
	}

	t.Logf(
		"evidence: input_bytes=%d output_bytes=%d checksum_verified=true owner_only=true cleanup_visible=true",
		len(image),
		len(want),
	)
}
