package e2b

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b/internal/envd/process"
)

func (h *harness) create(t *testing.T) sandbox.Instance {
	t.Helper()

	inst, err := h.adapter.Create(t.Context(), sandbox.CreateSpec{
		TemplateID: "tmpl_pinned", CPUCount: 2, MemoryMB: 512, Timeout: 120 * time.Second,
		Tags:           map[string]string{"lambda_run_id": "run-1", "lambda_user_id": "user-1", "lambda_env": "test"},
		IdempotencyKey: "0a1b2c3d-0000-4000-8000-000000000001",
	})
	if err != nil {
		t.Fatal(err)
	}

	return inst
}

func spec(command string) sandbox.ExecSpec {
	return sandbox.ExecSpec{
		Tag:            "tag-" + strings.ReplaceAll(command, " ", "-"),
		Command:        command,
		Timeout:        5 * time.Second,
		MaxOutputBytes: 1024,
	}
}

// blockUntilKilled models a long-running process: it ends only when signalled or abandoned.
func blockUntilKilled(
	ctx context.Context,
	_ *process.StartRequest,
	_ func(*process.ProcessEvent) error,
	killed <-chan struct{},
) error {
	select {
	case <-killed:
	case <-ctx.Done():
	}

	return nil
}

func TestCreateSendsRestrictedProfile(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	if inst.ID != "sbx_test1" || inst.TemplateID != "tmpl_pinned" {
		t.Fatalf("instance = %+v", inst)
	}

	var req recorded

	for _, r := range h.control.all() {
		if r.Method == http.MethodPost {
			req = r
		}
	}

	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatal(err)
	}

	network := body["network"].(map[string]any)
	if network["allowPublicTraffic"] != false || network["exposeLocalhostPorts"] != false ||
		!slices.Equal(toStrings(network["denyOut"]), []string{"0.0.0.0/0"}) || network["allowOut"] != nil {
		t.Fatalf("network = %v, want deny-all with no public traffic and no allowOut", network)
	}

	if body["autoPause"] != false || body["autoResume"].(map[string]any)["enabled"] != false {
		t.Fatalf("pause/resume must be off: %v", body)
	}

	for _, forbidden := range []string{"envVars", "volumeMounts", "mcp", "iam", "allow_internet_access"} {
		if _, ok := body[forbidden]; ok {
			t.Fatalf("create request must not set %q", forbidden)
		}
	}

	// Size comes from the pinned template and is verified on the response, never requested.
	if body["templateID"] != "tmpl_pinned" || body["timeout"] != float64(120) || body["cpuCount"] != nil ||
		body["memoryMB"] != nil {
		t.Fatalf("body = %v", body)
	}

	if body["metadata"].(map[string]any)["lambda_run_id"] != "run-1" {
		t.Fatalf("metadata = %v", body["metadata"])
	}

	if req.Header.Get("Idempotency-Key") != "0a1b2c3d-0000-4000-8000-000000000001" {
		t.Fatalf("idempotency key = %q", req.Header.Get("Idempotency-Key"))
	}
}

func toStrings(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}

	return out
}

func TestCreateFailureClassification(t *testing.T) {
	for _, tt := range []struct {
		status   int
		class    string
		definite bool
	}{
		{http.StatusBadRequest, "rejected", true},
		{http.StatusUnauthorized, "unauthorized", true},
		{http.StatusTooManyRequests, "rate_limited", true},
		{http.StatusConflict, "conflict", false},
		{http.StatusInternalServerError, "unavailable", false},
	} {
		h := newHarness(t)
		h.control.handler = func(w http.ResponseWriter, _ *http.Request, _ []byte) bool {
			http.Error(w, "vendor says "+canaryEnvd+" "+canaryAPI, tt.status)

			return true
		}

		_, err := h.adapter.Create(t.Context(), sandbox.CreateSpec{TemplateID: "tmpl_pinned", Timeout: time.Minute})

		var pe *sandbox.ProviderError
		if !errors.As(err, &pe) || pe.Class != tt.class || pe.Definite != tt.definite || pe.Status != tt.status {
			t.Fatalf("status %d: error = %#v", tt.status, err)
		}

		if strings.Contains(err.Error(), canaryEnvd) || strings.Contains(err.Error(), canaryAPI) {
			t.Fatalf("error leaked a secret: %v", err)
		}
	}
}

