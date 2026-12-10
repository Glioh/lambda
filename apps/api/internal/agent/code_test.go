package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func recordCode(t *testing.T, f boundaryFixture, code string) (user.User, Run, uuid.UUID, uuid.UUID, ai.ToolCall) {
	t.Helper()
	u, run, _, _, _ := f.start(t, "code-"+uuid.NewString())
	inv, attempt := uuid.New(), uuid.New()
	args, _ := json.Marshal(map[string]string{"code": code})
	call := ai.ToolCall{ID: "code-parent", Name: "codemode", Arguments: args}

	request := ai.InvocationRequest{InvocationID: inv.String(), AttemptID: attempt.String()}
	result := ai.InvocationResult{
		InvocationID: inv.String(),
		AttemptID:    attempt.String(),
		Stop:         ai.StopToolCalls,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
		ToolCalls:    []ai.ToolCall{call},
	}
	if _, err := f.runs.RecordAttempt(t.Context(), u, run.ID, inv, attempt, 2, request, result, nil); err != nil {
		t.Fatal(err)
	}

	return u, run, inv, attempt, call
}

func TestCodeDisabledAndInputValidation(t *testing.T) {
	f := newBoundaryFixture(t)
	u, run, inv, attempt, call := recordCode(t, f, "return 1")
	if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, inv, attempt, call); err == nil {
		t.Fatal("disabled executor accepted")
	}

	for _, input := range []string{`{}`, `{"code":""}`, `{"code":"return 1","code":"return 2"}`, `{"code":"return 1","host":"x"}`, `{"code":"x"} {}`, `{"code":"` + strings.Repeat("x", 4097) + `"}`} {
		if _, err := parseCode([]byte(input)); err == nil {
			t.Fatalf("accepted %s", input[:min(80, len(input))])
		}
	}
}

func TestCodeDestroyFailureCannotCommitSuccess(t *testing.T) {
	f := newBoundaryFixture(t)
	fake := &sandboxtest.Fake{DestroyErr: func(string) error { return sandboxtest.ErrInjected }}

	sb, err := sandbox.NewService(
		f.pool,
		fake,
		sandbox.Config{TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "test"},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetCodeSandbox(sb)
	u, run, inv, attempt, call := recordCode(t, f, "return 1")
	t.Cleanup(func() { fake.DestroyErr = nil; _ = sb.ReleaseRun(context.Background(), run.ID) })

	fake.OnExec = func(ctx context.Context, _ string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
		_, encoded, ok := strings.Cut(spec.Command, `Buffer.from("`)
		if !ok {
			t.Fatal("bootstrap encoding missing")
		}

		encoded, _, _ = strings.Cut(encoded, `","base64")`)

		script, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}

		settings, _, _ := bytes.Cut(script, []byte(";\n"))

		var config struct {
			Capability string `json:"capability"`
		}
		if json.Unmarshal(bytes.TrimPrefix(settings, []byte("const settings=")), &config) != nil ||
			config.Capability == "" {
			t.Fatal("bootstrap capability missing")
		}

		frame, _ := json.Marshal(
			codeFrame{Capability: config.Capability, Sequence: 1, Operation: "return", Value: json.RawMessage(`1`)},
		)
		if _, err := spec.Exchange(ctx, sandbox.Stdout, append(frame, '\n')); err != nil {
			return sandbox.ExecResult{}, err
		}

		return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted}, nil
	}

	if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, inv, attempt, call); err == nil {
		t.Fatal("failed cleanup reported successful code")
	}

	if state := toolState(t, f, run.ID, inv, call); state != "reserved" {
		t.Fatalf("tool state=%s", state)
	}

	allocation, err := sb.Allocation(t.Context(), run.ID)
	if err != nil || allocation.State != "cleanup_pending" {
		t.Fatalf("cleanup state=%s error=%v", allocation.State, err)
	}
}

