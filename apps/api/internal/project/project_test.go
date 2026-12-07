package project_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/project"
)

func TestDefaultNameUsesTheFirstTenWordsOfTheFirstMessage(t *testing.T) {
	for input, want := range map[string]string{
		"Can you help me understand binary search trees in Java please?": "Can you help me understand binary search trees in Java",
		"A short message":                      "A short message",
		"  multiple   spaces\tand\nnewlines  ": "multiple spaces and newlines",
		"":                                     "New project",
		" \t\n":                                "New project",
	} {
		if got := project.DefaultName(input); got != want {
			t.Errorf("DefaultName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDefaultNameFitsTheNameLimit(t *testing.T) {
	for name, input := range map[string]string{
		"one long word":  strings.Repeat("a", 10_000),
		"ten long words": strings.TrimSpace(strings.Repeat(strings.Repeat("b", 20)+" ", 10)),
		"multibyte":      strings.Repeat("é", 500),
		"emoji":          strings.Repeat("😀", 500),
		"boundary":       strings.Repeat("c", project.MaxNameChars),
		"cut at a space": strings.Repeat("d", project.MaxNameChars-1) + " e",
		"one over":       strings.Repeat("f", project.MaxNameChars+1),
	} {
		got := project.DefaultName(input)
		if n := utf8.RuneCountInString(got); n == 0 || n > project.MaxNameChars || got != strings.TrimSpace(got) ||
			!strings.HasPrefix(input, got) {
			t.Errorf("%s: DefaultName = %d characters %.20q, want a trimmed prefix of 1 to %d",
				name, n, got, project.MaxNameChars)
		}
	}
}

func TestNamesPostgreSQLCannotStoreAreRejectedOrCleaned(t *testing.T) {
	f := newFixture(t)
	id, _ := f.workspace(t, f.owner, "default")

	for _, name := range []string{"a\x00b", "caf\xc3"} {
		if _, err := f.projects.Rename(t.Context(), f.owner, id, name); !errors.Is(err, project.ErrNameInvalid) {
			t.Errorf("Rename(%q): %v, want ErrNameInvalid", name, err)
		}
	}

	if kept, err := f.projects.SetGeneratedName(t.Context(), f.owner, id, "Ti\x00tle \xff"); err != nil || !kept {
		t.Fatalf("SetGeneratedName: %v, %v; want the title cleaned and kept", kept, err)
	}

	if got := f.get(t, id).Name; got != "Title �" {
		t.Fatalf("name %q, want the NUL dropped and the invalid byte replaced", got)
	}
}

type fixture struct {
	pool     *pgxpool.Pool
	projects *project.Service
	owner    uuid.UUID
	other    uuid.UUID
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	pool := databasetest.New(t)
	f := fixture{pool: pool, projects: project.NewService(pool)}
	f.owner, f.other = f.user(t), f.user(t)

	return f
}

func (f fixture) user(t *testing.T) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO users (workos_user_id) VALUES ($1) RETURNING id`,
		"user_"+uuid.NewString()).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func (f fixture) workspace(t *testing.T, userID uuid.UUID, name string) (id, chatID uuid.UUID) {
	t.Helper()

	if err := f.pool.QueryRow(t.Context(), `INSERT INTO project_workspaces (user_id, name)
		VALUES ($1, $2) RETURNING id`, userID, name).Scan(&id); err != nil {
		t.Fatal(err)
	}

	if err := f.pool.QueryRow(t.Context(), `INSERT INTO chats (project_workspace_id) VALUES ($1) RETURNING id`, id).
		Scan(&chatID); err != nil {
		t.Fatal(err)
	}

	return id, chatID
}

func (f fixture) get(t *testing.T, id uuid.UUID) project.Workspace {
	t.Helper()

	w, err := f.projects.Get(t.Context(), f.owner, id)
	if err != nil {
		t.Fatal(err)
	}

	return w
}

func TestListReturnsOnlyTheUsersWorkspacesMostRecentFirst(t *testing.T) {
	f := newFixture(t)
	older, olderChat := f.workspace(t, f.owner, "older")
	newer, _ := f.workspace(t, f.owner, "newer")
	f.workspace(t, f.other, "someone else's")

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE project_workspaces SET updated_at = now() - interval '1 hour' WHERE id = $1`,
		older,
	); err != nil {
		t.Fatal(err)
	}

	page, err := f.projects.List(t.Context(), f.owner, nil, 50)
	if err != nil {
		t.Fatal(err)
	}

	got := page.Workspaces
	if len(got) != 2 || got[0].ID != newer || got[1].ID != older || page.Next != nil {
		t.Fatalf("List = %+v, want newer then older and no next page", page)
	}

	if got[1].ChatID != olderChat || got[1].Name != "older" || got[1].NameSource != project.NameDefault {
		t.Fatalf("older Workspace %+v, want its Chat %s and default name", got[1], olderChat)
	}
}

func TestPagesCoverEveryWorkspaceExactlyOnce(t *testing.T) {
	f := newFixture(t)

	rapid.Check(t, func(rt *rapid.T) {
		userID := f.user(t)
		count := rapid.IntRange(0, 30).Draw(rt, "workspaces")
		size := rapid.IntRange(1, 8).Draw(rt, "pageSize")

		for i := range count {
			f.workspace(t, userID, fmt.Sprint(i))
		}

		if _, err := f.pool.Exec(t.Context(), `UPDATE project_workspaces
			SET updated_at = timestamptz '2030-01-01' + (abs(hashtext(id::text)) % 3) * interval '1 second'
			WHERE user_id = $1`, userID); err != nil {
			rt.Fatal(err)
		}

		rows, _ := f.pool.Query(t.Context(), `SELECT id FROM project_workspaces WHERE user_id = $1
			ORDER BY updated_at DESC, id DESC`, userID)

		want, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			rt.Fatal(err)
		}

		var got []uuid.UUID

		var after *project.Cursor

		for {
			page, err := f.projects.List(t.Context(), userID, after, size)
			if err != nil {
				rt.Fatal(err)
			}

			for _, w := range page.Workspaces {
				got = append(got, w.ID)
			}

			if page.Next == nil {
				break
			}

			if len(page.Workspaces) != size {
				rt.Fatalf("a page with a next cursor has %d Workspaces, want %d", len(page.Workspaces), size)
			}

			after = page.Next
		}

		if !slices.Equal(got, want) {
			rt.Fatalf("pages listed %v, want %v", got, want)
		}
	})
}

