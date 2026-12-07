package database_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
)

// ownedWorkspace is a seeded Project Workspace and the User who owns it.
type ownedWorkspace struct {
	workspace

	owner uuid.UUID
}

// expectWrite fails rt unless the write succeeded exactly when allowed, and a rejected
// write was rejected by an ownership check (SQLSTATE 23514).
func expectWrite(rt *rapid.T, err error, allowed bool) {
	rt.Helper()

	if allowed {
		if err != nil {
			rt.Fatalf("write that keeps ownership rejected: %v", err)
		}

		return
	}

	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23514" {
		rt.Fatalf("write that breaks ownership: got %v, want SQLSTATE 23514", err)
	}
}

// TestOwnershipSurvivesAnySequenceOfWrites runs random sequences of writes that try to
// reparent rows or link Attachments across Users. The schema must allow exactly the writes
// that keep User → Project Workspace → Chat → Message ownership intact, and after every
// write no Attachment may be linked to another User's Message.
func TestOwnershipSurvivesAnySequenceOfWrites(t *testing.T) {
	pool := databasetest.New(t)

	var users []uuid.UUID

	var workspaces []ownedWorkspace

	for i := range 3 {
		u := createUser(t, pool)
		users = append(users, u)

		for j := range 2 {
			w := seedWorkspace(t, pool, u, fmt.Sprintf("workspace %d.%d", i, j))
			workspaces = append(workspaces, ownedWorkspace{workspace: w, owner: u})
		}
	}

	var chatIDs, workspaceIDs, ownerIDs []uuid.UUID
	for _, w := range workspaces {
		chatIDs = append(chatIDs, w.chatID)
		workspaceIDs = append(workspaceIDs, w.id)
		ownerIDs = append(ownerIDs, w.owner)
	}

	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(t.Context(), sql, args...)
		return err
	}

	rapid.Check(t, func(rt *rapid.T) {
		rt.Repeat(map[string]func(*rapid.T){
			"link an Attachment to a Message": func(rt *rapid.T) {
				owner := rapid.SampledFrom(users).Draw(rt, "attachmentOwner")
				w := rapid.SampledFrom(workspaces).Draw(rt, "workspace")
				message := rapid.SampledFrom(w.messageIDs).Draw(rt, "message")

				// Link either when the Attachment is created or by updating it afterwards.
				var err error
				if rapid.Bool().Draw(rt, "linkOnInsert") {
					err = exec(`INSERT INTO attachments
						(user_id, message_id, status, object_key, mime_type, byte_size, width, height)
						VALUES ($1, $2, 'ready', $3, 'image/png', 1, 1, 1)`, owner, message, "u/"+uuid.NewString())
				} else {
					attachment := insert(t, pool, `INSERT INTO attachments
						(user_id, status, object_key, mime_type, byte_size, width, height)
						VALUES ($1, 'ready', $2, 'image/png', 1, 1, 1) RETURNING id`, owner, "u/"+uuid.NewString())
					err = exec(`UPDATE attachments SET message_id = $2 WHERE id = $1`, attachment, message)
				}

				expectWrite(rt, err, owner == w.owner)
			},
			"move a Chat": func(rt *rapid.T) {
				from := rapid.SampledFrom(workspaces).Draw(rt, "from")
				to := rapid.SampledFrom(workspaces).Draw(rt, "to")
				err := exec(`UPDATE chats SET project_workspace_id = $2 WHERE id = $1`, from.chatID, to.id)
				expectWrite(rt, err, from.id == to.id)
			},
			"move a Message": func(rt *rapid.T) {
				from := rapid.SampledFrom(workspaces).Draw(rt, "from")
				message := rapid.SampledFrom(from.messageIDs).Draw(rt, "message")
				to := rapid.SampledFrom(workspaces).Draw(rt, "to")
				err := exec(`UPDATE messages SET chat_id = $2 WHERE id = $1`, message, to.chatID)
				expectWrite(rt, err, from.chatID == to.chatID)
			},
			"give a Project Workspace to a User": func(rt *rapid.T) {
				w := rapid.SampledFrom(workspaces).Draw(rt, "workspace")
				owner := rapid.SampledFrom(users).Draw(rt, "owner")
				err := exec(`UPDATE project_workspaces SET user_id = $2 WHERE id = $1`, w.id, owner)
				expectWrite(rt, err, owner == w.owner)
			},
		})

		// A broken ownership link is permanent, so checking the end state once per sequence
		// catches any action that broke it.
		var crossLinked, intactChats int
		if err := pool.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM attachments a
				JOIN messages m ON m.id = a.message_id
				JOIN chats c ON c.id = m.chat_id
				JOIN project_workspaces p ON p.id = c.project_workspace_id
				WHERE p.user_id <> a.user_id),
			(SELECT count(*) FROM chats c
				JOIN project_workspaces p ON p.id = c.project_workspace_id
				JOIN unnest($1::uuid[], $2::uuid[], $3::uuid[]) AS seeded (chat_id, workspace_id, user_id)
					ON seeded.chat_id = c.id AND seeded.workspace_id = p.id AND seeded.user_id = p.user_id)`,
			chatIDs, workspaceIDs, ownerIDs).Scan(&crossLinked, &intactChats); err != nil {
			rt.Fatal(err)
		}

		if crossLinked != 0 {
			rt.Fatalf("%d Attachments linked to another User's Message", crossLinked)
		}

		if intactChats != len(workspaces) {
			rt.Fatalf("%d of %d Chats still belong to their Project Workspace and User",
				intactChats, len(workspaces))
		}
	})
}
