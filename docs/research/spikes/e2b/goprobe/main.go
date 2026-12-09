// Command goprobe is an AH0.3 feasibility probe: it drives E2B from Go using only
// the standard library, the published OpenAPI REST API
// (e2b-dev/E2B spec/openapi.yml @ 2a6afdcb96a522c57da8598f0e564f348af7cf79) and the
// published envd Connect protocol (e2b-dev/infra packages/envd/spec/process/process.proto
// @ df1dc61a34ef99a4f65f4e3dbb319dba0860388b), spoken as Connect streaming JSON
// (application/connect+json) so no generated code or third-party module is needed.
//
// It reads E2B_API_KEY from the environment only. It is NOT part of apps/api.
//
//	go run . [-cap 65536] [-timeout 120] [-cmd "..."] [-out result.json]
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const apiBase = "https://api.e2b.app"

type sandbox struct {
	SandboxID     string  `json:"sandboxID"`
	TemplateID    string  `json:"templateID"`
	EnvdVersion   string  `json:"envdVersion"`
	EnvdAccessTok string  `json:"envdAccessToken"`
	Domain        *string `json:"domain"`
	CPUCount      int     `json:"cpuCount"`
	MemoryMB      int     `json:"memoryMB"`
}

type client struct {
	http *http.Client
	key  string
	omit string // ablation: comma-separated headers to omit: token,basic,sandbox
}

func (c *client) api(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiBase+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.http.Do(req)
}

func (c *client) create(ctx context.Context, timeoutSec int, network map[string]any) (*sandbox, error) {
	body := map[string]any{"templateID": "base", "timeout": timeoutSec, "metadata": map[string]string{"spike": "ah0.3-go"}}
	if network != nil {
		body["network"] = network
	}
	resp, err := c.api(ctx, http.MethodPost, "/v2/sandboxes", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("create: HTTP %d: %s", resp.StatusCode, raw)
	}
	var s sandbox
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *client) kill(ctx context.Context, id string) (int, error) {
	resp, err := c.api(ctx, http.MethodDelete, "/sandboxes/"+id, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func envdURL(s *sandbox) string {
	dom := "e2b.app"
	if s.Domain != nil && *s.Domain != "" {
		dom = *s.Domain
	}
	return fmt.Sprintf("https://49983-%s.%s", s.SandboxID, dom)
}

func (c *client) envdReq(ctx context.Context, s *sandbox, path, ctype string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, envdURL(s)+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Connect-Protocol-Version", "1")
	if !strings.Contains(c.omit, "token") {
		req.Header.Set("X-Access-Token", s.EnvdAccessTok)
	}
	if !strings.Contains(c.omit, "sandbox") {
		req.Header.Set("E2b-Sandbox-Id", s.SandboxID)
		req.Header.Set("E2b-Sandbox-Port", "49983")
	}
	// Basic auth carries the Linux user to run as ("user:" = user "user", empty password).
	if !strings.Contains(c.omit, "basic") {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("user:")))
	}
	return c.http.Do(req)
}

func envelope(flags byte, payload []byte) []byte {
	b := make([]byte, 5+len(payload))
	b[0] = flags
	binary.BigEndian.PutUint32(b[1:5], uint32(len(payload)))
	copy(b[5:], payload)
	return b
}

type runResult struct {
	Pid          uint32 `json:"pid"`
	StdoutBytes  int    `json:"stdoutBytesKept"`
	StderrBytes  int    `json:"stderrBytesKept"`
	TotalSeen    int    `json:"totalBytesSeen"`
	CapHit       bool   `json:"capHit"`
	Exited       bool   `json:"exited"`
	ExitCode     int    `json:"exitCode"`
	Status       string `json:"status"`
	StdoutHead   string `json:"stdoutHead"`
	ElapsedMs    int64  `json:"elapsedMs"`
	FirstByteMs  int64  `json:"firstEventMs"`
	StopAfterCap int64  `json:"killAfterCapMs"`
}