func TestPagingWhileWorkspacesBecomeActive(t *testing.T) {
	f := newFixture(t)

	rapid.Check(t, func(rt *rapid.T) {
		userID := f.user(t)
		count := rapid.IntRange(1, 25).Draw(rt, "workspaces")
		size := rapid.IntRange(1, 6).Draw(rt, "pageSize")

		var ids []uuid.UUID

		for i := range count {
			id, _ := f.workspace(t, userID, fmt.Sprint(i))
			ids = append(ids, id)
		}

		touched := map[uuid.UUID]bool{}
		seen := map[uuid.UUID]int{}

		var after *project.Cursor

		for {
			page, err := f.projects.List(t.Context(), userID, after, size)
			if err != nil {
				rt.Fatal(err)
			}

			for _, w := range page.Workspaces {
				seen[w.ID]++
			}

			if page.Next == nil {
				break
			}

			after = page.Next

			for _, id := range rapid.SliceOfNDistinct(rapid.SampledFrom(ids), 0, 3, rapid.ID).Draw(rt, "touch") {
				f.touch(t, id)

				touched[id] = true
			}
		}

		for _, id := range ids {
			if n := seen[id]; n > 1 || n == 0 && !touched[id] {
				rt.Fatalf("Workspace %s listed %d times (touched %v)", id, n, touched[id])
			}
		}
	})
}