func TestCreateRejectsWrongTemplateAndDestroysIt(t *testing.T) {
	h := newHarness(t)
	h.control.handler = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != http.MethodPost {
			return false
		}

		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).
			Encode(map[string]any{"sandboxID": "sbx_bad", "templateID": "other", "envdAccessToken": canaryEnvd})

		return true
	}

	_, err := h.adapter.Create(t.Context(), sandbox.CreateSpec{TemplateID: "tmpl_pinned", Timeout: time.Minute})
	if err == nil {
		t.Fatal("a sandbox from another template must be refused")
	}

	deadline := time.Now().Add(2 * time.Second)

	for {
		var deleted bool

		for _, r := range h.control.all() {
			deleted = deleted || r.Method == http.MethodDelete && r.Path == "/sandboxes/sbx_bad"
		}

		if deleted {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("refused sandbox was not destroyed")
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestCreateRefusesUnconfirmedProfileAndDoesNotSendSize(t *testing.T) {
	h := newHarness(t)
	h.control.handler = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost {
			var req map[string]any
			if json.Unmarshal(body, &req) != nil || req["cpuCount"] != nil || req["memoryMB"] != nil {
				t.Errorf("create must not send per-sandbox sizing: %s", body)
			}

			return false
		}

		if r.Method == http.MethodGet && r.URL.Path == "/sandboxes/sbx_test1" {
			detail := restrictedDetail("sbx_test1")
			detail["network"].(map[string]any)["allowPublicTraffic"] = true
			_ = json.NewEncoder(w).Encode(detail)

			return true
		}

		return false
	}

	_, err := h.adapter.Create(t.Context(), sandbox.CreateSpec{
		TemplateID: "tmpl_pinned", CPUCount: 2, MemoryMB: 512, Timeout: time.Minute,
	})

	var pe *sandbox.ProviderError
	if !errors.As(err, &pe) || pe.Class != "profile_mismatch" {
		t.Fatalf("err = %v, want profile_mismatch", err)
	}

	var deleted bool
	for _, r := range h.control.all() {
		deleted = deleted || r.Method == http.MethodDelete && r.Path == "/sandboxes/sbx_test1"
	}

	if !deleted {
		t.Fatal("sandbox with an unconfirmed profile was not destroyed")
	}
}

func TestExecCompletesWithOutputAndAuthHeaders(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	h.envd.script = func(_ context.Context, req *process.StartRequest, send func(*process.ProcessEvent) error, _ <-chan struct{}) error {
		if req.GetProcess().GetCmd() != "/bin/bash" || req.GetProcess().GetArgs()[2] != "echo hi" ||
			len(req.GetProcess().GetEnvs()) != 0 {
			t.Errorf("start request = %v", req)
		}

		for _, e := range []*process.ProcessEvent{stdout([]byte("hi\n")), stderr([]byte("warn")), end(3)} {
			if err := send(e); err != nil {
				return err
			}
		}

		return nil
	}

	var streamed bytes.Buffer

	s := spec("echo hi")
	s.OnOutput = func(_ sandbox.OutputStream, b []byte) { streamed.Write(b) }

	res, err := h.adapter.Exec(t.Context(), inst.ID, s)
	if err != nil {
		t.Fatal(err)
	}

	if res.Outcome != sandbox.OutcomeCompleted || res.ExitCode != 3 || string(res.Stdout) != "hi\n" ||
		string(res.Stderr) != "warn" || streamed.String() != "hi\nwarn" {
		t.Fatalf("result = %+v streamed %q", res, streamed.String())
	}

	if got := h.envd.headers[0]; got.Get("X-Access-Token") != canaryEnvd || got.Get("E2b-Sandbox-Id") != "sbx_test1" ||
		got.Get("E2b-Sandbox-Port") != "49983" || got.Get("X-API-Key") != "" {
		t.Fatalf("envd headers = %v: the access token must be sent and the API key must not", got)
	}
}

func TestExecTimeoutKillsProcess(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)
	h.envd.script = blockUntilKilled

	s := spec("sleep 1000")
	s.Timeout = 150 * time.Millisecond

	res, err := h.adapter.Exec(t.Context(), inst.ID, s)
	if err != nil {
		t.Fatal(err)
	}

	if res.Outcome != sandbox.OutcomeTimeout || res.KillFailed {
		t.Fatalf("result = %+v", res)
	}

	if !slices.Contains(h.envd.signalList(), s.Tag+":SIGNAL_SIGKILL") {
		t.Fatalf("a timeout must SIGKILL the process by tag; signals = %v", h.envd.signalList())
	}
}

