package artifact_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/artifact"
)

func TestPublishContextJSONUsesArtifactLifecycleWithoutVM(t *testing.T) {
	f := newFixture(t, artifact.Limits{MaxFileBytes: 1024, MaxRunBytes: 2048, MaxFiles: 2})
	u := f.newUser(t)
	run := f.newRun(t, u)
	value := json.RawMessage(`{"records":[1,2,3]}`)

	meta, err := f.svc.PublishJSON(t.Context(), u.ID, run.ID, "tool-result.json", value)
	if err != nil || meta.RunID != run.ID || meta.ContentType != "application/json" {
		t.Fatal("context Artifact did not commit")
	}

	got, err := f.svc.Read(t.Context(), u.ID, meta.ID)
	if err != nil || !bytes.Equal(got.Data, value) {
		t.Fatal("context Artifact corrupted")
	}

	if len(f.fake.Creates()) != 0 {
		t.Fatal("host context publication created a VM")
	}

	if _, err := f.svc.PublishJSON(
		t.Context(),
		uuid.New(),
		run.ID,
		"foreign.json",
		value,
	); !errors.Is(
		err,
		artifact.ErrNotFound,
	) {
		t.Fatal("foreign publication accepted")
	}

	for _, bad := range []struct {
		name  string
		value json.RawMessage
	}{
		{"../escape.json", value}, {"wrong.txt", value}, {"invalid.json", json.RawMessage(`{"broken":`)}, {"huge.json", json.RawMessage(`"` + string(bytes.Repeat([]byte("x"), 1024)) + `"`)}, {"utf8.json", json.RawMessage{34, 255, 34}},
	} {
		if _, err := f.svc.PublishJSON(t.Context(), u.ID, run.ID, bad.name, bad.value); err == nil {
			t.Fatal("invalid context publication accepted")
		}
	}

	if _, err := f.svc.PublishJSON(t.Context(), u.ID, run.ID, "tool-result.json", value); err == nil {
		t.Fatal("duplicate context publication claimed success")
	}

	f.store.putErr = errors.New("injected-upload-failure")
	if _, err := f.svc.PublishJSON(t.Context(), u.ID, run.ID, "upload-failed.json", value); err == nil {
		t.Fatal("failed upload claimed success")
	}

	if _, err := f.runs.Finalize(t.Context(), u, run.ID, "cancelled", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.PublishJSON(
		t.Context(),
		u.ID,
		run.ID,
		"late.json",
		value,
	); !errors.Is(
		err,
		artifact.ErrRunNotActive,
	) {
		t.Fatal("late context publication accepted")
	}
}
