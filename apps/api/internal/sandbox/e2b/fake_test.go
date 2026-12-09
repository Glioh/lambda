package e2b

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b/internal/envd/process"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b/internal/envd/process/processconnect"
)

const (
	canaryAPI  = "e2b_test_api_key_CANARY"
	canaryEnvd = "envd_test_token_CANARY"
)

// fakeEnvd is an envd built from the generated Connect handlers. script drives Start.
type fakeEnvd struct {
	processconnect.UnimplementedProcessHandler

	script func(ctx context.Context, req *process.StartRequest, send func(*process.ProcessEvent) error, killed <-chan struct{}) error

	mu      sync.Mutex
	signals []string // "<tag>:<signal>"
	headers []http.Header
	killed  map[string]chan struct{}
}

func (f *fakeEnvd) killChan(tag string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.killed == nil {
		f.killed = make(map[string]chan struct{})
	}

	if f.killed[tag] == nil {
		f.killed[tag] = make(chan struct{})
	}

	return f.killed[tag]
}

func (f *fakeEnvd) Start(
	ctx context.Context,
	req *connect.Request[process.StartRequest],
	stream *connect.ServerStream[process.StartResponse],
) error {
	f.mu.Lock()
	f.headers = append(f.headers, req.Header().Clone())
	f.mu.Unlock()

	send := func(e *process.ProcessEvent) error { return stream.Send(&process.StartResponse{Event: e}) }

	return f.script(ctx, req.Msg, send, f.killChan(req.Msg.GetTag()))
}

func (f *fakeEnvd) SendSignal(
	_ context.Context,
	req *connect.Request[process.SendSignalRequest],
) (*connect.Response[process.SendSignalResponse], error) {
	tag := req.Msg.GetProcess().GetTag()

	f.mu.Lock()
	f.signals = append(f.signals, tag+":"+req.Msg.GetSignal().String())
	f.headers = append(f.headers, req.Header().Clone())
	f.mu.Unlock()

	if req.Msg.GetSignal() == process.Signal_SIGNAL_SIGKILL {
		ch := f.killChan(tag)
		select {
		case <-ch:
		default:
			close(ch)
		}
	}

	return connect.NewResponse(&process.SendSignalResponse{}), nil
}

func (f *fakeEnvd) signalList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.signals...)
}

func stdout(b []byte) *process.ProcessEvent {
	return &process.ProcessEvent{Event: &process.ProcessEvent_Data{
		Data: &process.ProcessEvent_DataEvent{Output: &process.ProcessEvent_DataEvent_Stdout{Stdout: b}},
	}}
}

func stderr(b []byte) *process.ProcessEvent {
	return &process.ProcessEvent{Event: &process.ProcessEvent_Data{
		Data: &process.ProcessEvent_DataEvent{Output: &process.ProcessEvent_DataEvent_Stderr{Stderr: b}},
	}}
}

func end(code int32) *process.ProcessEvent {
	return &process.ProcessEvent{Event: &process.ProcessEvent_End{
		End: &process.ProcessEvent_EndEvent{ExitCode: code, Exited: true, Status: "exit status"},
	}}
}

// fakeControl is the E2B REST control plane.
type fakeControl struct {
	mu       sync.Mutex
	requests []recorded
	handler  func(w http.ResponseWriter, r *http.Request, body []byte) bool
	live     map[string]bool
	envdBase string
	pages    map[string]string
}

type recorded struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

func (c *fakeControl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	c.mu.Lock()
	c.requests = append(c.requests, recorded{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})
	handler := c.handler
	c.mu.Unlock()

	if r.Header.Get("X-API-Key") != canaryAPI {
		http.Error(w, "bad key", http.StatusUnauthorized)

		return
	}

	if handler != nil && handler(w, r, body) {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes":
		var req map[string]any

		_ = json.Unmarshal(body, &req)

		if c.live == nil {
			c.live = make(map[string]bool)
		}

		c.live["sbx_test1"] = true

		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sandboxID": "sbx_test1", "templateID": req["templateID"], "envdAccessToken": canaryEnvd,
			"envdVersion": "0.12.1", "cpuCount": 2, "memoryMB": 512,
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sandboxes/"):
		id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
		if !c.live[id] {
			http.Error(w, "missing", http.StatusNotFound)

			return
		}

		_ = json.NewEncoder(w).Encode(restrictedDetail(id))
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sandboxes/"):
		id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
		if !c.live[id] {
			http.Error(w, "missing", http.StatusNotFound)

			return
		}

		delete(c.live, id)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes":
		next := r.URL.Query().Get("nextToken")
		if token, ok := c.pages[next]; ok {
			w.Header().Set("X-Next-Token", token)
		}

		_ = json.NewEncoder(w).Encode([]map[string]any{{"sandboxID": "sbx_list" + next, "state": "running"}})
	default:
		http.NotFound(w, r)
	}
}

// restrictedDetail is the GET /sandboxes/{id} body E2B returned live on 2026-12-09 for the
// accepted profile.
func restrictedDetail(id string) map[string]any {
	return map[string]any{
		"sandboxID": id, "templateID": "tmpl_pinned", "state": "running", "cpuCount": 2, "memoryMB": 512,
		"network": map[string]any{
			"allowPublicTraffic": false, "exposeLocalhostPorts": false, "denyOut": []string{"0.0.0.0/0"},
		},
		"lifecycle": map[string]any{"autoResume": false, "onTimeout": "kill"},
	}
}

func (c *fakeControl) all() []recorded {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]recorded(nil), c.requests...)
}

// harness wires an Adapter to a fake control plane and a fake envd.
type harness struct {
	control *fakeControl
	envd    *fakeEnvd
	adapter *Adapter
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	envd := &fakeEnvd{}

	mux := http.NewServeMux()
	mux.Handle(processconnect.NewProcessHandler(envd))
	envdServer := httptest.NewServer(mux)
	t.Cleanup(envdServer.Close)

	control := &fakeControl{envdBase: envdServer.URL}
	controlServer := httptest.NewServer(control)
	t.Cleanup(controlServer.Close)

	client := func() *http.Client { return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}} }

	adapter, err := New(Options{
		APIKey: canaryAPI, APIBaseURL: controlServer.URL, HTTPClient: client(), EnvdHTTPClient: client(),
		EnvdURL:       func(string, string) string { return envdServer.URL },
		MaxFrameBytes: 64 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	return &harness{control: control, envd: envd, adapter: adapter}
}
