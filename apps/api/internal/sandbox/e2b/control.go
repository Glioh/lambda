// Package e2b adapts the E2B sandbox service to sandbox.Provider. The control plane
// (create, inspect, list, destroy) is a small hand-written REST client pinned to
// e2b-dev/E2B spec/openapi.yml at 2a6afdcb96a522c57da8598f0e564f348af7cf79. The data plane
// (run and signal processes) is a Connect client generated from the envd protos pinned at
// e2b-dev/infra df1dc61a34ef99a4f65f4e3dbb319dba0860388b (see proto/ and npm run generate:e2b).
//
// Only this package knows E2B. The API key comes from trusted configuration; the per-sandbox
// envd access token is held in memory, never logged, persisted, returned or put in an error.
package e2b

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

// Pinned upstream commits this adapter was written and recorded against.
const (
	OpenAPICommit = "2a6afdcb96a522c57da8598f0e564f348af7cf79"
	EnvdCommit    = "df1dc61a34ef99a4f65f4e3dbb319dba0860388b"
)

const (
	defaultAPIBase   = "https://api.e2b.app"
	envdPort         = "49983"
	maxResponseBytes = 1 << 20
	maxListPages     = 20
)

var sandboxIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Options configures an Adapter. APIKey is the only required field.
type Options struct {
	// APIKey is the E2B account key. It never leaves this package.
	APIKey string
	// APIBaseURL defaults to https://api.e2b.app.
	APIBaseURL string
	// EnvdURL maps a sandbox to its envd base URL. The default is https://49983-<id>.<domain>.
	// Tests replace it to reach a fake envd.
	EnvdURL func(sandboxID, domain string) string
	// HTTPClient is used for the control plane; defaults to a client with a 30 s timeout.
	HTTPClient *http.Client
	// EnvdHTTPClient is used for envd streams and must not set an overall Timeout.
	EnvdHTTPClient *http.Client
	// MaxFrameBytes bounds one envd message (default 1 MiB).
	MaxFrameBytes int
}

// Adapter implements sandbox.Provider for E2B.
type Adapter struct {
	apiKey  string
	apiBase string
	envdURL func(sandboxID, domain string) string
	api     *http.Client
	envd    *http.Client
	maxMsg  int

	mu      sync.Mutex
	targets map[string]envdTarget
}

type envdTarget struct {
	token  string
	domain string
}

// New builds an Adapter. It returns an error when no API key is given.
func New(o Options) (*Adapter, error) {
	if o.APIKey == "" {
		return nil, fmt.Errorf("e2b adapter requires an API key")
	}

	a := &Adapter{
		apiKey: o.APIKey, apiBase: strings.TrimRight(o.APIBaseURL, "/"), envdURL: o.EnvdURL, api: o.HTTPClient,
		envd: o.EnvdHTTPClient, maxMsg: o.MaxFrameBytes, targets: make(map[string]envdTarget),
	}
	if a.apiBase == "" {
		a.apiBase = defaultAPIBase
	}

	if a.envdURL == nil {
		a.envdURL = func(id, domain string) string {
			if domain == "" {
				domain = "e2b.app"
			}

			return "https://" + envdPort + "-" + id + "." + domain
		}
	}

	if a.api == nil {
		a.api = &http.Client{Timeout: 30 * time.Second}
	}

	if a.envd == nil {
		a.envd = &http.Client{}
	}

	if a.maxMsg == 0 {
		a.maxMsg = 1 << 20
	}

	// Never follow a redirect: it could carry the API key or access token to another host.
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a.api = withoutRedirects(a.api, noRedirect)
	a.envd = withoutRedirects(a.envd, noRedirect)

	return a, nil
}

func withoutRedirects(c *http.Client, f func(*http.Request, []*http.Request) error) *http.Client {
	cp := *c
	cp.CheckRedirect = f

	return &cp
}

// CloseIdleConnections releases pooled control-plane and envd connections, e.g. at shutdown.
func (a *Adapter) CloseIdleConnections() {
	a.api.CloseIdleConnections()
	a.envd.CloseIdleConnections()
}

// Name implements sandbox.Provider.
func (*Adapter) Name() string { return "e2b" }

type networkConfig struct {
	AllowPublicTraffic   *bool    `json:"allowPublicTraffic,omitempty"`
	ExposeLocalhostPorts *bool    `json:"exposeLocalhostPorts,omitempty"`
	AllowOut             []string `json:"allowOut,omitempty"`
	DenyOut              []string `json:"denyOut,omitempty"`
}

type autoResume struct {
	Enabled bool `json:"enabled"`
}