// run starts a process via process.Process/Start (server-streaming), keeps at most
// byteCap bytes of stdout+stderr, and on reaching the cap sends SIGKILL via SendSignal
// and abandons the stream.
func (c *client) run(ctx context.Context, s *sandbox, cmd string, byteCap int) (*runResult, error) {
	t0 := time.Now()
	reqBody, _ := json.Marshal(map[string]any{
		"process": map[string]any{"cmd": "/bin/bash", "args": []string{"-l", "-c", cmd}},
		"stdin":   false,
	})
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := c.envdReq(sctx, s, "/process.Process/Start", "application/connect+json", envelope(0, reqBody))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("start: HTTP %d: %s", resp.StatusCode, b)
	}
	res := &runResult{}
	var head bytes.Buffer
	hdr := make([]byte, 5)
	for {
		if _, err := io.ReadFull(resp.Body, hdr); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return res, err
		}
		n := binary.BigEndian.Uint32(hdr[1:5])
		if n > 8<<20 {
			return res, fmt.Errorf("frame too large: %d", n)
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(resp.Body, payload); err != nil {
			return res, err
		}
		if hdr[0]&0x02 != 0 { // end-of-stream envelope; may carry {"error":{...}}
			var end struct {
				Error *struct{ Code, Message string } `json:"error"`
			}
			_ = json.Unmarshal(payload, &end)
			if end.Error != nil {
				return res, fmt.Errorf("connect error %s: %s", end.Error.Code, end.Error.Message)
			}
			break
		}
		var ev struct {
			Event struct {
				Start *struct{ Pid uint32 } `json:"start"`
				Data  *struct {
					Stdout string `json:"stdout"`
					Stderr string `json:"stderr"`
				} `json:"data"`
				End *struct {
					ExitCode int    `json:"exitCode"`
					Exited   bool   `json:"exited"`
					Status   string `json:"status"`
				} `json:"end"`
			} `json:"event"`
		}
		if err := json.Unmarshal(payload, &ev); err != nil {
			return res, err
		}
		if res.FirstByteMs == 0 {
			res.FirstByteMs = time.Since(t0).Milliseconds()
		}
		switch {
		case ev.Event.Start != nil:
			res.Pid = ev.Event.Start.Pid
		case ev.Event.Data != nil:
			for i, enc := range []string{ev.Event.Data.Stdout, ev.Event.Data.Stderr} {
				if enc == "" {
					continue
				}
				chunk, err := base64.StdEncoding.DecodeString(enc)
				if err != nil {
					return res, err
				}
				res.TotalSeen += len(chunk)
				room := byteCap - res.StdoutBytes - res.StderrBytes
				if room < 0 {
					room = 0
				}
				if len(chunk) > room {
					chunk = chunk[:room]
				}
				if i == 0 {
					res.StdoutBytes += len(chunk)
					if head.Len() < 200 {
						head.Write(chunk)
					}
				} else {
					res.StderrBytes += len(chunk)
				}
			}
			if res.StdoutBytes+res.StderrBytes >= byteCap && !res.CapHit {
				res.CapHit = true
				tk := time.Now()
				body, _ := json.Marshal(map[string]any{"process": map[string]any{"pid": res.Pid}, "signal": "SIGNAL_SIGKILL"})
				r2, err := c.envdReq(ctx, s, "/process.Process/SendSignal", "application/json", body)
				if err == nil {
					_, _ = io.Copy(io.Discard, r2.Body)
					r2.Body.Close()
				}
				res.StopAfterCap = time.Since(tk).Milliseconds()
				cancel() // abandon the stream
				res.ElapsedMs = time.Since(t0).Milliseconds()
				if head.Len() > 200 {
					head.Truncate(200)
				}
				res.StdoutHead = head.String()
				return res, nil
			}
		case ev.Event.End != nil:
			res.Exited, res.ExitCode, res.Status = ev.Event.End.Exited, ev.Event.End.ExitCode, ev.Event.End.Status
		}
	}
	res.ElapsedMs = time.Since(t0).Milliseconds()
	res.StdoutHead = head.String()
	return res, nil
}

func main() {
	capN := flag.Int("cap", 65536, "max stdout+stderr bytes retained; process is killed when reached")
	timeout := flag.Int("timeout", 120, "sandbox timeout seconds (server-side TTL)")
	cmd := flag.String("cmd", "echo hello-from-go; uname -r", "command")
	out := flag.String("out", "", "write JSON result here")
	omit := flag.String("omit", "", "ablation: headers to omit (token,basic,sandbox)")
	flag.Parse()
	key := os.Getenv("E2B_API_KEY")
	if key == "" {
		fmt.Fprintln(os.Stderr, "E2B_API_KEY not set")
		os.Exit(2)
	}
	c := &client{http: &http.Client{Timeout: 60 * time.Second}, key: key, omit: *omit}
	ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
	defer stop()

	result := map[string]any{"openapiCommit": "2a6afdcb96a522c57da8598f0e564f348af7cf79", "envdProtoCommit": "df1dc61a34ef99a4f65f4e3dbb319dba0860388b"}
	t0 := time.Now()
	s, err := c.create(ctx, *timeout, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "create failed:", err)
		os.Exit(1)
	}
	result["sandboxId"] = s.SandboxID
	result["createMs"] = time.Since(t0).Milliseconds()
	result["envdVersion"], result["cpuCount"], result["memoryMB"] = s.EnvdVersion, s.CPUCount, s.MemoryMB
	// Always kill, even on failure, with a fresh context.
	defer func() {
		kctx, kc := context.WithTimeout(context.Background(), 20*time.Second)
		defer kc()
		tk := time.Now()
		code, kerr := c.kill(kctx, s.SandboxID)
		result["killHTTP"], result["killMs"] = code, time.Since(tk).Milliseconds()
		if kerr != nil {
			result["killErr"] = kerr.Error()
		}
		if *out != "" {
			b, _ := json.MarshalIndent(result, "", "  ")
			_ = os.WriteFile(*out, b, 0o644)
		}
		b, _ := json.MarshalIndent(result, "", "  ")
		fmt.Println(string(b))
	}()
	t1 := time.Now()
	r, err := c.run(ctx, s, *cmd, *capN)
	result["firstExecWallMs"] = time.Since(t1).Milliseconds()
	result["run"] = r
	if err != nil {
		result["runErr"] = err.Error()
	}
}
