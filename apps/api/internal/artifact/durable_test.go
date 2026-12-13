package artifact_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/artifact"
)

func TestPublishJSONOnceIsIdempotentPerIdentity(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u := f.newUser(t)
	run := f.newRun(t, u)
	id := uuid.New()
	value := []byte(`{"result":"offloaded"}`)

	first, err := f.svc.PublishJSONOnce(t.Context(), u.ID, run.ID, id, "tool-result-"+id.String()+".json", value)
	if err != nil || first.ID != id {
		t.Fatalf("first=%+v err=%v", first, err)
	}

	again, err := f.svc.PublishJSONOnce(t.Context(), u.ID, run.ID, id, "tool-result-"+id.String()+".json", value)
	if err != nil || again.ID != id || f.count(t, "run_id=$1", run.ID) != 1 || len(f.artifactObjects()) != 1 {
		t.Fatalf("replay=%+v err=%v rows=%d objects=%d", again, err, f.count(t, "run_id=$1", run.ID),
			len(f.artifactObjects()))
	}

	if _, err := f.svc.PublishJSONOnce(
		t.Context(), u.ID, run.ID, id, "tool-result-"+id.String()+".json", []byte(`{"result":"changed"}`),
	); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatalf("changed bytes err=%v", err)
	}

	other := f.newUser(t)
	if _, err := f.svc.PublishJSONOnce(
		t.Context(), other.ID, run.ID, id, "tool-result-"+id.String()+".json", value,
	); !errors.Is(err, artifact.ErrNotFound) {
		t.Fatalf("foreign user err=%v", err)
	}
}

// An attempt that reserved and uploaded but died before committing leaves a pending row; the
// retry completes that row instead of publishing a second Artifact.
func TestPublishJSONOnceCompletesAnInterruptedPublication(t *testing.T) {
	f := newFixture(t, artifact.Limits{})
	u := f.newUser(t)
	run := f.newRun(t, u)
	id := uuid.New()
	name := "tool-result-" + id.String() + ".json"
	value := []byte(`{"result":"interrupted"}`)

	var puts atomic.Int32

	f.store.afterPut = func() {
		if puts.Add(1) == 1 {
			// Simulate the worker dying after the upload: the commit never happens.
			if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
				t.Error(err)
			}
		}
	}

	if _, err := f.svc.PublishJSONOnce(t.Context(), u.ID, run.ID, id, name, value); err == nil {
		t.Fatal("publication against an ended run reported success")
	}

	// The failed commit abandoned the identity: it is spent and never reused.
	if _, err := f.svc.PublishJSONOnce(t.Context(), u.ID, run.ID, id, name, value); err == nil {
		t.Fatal("spent identity published again")
	}

	// A genuinely interrupted attempt leaves the row pending (no abandon ran).
	run2 := f.newRun(t, u)
	id2 := uuid.New()
	name2 := "tool-result-" + id2.String() + ".json"
	key := "u/" + u.ID.String() + "/artifacts/" + run2.ID.String() + "/" + id2.String()

	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO artifacts (id, user_id, run_id, chat_id, name, status, object_key, mime_type, byte_size, sha256)
		VALUES ($1, $2, $3, $4, $5, 'pending', $6, 'application/json', $7, sha256($8))`,
		id2, u.ID, run2.ID, run2.ChatID, name2, key, len(value), value,
	); err != nil {
		t.Fatal(err)
	}

	f.store.afterPut = nil

	got, err := f.svc.PublishJSONOnce(t.Context(), u.ID, run2.ID, id2, name2, value)
	if err != nil || got.ID != id2 {
		t.Fatalf("resume=%+v err=%v", got, err)
	}

	if n := f.count(t, "run_id=$1 AND status='committed'", run2.ID); n != 1 {
		t.Fatalf("committed rows=%d", n)
	}

	content, err := f.svc.Read(t.Context(), u.ID, id2)
	if err != nil || string(content.Data) != string(value) {
		t.Fatalf("read=%q err=%v", content.Data, err)
	}
}