func TestCodeFramesAndNestedIdentity(t *testing.T) {
	f := newBoundaryFixture(t)
	fake := &sandboxtest.Fake{}

	sb, err := sandbox.NewService(
		f.pool,
		fake,
		sandbox.Config{TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "test"},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetCodeSandbox(sb)

	u, run, inv, attempt, parent := recordCode(t, f, "return 1")
	if _, err := sb.Exec(t.Context(), run.ID, sandbox.ExecRequest{Command: "allocate"}); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sb.ReleaseRun(context.Background(), run.ID) })

	scope := runScope{
		userID:        u.ID,
		workspaceID:   run.ProjectWorkspaceID,
		chatID:        run.ChatID,
		runID:         run.ID,
		generationID:  run.GenerationID,
		configVersion: run.ConfigVersion,
	}

	_, _, err = f.runs.reserveToolExecution(
		t.Context(),
		scope,
		inv,
		attempt,
		parent,
		codeDescriptor(),
		uuid.New(),
		bytes.Repeat([]byte{1}, 32),
	)
	if err != nil {
		t.Fatal(err)
	}

	newSession := func() *codeSession {
		return &codeSession{
			svc:        f.runs,
			scope:      scope,
			invocation: inv,
			attempt:    attempt,
			parent:     parent,
			capability: "test-capability",
		}
	}
	frame := func(sequence int, op string) []byte {
		b, _ := json.Marshal(codeFrame{Capability: "test-capability", Sequence: sequence, Operation: op})
		return append(b, '\n')
	}

	for _, attack := range []string{"wrong_capability", "replay", "unknown", "oversize", "stderr", "after_close", "unknown_field", "duplicate_key", "foreign_user", "foreign_vm", "out_of_order", "metadata_budget", "mixed_case", "transcript", "terminal_replay"} {
		t.Run(attack, func(t *testing.T) {
			c := newSession()
			raw := frame(1, "discover")
			kind := sandbox.Stdout

			switch attack {
			case "foreign_user":
				c.scope.userID = uuid.New()
			case "foreign_vm":
				c.sandboxID = "other-vm"
			case "out_of_order":
				raw = frame(2, "discover")
			case "metadata_budget":
				c.sequence = 12
				raw = frame(13, "discover")
			case "mixed_case":
				raw = bytes.ReplaceAll(raw, []byte("capability"), []byte("Capability"))
			case "transcript":
				c.bytes = codeTranscriptLimit
			case "terminal_replay":
				c.result = json.RawMessage(`{"value":1}`)
			case "wrong_capability":
				raw = bytes.ReplaceAll(raw, []byte("test-capability"), []byte("stolen-capability"))
			case "replay":
				c.sequence = 1
			case "unknown":
				raw = frame(1, "http")
			case "oversize":
				raw = bytes.Repeat([]byte("x"), codeFrameLimit+1)
			case "stderr":
				kind = sandbox.Stderr
			case "after_close":
				c.closed = true
			case "unknown_field":
				raw = []byte(
					`{"capability":"test-capability","sequence":1,"operation":"discover","run_id":"foreign"}` + "\n",
				)
			case "duplicate_key":
				raw = []byte(`{"capability":"test-capability","sequence":1,"sequence":2,"operation":"discover"}` + "\n")
			}

			if _, err := c.exchange(t.Context(), kind, raw); err == nil {
				t.Fatal("hostile frame accepted")
			}
		})
	}

	second := parent
	second.ID = "another-code-parent"
	if _, _, err := f.runs.reserveToolExecution(
		t.Context(),
		scope,
		inv,
		attempt,
		second,
		codeDescriptor(),
		uuid.New(),
		bytes.Repeat([]byte{2}, 32),
	); !errors.Is(
		err,
		ErrToolBudgetExceeded,
	) {
		t.Fatalf("second Code Mode admission=%v", err)
	}

	c := newSession()
	raw := frame(1, "discover")
	if reply, err := c.exchange(t.Context(), sandbox.Stdout, raw[:7]); err != nil || len(reply) != 0 {
		t.Fatal("partial frame handling")
	}

	if reply, err := c.exchange(
		t.Context(),
		sandbox.Stdout,
		raw[7:],
	); err != nil || !bytes.Contains(reply, []byte(mockToolName)) ||
		bytes.Contains(reply, []byte("codemode")) {
		t.Fatalf("discovery = %s, %v", reply, err)
	}

	invoke, _ := json.Marshal(
		codeFrame{
			Capability: c.capability,
			Sequence:   2,
			Operation:  "invoke",
			Name:       mockToolName,
			Arguments:  json.RawMessage(`{"key":"alpha"}`),
		},
	)
	if reply, err := c.exchange(
		t.Context(),
		sandbox.Stdout,
		append(invoke, '\n'),
	); err != nil ||
		!bytes.Contains(reply, []byte("mock alpha")) {
		t.Fatalf("nested call = %s, %v", reply, err)
	}

	var count int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_nested_calls WHERE run_id=$1`, run.ID).
		Scan(&count); err != nil ||
		count != 1 {
		t.Fatalf("trusted nested records=%d, %v", count, err)
	}

	call := ai.ToolCall{
		ID:        uuid.NewSHA1(inv, []byte("code-parent:1")).String(),
		Name:      mockToolName,
		Arguments: json.RawMessage(`{"key":"beta"}`),
	}
	if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, inv, attempt, call); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("mismatched nested identity=%v", err)
	}

	t.Run("lost_nested_commit_ack", func(t *testing.T) {
		pool, _ := faultPool(t, f.pool, 1)
		faulty := NewService(pool, f.chat)
		faulty.SetCodeSandbox(sb)

		backendCalls := 0
		faulty.mockBackend = func(ctx context.Context, scope runScope, call ai.ToolCall) (json.RawMessage, error) {
			backendCalls++
			return dispatchMock(ctx, scope, call)
		}
		uncertain := newSession()
		uncertain.svc = faulty
		uncertain.calls = 1

		_, err := uncertain.invoke(
			t.Context(),
			codeFrame{Operation: "invoke", Name: mockToolName, Arguments: json.RawMessage(`{"key":"alpha"}`)},
		)
		if !errors.Is(err, ErrCommitUnconfirmed) || backendCalls != 0 {
			t.Fatalf("unconfirmed admission err=%v backend_calls=%d", err, backendCalls)
		}
	})

	if _, err := f.runs.Finalize(t.Context(), u, run.ID, "cancelled", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := c.exchange(t.Context(), sandbox.Stdout, frame(3, "discover")); err == nil {
		t.Fatal("revoked run admitted RPC")
	}
}

func FuzzCodeEnvelope(f *testing.F) {
	f.Add([]byte(`{"code":"return 1"}`))
	f.Add([]byte(`{"code":"a","code":"b"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		code, err := parseCode(raw)
		if err == nil && (code == "" || len(code) > 4096 || !json.Valid(raw)) {
			t.Fatal("invalid code accepted")
		}
	})
}

