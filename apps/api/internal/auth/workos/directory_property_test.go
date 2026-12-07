package workos_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/auth/workos"
)

// linkOutcome is how LinkExternalID should end for one WorkOS response sequence.
type linkOutcome struct {
	conflict string // non-empty: an *auth.ExternalIDConflictError reporting this value
	failed   bool   // a plain, retryable error
	put      bool   // whether an update is sent
}

// expectedLink states the external_id sync rules for linking want: a failed read is
// retryable; a value WorkOS already holds is kept, and is a conflict unless it is want; an
// update rejected as taken (409, or 422 about external_id) is a conflict, and any other
// rejected update is retryable.
func expectedLink(want, held string, getStatus, putStatus int, putNamesExternalID bool) linkOutcome {
	switch {
	case getStatus != 0:
		return linkOutcome{failed: true}
	case held == want:
		return linkOutcome{}
	case held != "":
		return linkOutcome{conflict: held}
	case putStatus == 0:
		return linkOutcome{put: true}
	case putStatus == http.StatusConflict || putStatus == http.StatusUnprocessableEntity && putNamesExternalID:
		return linkOutcome{put: true, conflict: want}
	default:
		return linkOutcome{put: true, failed: true}
	}
}

func TestLinkExternalIDFollowsTheSyncRulesForEveryWorkOSResponse(t *testing.T) {
	f := &fakeUserManagement{}
	directory := workos.NewDirectory("sk_test_fake", f.serve(t).URL)
	failures := []int{400, 401, 403, 404, 409, 422, 429, 500, 502, 503}

	rapid.Check(t, func(rt *rapid.T) {
		id := uuid.UUID(rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(rt, "id"))
		held := rapid.OneOf(
			rapid.Just[any](nil),
			rapid.Just[any](""),
			rapid.Just[any](id.String()),
			rapid.Map(rapid.StringN(1, 40, -1), func(s string) any { return s }),
		).Draw(rt, "held")
		getStatus := rapid.OneOf(rapid.Just(0), rapid.SampledFrom(failures)).Draw(rt, "getStatus")
		putStatus := rapid.OneOf(rapid.Just(0), rapid.SampledFrom(failures)).Draw(rt, "putStatus")
		putNamesExternalID := rapid.Bool().Draw(rt, "putNamesExternalID")

		f.mu.Lock()

		f.externalID, f.getStatus, f.putStatus, f.gets, f.puts = held, getStatus, putStatus, 0, nil
		f.putBody = `{"message":"invalid email"}`
		if putNamesExternalID {
			f.putBody = `{"code":"external_id_conflict","message":"external_id is already in use"}`
		}
		f.mu.Unlock()

		err := directory.LinkExternalID(t.Context(), "user_01", id)

		heldString, _ := held.(string)
		want := expectedLink(id.String(), heldString, getStatus, putStatus, putNamesExternalID)

		conflict, isConflict := errors.AsType[*auth.ExternalIDConflictError](err)

		switch {
		case want.conflict != "":
			if !isConflict || conflict.ExternalID != want.conflict || conflict.WorkOSUserID != "user_01" {
				rt.Fatalf("error %v, want a conflict with %q", err, want.conflict)
			}
		case want.failed:
			if err == nil || isConflict {
				rt.Fatalf("error %v, want a retryable failure", err)
			}
		case err != nil:
			rt.Fatalf("error %v, want success", err)
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		wantPuts := []string(nil)
		if want.put {
			wantPuts = []string{id.String()}
		}

		if f.gets != 1 || !slices.Equal(f.puts, wantPuts) {
			rt.Fatalf("%d GETs and PUTs %v, want one GET and PUTs %v", f.gets, f.puts, wantPuts)
		}
	})
}
