package test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// TestCutoverBenchmark uses a disposable database and a local mock, never paid inference.
func TestCutoverBenchmark(t *testing.T) {
	if os.Getenv("GO_CUTOVER_BENCH") != "1" {
		t.Skip("set GO_CUTOVER_BENCH=1")
	}

	pool := databasetest.New(t)
	logger := slog.New(slog.DiscardHandler)
	users := user.NewService(pool, linkedDirectory{}, logger)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)

	mock := httptest.NewServer(
		mockllm.New(
			mockllm.Config{TTFT: 300 * time.Millisecond, ITL: 20 * time.Millisecond, TokensMin: 80, TokensMax: 320},
		),
	)
	defer mock.Close()

	model := openai.NewModel(mock.Client(), "mock", mock.URL+"/v1", "mock")
	handler, _ := httpapi.NewServer(httpapi.Dependencies{Authenticator: headerAuthenticator{}, Users: users, Usage: credits, Projects: projects, Chats: chats, Completions: chat.NewCompletion(chats, model, nil, time.Minute, time.Minute), Logger: logger}).
		Routes()

	server := httptest.NewServer(handler)
	defer server.Close()

	transport := http.DefaultTransport.(*http.Transport).Clone()

	transport.MaxIdleConnsPerHost = 50
	transport.MaxConnsPerHost = 50
	defer transport.CloseIdleConnections()

	server.Client().Transport = transport

	type seeded struct{ identity, project, chat string }

	seeds := make([]seeded, 500)
	for i := range seeds {
		identity := fmt.Sprintf("bench_%d", i)

		u, err := users.Provision(t.Context(), identity)
		if err != nil {
			t.Fatal(err)
		}

		if _, err = pool.Exec(t.Context(), "UPDATE users SET plan='pro' WHERE id=$1", u.ID); err != nil {
			t.Fatal(err)
		}

		for j := range 7 {
			projectID, chatID := uuid.New(), uuid.New()
			if _, err = pool.Exec(
				t.Context(),
				"INSERT INTO project_workspaces(id,user_id,name,name_source) VALUES($1,$2,'Seeded','user')",
				projectID,
				u.ID,
			); err != nil {
				t.Fatal(err)
			}

			if _, err = pool.Exec(
				t.Context(),
				"INSERT INTO chats(id,project_workspace_id) VALUES($1,$2)",
				chatID,
				projectID,
			); err != nil {
				t.Fatal(err)
			}

			if _, err = pool.Exec(
				t.Context(),
				`INSERT INTO messages(chat_id,position,role,type,content) SELECT $1,n,CASE WHEN n%2=1 THEN 'user'::message_role ELSE 'assistant'::message_role END,'result',repeat('Lambda keeps each Chat isolated. ',CASE WHEN n%2=1 THEN 10 ELSE 50 END) FROM generate_series(1,20) n`,
				chatID,
			); err != nil {
				t.Fatal(err)
			}

			if j == 0 {
				seeds[i] = seeded{identity, projectID.String(), chatID.String()}
			}
		}
	}

	request := func(seed seeded, method, path, body string) (int, []byte, time.Duration) {
		start := time.Now()

		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0, nil, 0
		}

		req.Header.Set("X-Test-User", seed.identity)
		req.Header.Set("Content-Type", "application/json")

		res, err := server.Client().Do(req)
		if err != nil {
			t.Error(err)
			return 0, nil, 0
		}

		defer func() { _ = res.Body.Close() }()

		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Error(err)
		}

		return res.StatusCode, raw, time.Since(start)
	}
	duration := 20 * time.Second

	if v := os.Getenv("GO_BENCH_DURATION"); v != "" {
		var err error

		duration, err = time.ParseDuration(v)
		if err != nil {
			t.Fatal(err)
		}
	}

	var results []map[string]any

	for _, route := range []struct{ name, method, path, body string }{
		{"health", "GET", "/api/health", ""}, {"list", "GET", "/api/projects", ""}, {"project", "GET", "/api/projects/PROJECT", ""}, {"messages", "GET", "/api/chats/CHAT/messages", ""}, {"usage", "GET", "/api/usage", ""}, {"rename", "PATCH", "/api/projects/PROJECT", `{"name":"Renamed"}`}, {"send", "POST", "/api/chats/CHAT/messages", `{"content":"Explain the previous answer"}`}, {"start", "POST", "/api/projects", `{"content":"Explain compaction"}`},
	} {
		if os.Getenv("GO_BENCH_STREAM_ONLY") == "1" {
			break
		}

		if _, err := pool.Exec(t.Context(), "TRUNCATE credit_usage"); err != nil {
			t.Fatal(err)
		}

		var (
			mu        sync.Mutex
			latencies []float64
		)

		statuses := map[int]int{}

		var wg sync.WaitGroup

		start := time.Now()
		deadline := start.Add(duration)

		var next atomic.Uint64

		for range 50 {
			wg.Go(func() {
				for time.Now().Before(deadline) {
					seed := seeds[next.Add(1)%uint64(len(seeds))]
					path := strings.ReplaceAll(
						strings.ReplaceAll(route.path, "PROJECT", seed.project),
						"CHAT",
						seed.chat,
					)
					status, _, elapsed := request(seed, route.method, path, route.body)

					mu.Lock()
					statuses[status]++

					latencies = append(latencies, float64(elapsed.Microseconds())/1000)
					mu.Unlock()
				}
			})
		}

		wg.Wait()
		slices.Sort(latencies)

		percentile := func(p float64) float64 { return latencies[min(int(float64(len(latencies))*p), len(latencies)-1)] }
		results = append(
			results,
			map[string]any{
				"route":          route.name,
				"requestsPerSec": float64(len(latencies)) / time.Since(start).Seconds(),
				"p50Ms":          percentile(.5),
				"p99Ms":          percentile(.99),
				"statuses":       statuses,
			},
		)
	}

	if _, err := pool.Exec(t.Context(), "TRUNCATE credit_usage"); err != nil {
		t.Fatal(err)
	}

	streamTransport := transport.Clone()

	streamTransport.MaxConnsPerHost = 500
	streamTransport.MaxIdleConnsPerHost = 500
	defer streamTransport.CloseIdleConnections()

	server.Client().Transport = streamTransport

	for _, concurrency := range []int{1, 10, 50, 100, 200, 400} {
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			ttfts []float64
		)

		failures := 0

		prepareSlots := make(chan struct{}, 20)

		for i := range concurrency {
			wg.Go(func() {
				seed := seeds[i]

				prepareSlots <- struct{}{}

				status, body, _ := request(seed, "POST", "/api/projects", `{"content":"Explain compaction"}`)

				<-prepareSlots

				var workspace httpapi.ProjectWorkspace
				if status != 201 || json.Unmarshal(body, &workspace) != nil {
					mu.Lock()
					failures++
					mu.Unlock()

					return
				}

				req, err := http.NewRequestWithContext(
					t.Context(),
					"POST",
					server.URL+"/api/chats/"+workspace.ChatID+"/completions",
					nil,
				)
				if err != nil {
					t.Error(err)
					return
				}

				req.Header.Set("X-Test-User", seed.identity)

				start := time.Now()

				response, err := server.Client().Do(req)
				if err != nil {
					t.Error(err)
					return
				}

				defer func() { _ = response.Body.Close() }()

				scanner := bufio.NewScanner(response.Body)
				first := true
				done := false

				for scanner.Scan() {
					line := scanner.Text()
					if strings.HasPrefix(line, `data: {"token"`) && first {
						mu.Lock()

						ttfts = append(ttfts, float64(time.Since(start).Microseconds())/1000)
						mu.Unlock()

						first = false
					}

					if line == "data: [DONE]" {
						done = true
					}
				}

				if scanner.Err() != nil || first || !done {
					mu.Lock()
					failures++
					mu.Unlock()
				}
			})
		}

		wg.Wait()
		slices.Sort(ttfts)

		var p50, p99 float64
		if len(ttfts) > 0 {
			p50 = ttfts[len(ttfts)/2]
			p99 = ttfts[min(int(float64(len(ttfts))*.99), len(ttfts)-1)]
		}

		results = append(
			results,
			map[string]any{"streams": concurrency, "ttftP50Ms": p50, "ttftP99Ms": p99, "failures": failures},
		)
	}

	raw, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	t.Log(string(raw))

	outputPath := "../../../loadtest/results/raw/go-cutover-routes.json"
	if os.Getenv("GO_BENCH_STREAM_ONLY") == "1" {
		outputPath = "../../../loadtest/results/raw/go-cutover-streams.json"
	}

	if err := os.WriteFile(
		outputPath,
		append(bytes.Clone(raw), '\n'),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
}