type codeInvocation func(context.Context, ai.InvocationRequest) (ai.InvocationResult, error)

func (fn codeInvocation) Invoke(ctx context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	return fn(ctx, request)
}

// TestCodeLive uses no model/connector credentials or paid model calls. Each case creates
// one VM, destroys it before success, and verifies the provider listing is empty.
func TestCodeLive(t *testing.T) {
	if os.Getenv("LAMBDA_E2B_CODE_SMOKE") != "1" {
		t.Skip("authorized E2B Code Mode smoke opt-in required")
	}

	f := newBoundaryFixture(t)

	provider, err := e2b.New(e2b.Options{APIKey: os.Getenv("E2B_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(provider.CloseIdleConnections)

	env := "code-live-" + uuid.NewString()

	sb, err := sandbox.NewService(
		f.pool,
		provider,
		sandbox.Config{
			TemplateID:    "rki5dems9wqfm4r03t7g",
			ConfigVersion: "e2b-restricted-v1",
			Env:           env,
			MaxLifetime:   30 * time.Second,
		},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetCodeSandbox(sb)

	cases := []struct {
		name, code, want string
		ok               bool
	}{
		{"return", "return {sum:2+2}", `"sum":4`, true},
		{
			"chain",
			`const a=tools.invoke("mock.v1.read",{key:"alpha"}); const b=tools.invoke("mock.v1.read",{key:a.value==="mock alpha"?"beta":"invalid"}); return b.value;`,
			`mock beta`,
			true,
		},
		{
			"fanout",
			`const values=await Promise.all(["alpha","beta","alpha"].map(key=>tools.invoke("mock.v1.read",{key})));return values.map(x=>x.value);`,
			`mock beta`,
			true,
		},
		{
			"discovery",
			`const d=tools.discover(); const s=tools.schema(d[0].name);return {name:s.name};`,
			mockToolName,
			true,
		},
		{"filter", `const a=tools.invoke("mock.v1.read",{key:"alpha"});return a.value;`, `mock alpha`, true},
		{"syntax", `return (`, "", false},
		{"injection", `return tools.invoke("http",{url:"http://169.254.169.254"});`, "", false},
		{"nested_budget", `for(let i=0;i<4;i++) tools.invoke("mock.v1.read",{key:"alpha"});return 1;`, "", false},
		{"result_flood", `return "x".repeat(9000);`, "", false},
		{"stdout_flood", `process.stdout.write("x".repeat(100000));return 1;`, "", false},
		{
			"forged_frame",
			`process.stdout.write('{"capability":"stolen","sequence":1,"operation":"discover"}\n'); return 1;`,
			"",
			false,
		},
		{"infinite_loop", `while(true){}`, "", false},
		{
			"descendant",
			`require("node:child_process").spawn("sleep",["60"],{detached:true,stdio:"ignore"}).unref();return "done";`,
			"done",
			true,
		},
	}
	cases = append(cases,
		struct {
			name, code, want string
			ok               bool
		}{"network", `const r=require("node:child_process").spawnSync("curl",["--noproxy","*","-ksS","--max-time","2","-o","/dev/null","-w","%{http_code}","https://1.1.1.1/"],{encoding:"utf8"});if(r.status===0||r.stdout!=="000")throw Error("egress"); return "denied";`, "denied", true},
		struct {
			name, code, want string
			ok               bool
		}{"cancel", `tools.invoke("mock.v1.read",{key:"alpha"});while(true){}`, "", false},
	)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := sb.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})

	keyHash := sha256.Sum256([]byte(os.Getenv("E2B_API_KEY")))
	canary := "code-host-" + uuid.NewString()
	t.Setenv("LAMBDA_CODE_CANARY", canary)
	canaryHash := sha256.Sum256([]byte(canary))
	hashes, _ := json.Marshal([]string{hex.EncodeToString(keyHash[:]), hex.EncodeToString(canaryHash[:])})

	cases = append(cases, struct {
		name, code, want string
		ok               bool
	}{"credential_canary", `const h=` + string(hashes) + `; const crypto=require("node:crypto");for(const v of Object.values(process.env)){if(h.includes(crypto.createHash("sha256").update(v).digest("hex")))throw Error("credential");}return "absent";`, "absent", true})

	cases = append(cases, struct {
		name, code, want string
		ok               bool
	}{"valid_capability_replay", `const source=Buffer.from(process.execArgv[1].match(/Buffer.from\("([^"]+)"/)[1],"base64").toString();const cap=JSON.parse(source.slice("const settings=".length,source.indexOf(";\n"))).capability;const frame=JSON.stringify({capability:cap,sequence:1,operation:"invoke",name:"mock.v1.read",arguments:{key:"alpha"}})+"\n";process.stdout.write(frame+frame);return 1;`, "", false})

	cases = append(cases, struct {
		name, code, want string
		ok               bool
	}{"near_limit_replay", `return Array(3500).fill(0);`, "[0,0", true})
	cases = append(cases, struct {
		name, code, want string
		ok               bool
	}{"memory", `Buffer.alloc(600*1024*1024,1);return 1;`, "", false})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, run, inv, attempt, call := recordCode(t, f, tc.code)

			limit := 20 * time.Second

			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()

			if tc.name == "cancel" {
				f.runs.mockBackend = func(ctx context.Context, scope runScope, call ai.ToolCall) (json.RawMessage, error) {
					cancel()
					return dispatchMock(ctx, scope, call)
				}
				defer func() { f.runs.mockBackend = dispatchMock }()
			}

			start := time.Now()

			result, err := f.runs.DispatchTool(ctx, u, run.ID, inv, attempt, call)

			if tc.name == "valid_capability_replay" {
				var completed int
				if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_tool_executions WHERE run_id=$1 AND tool_name=$2 AND state='completed'`, run.ID, mockToolName).
					Scan(&completed); err != nil ||
					completed != 1 {
					t.Fatalf("valid first frame completed=%d err=%v", completed, err)
				}
			}

			if tc.name == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation cause=%v", err)
			}

			if tc.ok {
				if err != nil || !bytes.Contains(result.Value, []byte(tc.want)) {
					t.Fatalf("result=%s error=%v", result.Value, err)
				}

				replay, replayErr := f.runs.DispatchTool(ctx, u, run.ID, inv, attempt, call)
				if replayErr != nil || !sameJSON(result.Value, replay.Value) ||
					result.ExecutionID != replay.ExecutionID {
					t.Fatal("completed Code Mode replay mismatch")
				}
			} else if err == nil {
				t.Fatal("hostile execution succeeded")
			}

			cleanupCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
			defer stop()

			if err := sb.ReleaseRun(cleanupCtx, run.ID); err != nil {
				t.Fatal(err)
			}

			left, err := provider.List(cleanupCtx, map[string]string{sandbox.TagEnv: env})
			if err != nil || len(left) != 0 {
				t.Fatalf("remaining=%d error=%v", len(left), err)
			}

			t.Logf(
				"evidence: case=%s success=%t ms=%d bytes=%d remaining=0 runtime=%s bootstrap=%s",
				tc.name,
				tc.ok,
				time.Since(start).Milliseconds(),
				len(result.Value),
				codeRuntime,
				codeBootstrapDigest(),
			)
		})
	}

	t.Run("whole_loop", func(t *testing.T) {
		u, old, _, _, _ := f.start(t, "loop-old-"+uuid.NewString())
		key := "code-loop-" + uuid.NewString()
		request := []byte(`{"task":"read"}`)

		run, _, err := f.runs.Start(t.Context(), u, old.ChatID, key, "mock-v1", request)
		if err != nil {
			t.Fatal(err)
		}

		calls := 0
		model := codeInvocation(func(_ context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
			calls++
			result := ai.InvocationResult{
				InvocationID: req.InvocationID,
				AttemptID:    req.AttemptID,
				Usage:        ai.Usage{Certainty: ai.UsageFinal},
			}

			if calls == 1 {
				args, _ := json.Marshal(
					map[string]string{"code": `return tools.invoke("mock.v1.read",{key:"alpha"}).value;`},
				)
				result.Stop = ai.StopToolCalls
				result.ToolCalls = []ai.ToolCall{{ID: "loop-parent", Name: "codemode", Arguments: args}}
			} else {
				last := req.Messages[len(req.Messages)-1]
				if last.ToolResult == nil || last.ToolResult.CallID != "loop-parent" ||
					!bytes.Contains(last.ToolResult.Value, []byte("mock alpha")) {
					t.Fatal("loop result pairing failed")
				}

				result.Stop = ai.StopFinal
				result.Content = []ai.ContentBlock{{Text: "done"}}
			}

			return result, nil
		})

		result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, model)
		if err != nil || result.Status != "succeeded" || calls != 2 {
			t.Fatalf("whole loop status=%s calls=%d err=%v", result.Status, calls, err)
		}

		left, err := provider.List(t.Context(), map[string]string{sandbox.TagEnv: env})
		if err != nil || len(left) != 0 {
			t.Fatal("loop left a VM")
		}

		t.Log("evidence: whole_loop two_scripted_model_calls=true publication=succeeded remaining=0")
	})
}