type createRequest struct {
	TemplateID string            `json:"templateID"`
	Timeout    int               `json:"timeout"`
	AutoPause  bool              `json:"autoPause"`
	AutoResume autoResume        `json:"autoResume"`
	Network    networkConfig     `json:"network"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

type createResponse struct {
	SandboxID   string  `json:"sandboxID"`
	TemplateID  string  `json:"templateID"`
	Token       string  `json:"envdAccessToken"`
	Domain      *string `json:"domain"`
	CPUCount    int     `json:"cpuCount"`
	MemoryMB    int     `json:"memoryMB"`
	EnvdVersion string  `json:"envdVersion"`
}

// Create implements sandbox.Provider with the accepted restricted profile (ADR 0015): deny-all
// egress, no public inbound traffic, kill on timeout, no pause or auto-resume, no environment
// variables.
func (a *Adapter) Create(ctx context.Context, spec sandbox.CreateSpec) (sandbox.Instance, error) {
	timeout := int(spec.Timeout / time.Second)
	if spec.TemplateID == "" || timeout < 1 {
		return sandbox.Instance{}, &sandbox.ProviderError{Op: "create", Class: "invalid_request", Definite: true}
	}

	body := createRequest{
		TemplateID: spec.TemplateID, Timeout: timeout,
		Network: networkConfig{
			AllowPublicTraffic: new(false), ExposeLocalhostPorts: new(false), DenyOut: []string{"0.0.0.0/0"},
		},
		Metadata: spec.Tags,
	}

	header := http.Header{}
	if spec.IdempotencyKey != "" {
		header.Set("Idempotency-Key", strings.ToLower(spec.IdempotencyKey))
	}

	var out createResponse
	if err := a.do(
		ctx,
		"create",
		http.MethodPost,
		"/v2/sandboxes",
		nil,
		header,
		body,
		http.StatusCreated,
		&out,
	); err != nil {
		return sandbox.Instance{}, createError(err)
	}

	if !sandboxIDPattern.MatchString(out.SandboxID) {
		return sandbox.Instance{}, &sandbox.ProviderError{Op: "create", Class: "protocol"}
	}

	// Resources come from the pinned template (E2B rejects per-sandbox sizing on this plan), so the
	// requested size is verified rather than sent.
	if out.Token == "" || out.TemplateID != spec.TemplateID ||
		spec.CPUCount != 0 && out.CPUCount != spec.CPUCount || spec.MemoryMB != 0 && out.MemoryMB != spec.MemoryMB {
		// The sandbox exists but is unusable or not the pinned template: never keep it.
		a.discard(ctx, out.SandboxID)

		return sandbox.Instance{}, &sandbox.ProviderError{Op: "create", Class: "profile_mismatch"}
	}

	// Fail closed unless E2B itself reports the accepted restricted profile for this sandbox.
	if info, err := a.Inspect(ctx, out.SandboxID); err != nil || !info.ProfileReported || !info.Restricted {
		a.discard(ctx, out.SandboxID)

		return sandbox.Instance{}, &sandbox.ProviderError{Op: "create", Class: "profile_mismatch"}
	}

	domain := ""
	if out.Domain != nil {
		domain = *out.Domain
	}

	a.mu.Lock()
	a.targets[out.SandboxID] = envdTarget{token: out.Token, domain: domain}
	a.mu.Unlock()

	return sandbox.Instance{
		ID: out.SandboxID, TemplateID: out.TemplateID, CPUCount: out.CPUCount, MemoryMB: out.MemoryMB,
		ExpiresAt: time.Now().Add(spec.Timeout),
	}, nil
}

// createError marks only explicit client refusals as definite: a 5xx or 409/422 idempotency
// outcome may have created a sandbox.
func createError(err error) error {
	if pe, ok := errors.AsType[*sandbox.ProviderError](err); ok {
		switch pe.Status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusTooManyRequests:
			pe.Definite = true
		}
	}

	return err
}

// discard best-effort destroys a sandbox that must not be used, bounded and detached.
func (a *Adapter) discard(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	_ = a.Destroy(ctx, id)
}

type detailResponse struct {
	SandboxID  string            `json:"sandboxID"`
	TemplateID string            `json:"templateID"`
	State      string            `json:"state"`
	EndAt      time.Time         `json:"endAt"`
	CPUCount   int               `json:"cpuCount"`
	MemoryMB   int               `json:"memoryMB"`
	Metadata   map[string]string `json:"metadata"`
	Network    *networkConfig    `json:"network"`
	Lifecycle  *struct {
		AutoResume bool   `json:"autoResume"`
		OnTimeout  string `json:"onTimeout"`
	} `json:"lifecycle"`
}

func (d detailResponse) info() sandbox.Info {
	info := sandbox.Info{
		ID: d.SandboxID, TemplateID: d.TemplateID, Running: d.State == "running", Tags: d.Metadata,
		ExpiresAt: d.EndAt, CPUCount: d.CPUCount, MemoryMB: d.MemoryMB,
	}

	if d.Network != nil && d.Lifecycle != nil {
		n := d.Network
		info.ProfileReported = true
		info.Restricted = n.AllowPublicTraffic != nil && !*n.AllowPublicTraffic &&
			n.ExposeLocalhostPorts != nil && !*n.ExposeLocalhostPorts &&
			len(n.AllowOut) == 0 && contains(n.DenyOut, "0.0.0.0/0") &&
			d.Lifecycle.OnTimeout == "kill" && !d.Lifecycle.AutoResume
	}

	return info
}

func contains(list []string, v string) bool {
	return slices.Contains(list, v)
}

// Inspect implements sandbox.Provider.
func (a *Adapter) Inspect(ctx context.Context, id string) (sandbox.Info, error) {
	if !sandboxIDPattern.MatchString(id) {
		return sandbox.Info{}, &sandbox.ProviderError{Op: "inspect", Class: "invalid_request"}
	}

	var out detailResponse
	if err := a.do(ctx, "inspect", http.MethodGet, "/sandboxes/"+id, nil, nil, nil, http.StatusOK, &out); err != nil {
		return sandbox.Info{}, err
	}

	return out.info(), nil
}

// Destroy implements sandbox.Provider. 204 and 404 both mean the sandbox is gone. The envd
// token is forgotten whatever the outcome.
func (a *Adapter) Destroy(ctx context.Context, id string) error {
	a.mu.Lock()
	delete(a.targets, id)
	a.mu.Unlock()

	if !sandboxIDPattern.MatchString(id) {
		return &sandbox.ProviderError{Op: "destroy", Class: "invalid_request"}
	}

	err := a.do(ctx, "destroy", http.MethodDelete, "/sandboxes/"+id, nil, nil, nil, http.StatusNoContent, nil)

	if pe, ok := errors.AsType[*sandbox.ProviderError](err); ok && pe.Status == http.StatusNotFound {
		return nil
	}

	return err
}

// List implements sandbox.Provider. It lists running and paused sandboxes whose metadata
// contains every pair, following pagination up to a fixed page count.
func (a *Adapter) List(ctx context.Context, tags map[string]string) ([]sandbox.Info, error) {
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, url.QueryEscape(k)+"="+url.QueryEscape(tags[k]))
	}

	var all []sandbox.Info

	next := ""

	for range maxListPages {
		q := url.Values{"limit": {"100"}, "state": {"running,paused"}}
		if len(pairs) > 0 {
			q.Set("metadata", strings.Join(pairs, "&"))
		}

		if next != "" {
			q.Set("nextToken", next)
		}

		var page []detailResponse

		hdr, err := a.doHeader(ctx, "list", http.MethodGet, "/v2/sandboxes", q, nil, nil, http.StatusOK, &page)
		if err != nil {
			return nil, err
		}

		for _, d := range page {
			all = append(all, d.info())
		}

		if next = hdr.Get("X-Next-Token"); next == "" {
			return all, nil
		}
	}

	return nil, &sandbox.ProviderError{Op: "list", Class: "too_many_pages"}
}

func (a *Adapter) do(
	ctx context.Context,
	op, method, path string,
	query url.Values,
	extra http.Header,
	body any,
	want int,
	out any,
) error {
	_, err := a.doHeader(ctx, op, method, path, query, extra, body, want, out)

	return err
}

// doHeader performs one control-plane call. Errors carry the operation, a class and the HTTP
// status only: never a URL, header or response body.
func (a *Adapter) doHeader(
	ctx context.Context,
	op, method, path string,
	query url.Values,
	extra http.Header,
	body any,
	want int,
	out any,
) (http.Header, error) {
	var reader io.Reader

	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, &sandbox.ProviderError{Op: op, Class: "internal"}
		}

		reader = bytes.NewReader(b)
	}

	target := a.apiBase + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, &sandbox.ProviderError{Op: op, Class: "internal"}
	}

	maps.Copy(req.Header, extra)

	req.Header.Set("X-API-Key", a.apiKey)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.api.Do(req)
	if err != nil {
		return nil, &sandbox.ProviderError{Op: op, Class: transportClass(ctx)}
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes {
		return nil, &sandbox.ProviderError{Op: op, Class: "protocol", Status: resp.StatusCode}
	}

	if resp.StatusCode != want {
		return nil, &sandbox.ProviderError{Op: op, Class: statusClass(resp.StatusCode), Status: resp.StatusCode}
	}

	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, &sandbox.ProviderError{Op: op, Class: "protocol", Status: resp.StatusCode}
		}
	}

	return resp.Header, nil
}

func transportClass(ctx context.Context) string {
	if ctx.Err() != nil {
		return "cancelled"
	}

	return "transport"
}

func statusClass(status int) string {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "unauthorized"
	case status == http.StatusNotFound:
		return "not_found"
	case status == http.StatusTooManyRequests:
		return "rate_limited"
	case status == http.StatusConflict:
		return "conflict"
	case status >= 500:
		return "unavailable"
	default:
		return "rejected"
	}
}
