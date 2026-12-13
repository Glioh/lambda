package test

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// TestBaselineServer exposes only disposable test services to external load generators.
func TestBaselineServer(t *testing.T) {
	if os.Getenv("GO_BASELINE_SERVER") != "1" {
		t.Skip("set GO_BASELINE_SERVER=1")
	}

	pool := databasetest.New(t)
	logger := slog.New(slog.DiscardHandler)
	users := user.NewService(pool, linkedDirectory{}, logger)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	objects := storagetest.New()
	images := attachment.NewService(pool, objects, logger)
	chats := chat.NewService(pool, projects, credits, images)
	baseModel := openai.NewModel(http.DefaultClient, "mock", "http://127.0.0.1:4200/v1", "mock")

	var (
		errorMu        sync.Mutex
		providerErrors []string
	)

	model := baselineModel(func(ctx context.Context, request ai.Request) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			for token, err := range baseModel.Stream(ctx, request) {
				if err != nil {
					errorMu.Lock()
					if len(providerErrors) < 20 {
						providerErrors = append(providerErrors, fmt.Sprintf("%T: %v", err, err))
					}
					errorMu.Unlock()
				}

				if !yield(token, err) {
					return
				}
			}
		}
	})
	muxErrors := func() []string {
		errorMu.Lock()
		defer errorMu.Unlock()

		return append([]string(nil), providerErrors...)
	}
	handler, _ := httpapi.NewServer(httpapi.Dependencies{Authenticator: headerAuthenticator{}, Users: users, Usage: credits, Projects: projects, Chats: chats, Attachments: images, Completions: chat.NewCompletion(chats, model, model, 45*time.Second, 90*time.Second), Logger: logger}).
		Routes()
	mux := http.NewServeMux()
	mux.Handle("/", handler)

	respond := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")

		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Error(err)
		}
	}
	exec := func(ctx context.Context, sql string) error { _, err := pool.Exec(ctx, sql); return err }

	reseed := func(ctx context.Context) error {
		seedSQL := `TRUNCATE users CASCADE;
 SELECT setseed(0.42);
 INSERT INTO users(workos_user_id,plan,workos_external_id_synced_at) SELECT 'bench_user_'||lpad(n::text,5,'0'),'pro',now() FROM generate_series(0,499)n;
 INSERT INTO project_workspaces(user_id,name,name_source,created_at,updated_at)
 SELECT id,'Seeded chat '||n,'generated',now()-interval '30 days',now()-random()*interval '60 days' FROM users CROSS JOIN LATERAL generate_series(1,(1+floor(random()*12+length(id::text)*0))::int)n;
 INSERT INTO chats(project_workspace_id) SELECT id FROM project_workspaces;
 INSERT INTO messages(chat_id,position,role,type,content,created_at)
 SELECT c.id,n,CASE WHEN n%2=1 THEN 'user'::message_role ELSE 'assistant'::message_role END,'result',
 left(repeat('Lambda keeps each chat isolated so the context window only carries messages from this conversation. ',32),
 CASE WHEN n%2=1 THEN (20+floor(random()*581))::int ELSE (200+floor(random()*2801))::int END),now()-interval '30 days'+n*interval '1 minute'
 FROM chats c CROSS JOIN LATERAL generate_series(1,(1+floor(random()*20+length(c.id::text)*0))::int*2)n;
 ANALYZE users,project_workspaces,chats,messages;`
		if os.Getenv("GO_BASELINE_CAPACITY") == "1" {
			seedSQL = strings.Replace(seedSQL, "generate_series(0,499)", "generate_series(0,3999)", 1)
		}

		return exec(ctx, seedSQL)
	}
	if err := reseed(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := exec(t.Context(), "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"); err != nil {
		t.Fatal(err)
	}

	mux.HandleFunc("GET /__bench/fixture", func(w http.ResponseWriter, r *http.Request) {
		rows, err := pool.Query(
			r.Context(),
			`SELECT u.workos_user_id,json_agg(p.id),json_object_agg(p.id,c.id) FROM users u JOIN project_workspaces p ON p.user_id=u.id JOIN chats c ON c.project_workspace_id=p.id GROUP BY u.id ORDER BY u.workos_user_id`,
		)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer rows.Close()

		var result []map[string]any

		for rows.Next() {
			var (
				id            string
				projects, ids json.RawMessage
			)
			if err := rows.Scan(&id, &projects, &ids); err != nil {
				t.Error(err)
				return
			}

			result = append(result, map[string]any{"userId": id, "plan": "pro", "projectIds": projects, "chatIds": ids})
		}

		if err := rows.Err(); err != nil {
			t.Error(err)
		}

		respond(w, result)
	})
	mux.HandleFunc("POST /__bench/reset", func(w http.ResponseWriter, r *http.Request) {
		if err := reseed(r.Context()); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		_ = exec(r.Context(), "SELECT pg_stat_statements_reset()")

		respond(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /__bench/credits/reset", func(w http.ResponseWriter, r *http.Request) {
		if err := exec(r.Context(), "TRUNCATE credit_usage"); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		respond(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /__bench/db/reset", func(w http.ResponseWriter, r *http.Request) {
		if err := exec(r.Context(), "SELECT pg_stat_statements_reset()"); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		respond(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /__bench/db", func(w http.ResponseWriter, r *http.Request) {
		rows, err := pool.Query(
			r.Context(),
			`SELECT left(regexp_replace(query,'\s+',' ','g'),160),calls,total_exec_time,mean_exec_time,rows FROM pg_stat_statements WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database()) ORDER BY total_exec_time DESC LIMIT 15`,
		)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer rows.Close()

		var report []map[string]any

		for rows.Next() {
			var (
				query        string
				calls, count int64
				total, mean  float64
			)
			if err := rows.Scan(&query, &calls, &total, &mean, &count); err != nil {
				t.Error(err)
				return
			}

			report = append(
				report,
				map[string]any{"query": query, "calls": calls, "total_ms": total, "mean_ms": mean, "rows": count},
			)
		}

		if err := rows.Err(); err != nil {
			t.Error(err)
		}

		respond(w, report)
	})
	mux.HandleFunc("GET /__bench/stats", func(w http.ResponseWriter, _ *http.Request) {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		respond(
			w,
			map[string]any{
				"pid":             os.Getpid(),
				"heapMb":          float64(m.HeapAlloc) / 1024 / 1024,
				"goroutines":      runtime.NumGoroutine(),
				"gc":              m.NumGC,
				"poolConnections": pool.Stat().TotalConns(),
				"providerErrors":  muxErrors(),
			},
		)
	})

	mux.HandleFunc("POST /__bench/image", func(w http.ResponseWriter, r *http.Request) {
		u, err := users.Provision(r.Context(), r.Header.Get("X-Test-User"))
		if err != nil {
			http.Error(w, "unknown user", 400)
			return
		}

		id := uuid.New()
		key := "u/" + u.ID.String() + "/" + id.String() + "/ready/fixture"
		data := make([]byte, 150008)
		copy(data, []byte{137, 80, 78, 71, 13, 10, 26, 10})

		if err := objects.Put(r.Context(), key, "image/png", data); err != nil {
			t.Error(err)
			return
		}

		_, err = pool.Exec(
			r.Context(),
			`INSERT INTO attachments(id,user_id,status,object_key,mime_type,byte_size,width,height) VALUES($1,$2,'ready',$3,'image/png',$4,1024,768)`,
			id,
			u.ID,
			key,
			len(data),
		)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		respond(w, map[string]any{"id": id})
	})

	stopped := make(chan struct{})

	var stopping atomic.Bool

	mux.HandleFunc("POST /__bench/stop", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, map[string]bool{"ok": true})

		if stopping.CompareAndSwap(false, true) {
			close(stopped)
		}
	})

	//nolint:gosec // Test-only fixture accepts Docker Desktop k6 connections.
	listener, err := net.Listen(
		"tcp",
		"0.0.0.0:4400",
	)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(mux)
	server.Config.ErrorLog = slog.NewLogLogger(logger.Handler(), slog.LevelError)
	_ = server.Listener.Close()

	server.Listener = listener
	server.Start()
	defer server.Close()

	t.Log("GO_BASELINE_READY http://localhost:4400")

	select {
	case <-stopped:
	case <-t.Context().Done():
	}
}

type baselineModel func(context.Context, ai.Request) iter.Seq2[string, error]

func (m baselineModel) Stream(ctx context.Context, request ai.Request) iter.Seq2[string, error] {
	return m(ctx, request)
}