func TestGetAndDeleteHideOtherUsersWorkspaces(t *testing.T) {
	f := newFixture(t)
	id, _ := f.workspace(t, f.owner, "mine")

	for name, attempt := range map[string]func(uuid.UUID, uuid.UUID) error{
		"Get":    func(u, w uuid.UUID) error { _, err := f.projects.Get(t.Context(), u, w); return err },
		"Delete": func(u, w uuid.UUID) error { return f.projects.Delete(t.Context(), u, w) },
		"Rename": func(u, w uuid.UUID) error { _, err := f.projects.Rename(t.Context(), u, w, "taken"); return err },
	} {
		for _, target := range []struct {
			name   string
			userID uuid.UUID
			id     uuid.UUID
		}{{"another User's", f.other, id}, {"missing", f.owner, uuid.New()}} {
			if err := attempt(target.userID, target.id); !errors.Is(err, project.ErrNotFound) {
				t.Errorf("%s of a %s Workspace: %v, want ErrNotFound", name, target.name, err)
			}
		}
	}

	if w := f.get(t, id); w.Name != "mine" {
		t.Fatalf("Workspace %+v changed by another User", w)
	}

	if err := f.projects.Delete(t.Context(), f.owner, id); err != nil {
		t.Fatal(err)
	}

	if _, err := f.projects.Get(t.Context(), f.owner, id); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("Get after Delete: %v, want ErrNotFound", err)
	}
}

func TestRenameWorksBeforeAnyAutomaticTitle(t *testing.T) {
	f := newFixture(t)
	id, _ := f.workspace(t, f.owner, "default name")

	name, err := f.projects.Rename(t.Context(), f.owner, id, "  renamed  ")
	if err != nil || name != "renamed" {
		t.Fatalf("Rename = %q, %v; want renamed", name, err)
	}

	if w := f.get(t, id); w.Name != "renamed" || w.NameSource != project.NameUser {
		t.Fatalf("stored Workspace %+v, want the User's name", w)
	}
}

func TestRenameRejectsInvalidNamesBeforeLookingTheWorkspaceUp(t *testing.T) {
	f := newFixture(t)

	for _, tt := range []struct {
		name string
		want error
	}{{"\t ", project.ErrNameEmpty}, {strings.Repeat("x", 101), project.ErrNameTooLong}} {
		if _, err := f.projects.Rename(t.Context(), f.owner, uuid.New(), tt.name); !errors.Is(err, tt.want) {
			t.Errorf("Rename(%q): %v, want %v", tt.name, err, tt.want)
		}
	}

	if _, err := f.projects.Rename(t.Context(), f.owner, uuid.New(), strings.Repeat("é", 100)); !errors.Is(
		err, project.ErrNotFound,
	) {
		t.Fatalf("100-character name rejected as %v, want it judged valid", err)
	}
}

func TestAnAutomaticTitleReplacesOnlyTheDefaultName(t *testing.T) {
	f := newFixture(t)
	id, _ := f.workspace(t, f.owner, "default name")

	if ok, err := f.projects.SetGeneratedName(t.Context(), f.owner, id, "  "); ok || err != nil {
		t.Fatalf("blank title: %v, %v; want it ignored", ok, err)
	}

	if w := f.get(t, id); w.Name != "default name" || w.NameSource != project.NameDefault {
		t.Fatalf("after a failed attempt %+v, want the default name kept", w)
	}

	if ok, err := f.projects.SetGeneratedName(t.Context(), f.other, id, "Stolen"); ok || err != nil {
		t.Fatalf("another User's title: %v, %v; want it ignored", ok, err)
	}

	if ok, err := f.projects.SetGeneratedName(t.Context(), f.owner, id, strings.Repeat("t", 150)); !ok || err != nil {
		t.Fatalf("first title: %v, %v", ok, err)
	}

	if w := f.get(t, id); w.Name != strings.Repeat("t", 100) || w.NameSource != project.NameGenerated {
		t.Fatalf("after a title %+v, want it cut to 100 characters", w)
	}

	if ok, _ := f.projects.SetGeneratedName(t.Context(), f.owner, id, "Second title"); ok {
		t.Fatal("a second automatic title replaced the first")
	}

	if _, err := f.projects.Rename(t.Context(), f.owner, id, "Mine"); err != nil {
		t.Fatalf("rename after a generated title: %v", err)
	}

	renamed, _ := f.workspace(t, f.owner, "default name")
	if _, err := f.projects.Rename(t.Context(), f.owner, renamed, "Chosen early"); err != nil {
		t.Fatal(err)
	}

	if ok, _ := f.projects.SetGeneratedName(t.Context(), f.owner, renamed, "Late title"); ok {
		t.Fatal("an automatic title replaced the User's name")
	}

	if w := f.get(t, renamed); w.Name != "Chosen early" {
		t.Fatalf("Workspace %+v, want the User's name kept", w)
	}
}