func TestExecOutputCapStopsAndKillsWithoutSilentTruncation(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	h.envd.script = func(ctx context.Context, _ *process.StartRequest, send func(*process.ProcessEvent) error, killed <-chan struct{}) error {
		for range 100 {
			if err := send(stdout(bytes.Repeat([]byte("x"), 100))); err != nil {
				return err
			}
		}

		return blockUntilKilled(ctx, nil, nil, killed)
	}

	s := spec("yes")
	s.MaxOutputBytes = 250

	res, err := h.adapter.Exec(t.Context(), inst.ID, s)
	if err != nil {
		t.Fatal(err)
	}

	if res.Outcome != sandbox.OutcomeTooLarge || len(res.Stdout)+len(res.Stderr) != 250 {
		t.Fatalf(
			"outcome %s with %d bytes kept, want too_large with exactly the 250-byte cap",
			res.Outcome,
			len(res.Stdout),
		)
	}

	if !slices.Contains(h.envd.signalList(), s.Tag+":SIGNAL_SIGKILL") {
		t.Fatalf("the cap must kill the process; signals = %v", h.envd.signalList())
	}
}

func TestExecOutputExactlyAtCapIsComplete(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	h.envd.script = func(_ context.Context, _ *process.StartRequest, send func(*process.ProcessEvent) error, _ <-chan struct{}) error {
		if err := send(stdout(bytes.Repeat([]byte("x"), 250))); err != nil {
			return err
		}

		return send(end(0))
	}

	s := spec("exact")
	s.MaxOutputBytes = 250

	res, err := h.adapter.Exec(t.Context(), inst.ID, s)
	if err != nil || res.Outcome != sandbox.OutcomeCompleted || len(res.Stdout) != 250 {
		t.Fatalf("result = %+v, err = %v: output equal to the cap is not truncated", res, err)
	}
}

func TestExecOversizedFrameIsTooLarge(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	h.envd.script = func(ctx context.Context, _ *process.StartRequest, send func(*process.ProcessEvent) error, killed <-chan struct{}) error {
		_ = send(stdout(bytes.Repeat([]byte("x"), 100<<10))) // larger than the 64 KiB frame limit

		return blockUntilKilled(ctx, nil, nil, killed)
	}

	s := spec("big-frame")
	s.MaxOutputBytes = 1 << 20

	res, err := h.adapter.Exec(t.Context(), inst.ID, s)
	if err != nil || res.Outcome != sandbox.OutcomeTooLarge {
		t.Fatalf("result = %+v, err = %v", res, err)
	}

	if !slices.Contains(h.envd.signalList(), s.Tag+":SIGNAL_SIGKILL") {
		t.Fatalf("signals = %v", h.envd.signalList())
	}
}

func TestExecCancellationSignalsProcess(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	started := make(chan struct{})
	h.envd.script = func(ctx context.Context, _ *process.StartRequest, send func(*process.ProcessEvent) error, killed <-chan struct{}) error {
		_ = send(stdout([]byte("started")))

		close(started)

		return blockUntilKilled(ctx, nil, nil, killed)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() { <-started; cancel() }()

	res, err := h.adapter.Exec(ctx, inst.ID, spec("sleep 1000"))
	if err != nil {
		t.Fatal(err)
	}

	if res.Outcome != sandbox.OutcomeCancelled || res.KillFailed {
		t.Fatalf("result = %+v", res)
	}

	if !slices.Contains(h.envd.signalList(), spec("sleep 1000").Tag+":SIGNAL_SIGKILL") {
		t.Fatalf("cancellation must signal the process, not only close the stream; signals = %v", h.envd.signalList())
	}
}

func TestExecWithoutExitEventIsAnError(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)
	h.envd.script = func(context.Context, *process.StartRequest, func(*process.ProcessEvent) error, <-chan struct{}) error {
		return nil // stream ends with no end event
	}

	_, err := h.adapter.Exec(t.Context(), inst.ID, spec("lost"))
	if err == nil {
		t.Fatal("a stream that ends without an exit event must not look like success")
	}
}

func TestDestroyOutcomesAndTokenDiscard(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	if err := h.adapter.Destroy(t.Context(), inst.ID); err != nil {
		t.Fatalf("destroy of a live sandbox: %v", err)
	}

	if err := h.adapter.Destroy(t.Context(), inst.ID); err != nil {
		t.Fatalf("destroy of a missing sandbox (404) is success: %v", err)
	}

	if _, err := h.adapter.Exec(
		t.Context(),
		inst.ID,
		spec("after"),
	); err == nil ||
		!strings.Contains(err.Error(), "no_credential") {
		t.Fatalf("exec after destroy must fail without a token; err = %v", err)
	}

	h.control.handler = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method == http.MethodDelete {
			http.Error(w, canaryEnvd, http.StatusInternalServerError)

			return true
		}

		return false
	}

	err := h.adapter.Destroy(t.Context(), "sbx_other")
	if err == nil {
		t.Fatal("a failed destroy must be reported")
	}

	if strings.Contains(err.Error(), canaryEnvd) {
		t.Fatalf("destroy error leaked the response body: %v", err)
	}
}

func TestInspectReportsRestrictedProfile(t *testing.T) {
	for _, tt := range []struct {
		name       string
		detail     map[string]any
		restricted bool
		reported   bool
	}{
		{"restricted", map[string]any{
			"network":   map[string]any{"allowPublicTraffic": false, "exposeLocalhostPorts": false, "denyOut": []string{"0.0.0.0/0"}},
			"lifecycle": map[string]any{"onTimeout": "kill", "autoResume": false},
		}, true, true},
		{"public traffic", map[string]any{
			"network":   map[string]any{"allowPublicTraffic": true, "exposeLocalhostPorts": false, "denyOut": []string{"0.0.0.0/0"}},
			"lifecycle": map[string]any{"onTimeout": "kill", "autoResume": false},
		}, false, true},
		{"pause on timeout", map[string]any{
			"network":   map[string]any{"allowPublicTraffic": false, "exposeLocalhostPorts": false, "denyOut": []string{"0.0.0.0/0"}},
			"lifecycle": map[string]any{"onTimeout": "pause", "autoResume": false},
		}, false, true},
		{"not reported", map[string]any{}, false, false},
	} {
		h := newHarness(t)
		h.control.handler = func(w http.ResponseWriter, _ *http.Request, _ []byte) bool {
			d := map[string]any{
				"sandboxID": "sbx_test1",
				"state":     "running",
				"endAt":     "2026-12-09T12:00:00Z",
				"metadata":  map[string]string{"lambda_run_id": "run-1"},
			}
			maps.Copy(d, tt.detail)

			_ = json.NewEncoder(w).Encode(d)

			return true
		}

		info, err := h.adapter.Inspect(t.Context(), "sbx_test1")
		if err != nil || !info.Running || info.Restricted != tt.restricted || info.ProfileReported != tt.reported ||
			info.Tags["lambda_run_id"] != "run-1" {
			t.Fatalf("%s: info = %+v, err = %v", tt.name, info, err)
		}
	}
}

func TestListFiltersByMetadataAndPages(t *testing.T) {
	h := newHarness(t)
	h.control.pages = map[string]string{"": "p2", "p2": ""}

	infos, err := h.adapter.List(t.Context(), map[string]string{"lambda_run_id": "run 1", "lambda_env": "test"})
	if err != nil || len(infos) != 2 {
		t.Fatalf("infos = %+v, err = %v", infos, err)
	}

	last := h.control.all()[0]
	if !strings.Contains(last.Query, "metadata=lambda_env%3Dtest%26lambda_run_id%3Drun%2B1") {
		t.Fatalf("metadata filter is not URL encoded per key and value: %s", last.Query)
	}
}

func TestSecretsNeverAppearInErrors(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	h.control.handler = func(w http.ResponseWriter, _ *http.Request, _ []byte) bool {
		http.Error(w, canaryAPI+canaryEnvd, http.StatusBadGateway)

		return true
	}

	h.envd.script = func(context.Context, *process.StartRequest, func(*process.ProcessEvent) error, <-chan struct{}) error {
		return errors.New("server says " + canaryEnvd + canaryAPI)
	}

	_, execErr := h.adapter.Exec(t.Context(), inst.ID, spec("fail"))
	_, createErr := h.adapter.Create(t.Context(), sandbox.CreateSpec{TemplateID: "t", Timeout: time.Minute})
	_, inspectErr := h.adapter.Inspect(t.Context(), inst.ID)
	_, listErr := h.adapter.List(t.Context(), nil)
	destroyErr := h.adapter.Destroy(t.Context(), inst.ID)

	for _, err := range []error{execErr, createErr, inspectErr, listErr, destroyErr} {
		if err == nil {
			t.Fatal("expected a failure")
		}

		for _, secret := range []string{canaryAPI, canaryEnvd, "CANARY"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked %q: %v", secret, err)
			}
		}
	}
}

func TestEnvdTokenNeverReturnedToCallers(t *testing.T) {
	h := newHarness(t)
	inst := h.create(t)

	if b, _ := json.Marshal(inst); strings.Contains(string(b), "CANARY") {
		t.Fatalf("instance leaked a secret: %s", b)
	}

	info, err := h.adapter.Inspect(t.Context(), inst.ID)
	if err == nil {
		if b, _ := json.Marshal(info); strings.Contains(string(b), "CANARY") {
			t.Fatalf("info leaked a secret: %s", b)
		}
	}
}