func TestARenameRacingAnAutomaticTitleAlwaysKeepsTheUsersName(t *testing.T) {
	f := newFixture(t)

	ids := make([]uuid.UUID, 40)
	for i := range ids {
		ids[i], _ = f.workspace(t, f.owner, "default name")
	}

	var wg sync.WaitGroup

	errs := make(chan error, 2*len(ids))
	start := make(chan struct{})

	for _, id := range ids {
		wg.Go(func() {
			<-start

			_, err := f.projects.Rename(t.Context(), f.owner, id, "Mine")
			errs <- err
		})
		wg.Go(func() {
			<-start

			_, err := f.projects.SetGeneratedName(t.Context(), f.owner, id, "Generated")
			errs <- err
		})
	}

	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, id := range ids {
		if w := f.get(t, id); w.Name != "Mine" || w.NameSource != project.NameUser {
			t.Fatalf("Workspace %+v, want the User's name", w)
		}
	}
}

func (f fixture) touch(t *testing.T, id uuid.UUID) {
	t.Helper()

	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		return f.projects.TouchTx(t.Context(), tx, id)
	}); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) begin(t *testing.T) pgx.Tx {
	t.Helper()

	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })

	if _, err := tx.Exec(t.Context(), `SELECT 1`); err != nil {
		t.Fatal(err)
	}

	return tx
}

func TestActivityNeverMovesBackward(t *testing.T) {
	f := newFixture(t)

	for name, later := range map[string]func(id uuid.UUID){
		"touch": func(id uuid.UUID) { f.touch(t, id) },
		"rename": func(id uuid.UUID) {
			if _, err := f.projects.Rename(t.Context(), f.owner, id, "renamed"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		id, _ := f.workspace(t, f.owner, name)
		early := f.begin(t)

		later(id)

		latest := f.get(t, id).UpdatedAt

		if err := f.projects.TouchTx(t.Context(), early, id); err != nil {
			t.Fatal(err)
		}

		if err := early.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := f.get(t, id).UpdatedAt; got.Before(latest) {
			t.Errorf("after a %s, an older transaction moved activity back from %s to %s", name, latest, got)
		}
	}
}

func TestActivityNeverMovesBackwardAfterWaitingForATouch(t *testing.T) {
	f := newFixture(t)
	id, _ := f.workspace(t, f.owner, "w")
	early, later := f.begin(t), f.begin(t)

	if err := f.projects.TouchTx(t.Context(), later, id); err != nil {
		t.Fatal(err)
	}

	touched := make(chan error, 1)

	go func() { touched <- f.projects.TouchTx(t.Context(), early, id) }()

	databasetest.WaitUntilBlockedBy(t, f.pool, later)

	if err := later.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	latest := f.get(t, id).UpdatedAt

	if err := <-touched; err != nil {
		t.Fatal(err)
	}

	if err := early.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := f.get(t, id).UpdatedAt; got.Before(latest) {
		t.Fatalf("the waiting older transaction moved activity back from %s to %s", latest, got)
	}
}

func TestAWorkspaceTouchedByAnOlderTransactionIsNotListedTwice(t *testing.T) {
	f := newFixture(t)
	a, _ := f.workspace(t, f.owner, "a")
	b, _ := f.workspace(t, f.owner, "b")
	early := f.begin(t)

	f.touch(t, b)
	f.touch(t, a)

	first, err := f.projects.List(t.Context(), f.owner, nil, 1)
	if err != nil || len(first.Workspaces) != 1 || first.Workspaces[0].ID != a || first.Next == nil {
		t.Fatalf("first page %+v (%v), want Workspace a and a cursor", first, err)
	}

	if err := f.projects.TouchTx(t.Context(), early, a); err != nil {
		t.Fatal(err)
	}

	if err := early.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	rest, err := f.projects.List(t.Context(), f.owner, first.Next, project.MaxPageSize)
	if err != nil {
		t.Fatal(err)
	}

	for _, w := range rest.Workspaces {
		if w.ID == a {
			t.Fatalf("Workspace a listed on both pages")
		}
	}
}
