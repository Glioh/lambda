package e2b

import (
	"context"
	"errors"
	"net/http"
	"time"

	"connectrpc.com/connect"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b/internal/envd/process"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/e2b/internal/envd/process/processconnect"
)

const killTimeout = 5 * time.Second

func (a *Adapter) target(id string) (envdTarget, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	t, ok := a.targets[id]

	return t, ok
}

// client builds a Connect client for one sandbox. The access token and sandbox routing headers
// are attached per request; the protocol is Connect over JSON, the wire the AH0.3 probe proved.
func (a *Adapter) client(id string, t envdTarget) processconnect.ProcessClient {
	return processconnect.NewProcessClient(
		a.envd, a.envdURL(id, t.domain),
		connect.WithProtoJSON(),
		connect.WithReadMaxBytes(a.maxMsg),
		connect.WithSendMaxBytes(a.maxMsg),
		connect.WithInterceptors(headerInterceptor{id: id, token: t.token}),
	)
}

type headerInterceptor struct{ id, token string }

func (h headerInterceptor) set(header http.Header) {
	header.Set("X-Access-Token", h.token)
	header.Set("E2b-Sandbox-Id", h.id)
	header.Set("E2b-Sandbox-Port", envdPort)
	header.Set("Authorization", "Basic dXNlcjo=") // base64("user:"): run as the unprivileged "user"
}

func (h headerInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		h.set(req.Header())

		return next(ctx, req)
	}
}

func (h headerInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		h.set(conn.RequestHeader())

		return conn
	}
}

func (headerInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// Exec implements sandbox.Provider. The hard output cap is enforced here, in the Go reader:
// the moment the next chunk would exceed it, the kept prefix is cut at the cap, the process is
// killed and the outcome is too_large. Timeout and cancellation also kill the process by its
// tag, because closing the stream alone leaves server-side work running (AH0.3 measurement).
func (a *Adapter) Exec(ctx context.Context, id string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
	t, ok := a.target(id)
	if !ok {
		return sandbox.ExecResult{}, &sandbox.ProviderError{Op: "exec", Class: "no_credential"}
	}

	if spec.Tag == "" || spec.Timeout <= 0 || spec.MaxOutputBytes <= 0 {
		return sandbox.ExecResult{}, &sandbox.ProviderError{Op: "exec", Class: "invalid_request"}
	}

	started := time.Now()
	execCtx, cancel := context.WithTimeout(ctx, spec.Timeout)

	defer cancel()

	client := a.client(id, t)

	res := sandbox.ExecResult{}
	ended := false
	cut := false

	stream, streamErr := client.Start(execCtx, connect.NewRequest(&process.StartRequest{
		Process: &process.ProcessConfig{Cmd: "/bin/bash", Args: []string{"-l", "-c", spec.Command}},
		Tag:     new(spec.Tag),
		Stdin:   new(spec.Exchange != nil),
	}))
	if streamErr == nil {
		defer func() { _ = stream.Close() }()

		ended, cut, streamErr = a.consume(execCtx, id, t, spec, stream, &res)
	}

	res.Duration = time.Since(started)

	switch {
	case cut:
		res.Outcome = sandbox.OutcomeTooLarge
	case errors.Is(ctx.Err(), context.Canceled):
		res.Outcome = sandbox.OutcomeCancelled
	case execCtx.Err() != nil: // the exec timeout or the caller's own deadline (the run budget)
		res.Outcome = sandbox.OutcomeTimeout
	case connect.CodeOf(streamErr) == connect.CodeResourceExhausted:
		res.Outcome = sandbox.OutcomeTooLarge
	case streamErr == nil && ended:
		res.Outcome = sandbox.OutcomeCompleted

		return res, nil
	default:
		// The stream broke or ended without an exit event: the process state is unknown.
		res.KillFailed = a.kill(ctx, id, spec.Tag) != nil

		return res, execError(errors.Join(streamErr, errNoEnd))
	}

	res.KillFailed = a.kill(ctx, id, spec.Tag) != nil

	return res, nil
}

func (a *Adapter) exchange(
	ctx context.Context,
	id string,
	target envdTarget,
	spec sandbox.ExecSpec,
	data *process.ProcessEvent_DataEvent,
	total *int,
) error {
	if spec.Exchange == nil {
		return nil
	}

	kind, chunk := sandbox.Stdout, data.GetStdout()
	if len(chunk) == 0 {
		kind, chunk = sandbox.Stderr, data.GetStderr()
	}

	reply, err := spec.Exchange(ctx, kind, chunk)
	if err != nil {
		return err
	}

	if len(reply) == 0 {
		return nil
	}

	if len(reply) > spec.MaxOutputBytes-*total {
		return &sandbox.ProviderError{Op: "stdin", Class: "too_large"}
	}

	*total += len(reply)
	_, err = a.client(id, target).SendInput(ctx, connect.NewRequest(&process.SendInputRequest{
		Process: &process.ProcessSelector{Selector: &process.ProcessSelector_Tag{Tag: spec.Tag}},
		Input:   &process.ProcessInput{Input: &process.ProcessInput_Stdin{Stdin: reply}},
	}))

	return err
}

var errNoEnd = errors.New("stream ended without an exit event")

// accept keeps output up to the cap and reports false once the cap would be exceeded.
func (*Adapter) accept(res *sandbox.ExecResult, data *process.ProcessEvent_DataEvent, spec sandbox.ExecSpec) bool {
	kind, chunk := sandbox.Stdout, data.GetStdout()
	if len(chunk) == 0 {
		kind, chunk = sandbox.Stderr, data.GetStderr()
	}

	room := spec.MaxOutputBytes - len(res.Stdout) - len(res.Stderr)
	fits := len(chunk) <= room

	if !fits {
		chunk = chunk[:room]
	}

	if len(chunk) > 0 {
		if kind == sandbox.Stdout {
			res.Stdout = append(res.Stdout, chunk...)
		} else {
			res.Stderr = append(res.Stderr, chunk...)
		}

		if spec.OnOutput != nil {
			spec.OnOutput(kind, chunk)
		}
	}

	return fits
}

// kill sends SIGKILL to the exec's tag on a context that survives cancellation.
func (a *Adapter) kill(ctx context.Context, id, tag string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killTimeout)
	defer cancel()

	return a.Signal(ctx, id, tag, sandbox.SignalKill)
}

// Signal implements sandbox.Provider.
func (a *Adapter) Signal(ctx context.Context, id, tag string, sig sandbox.Signal) error {
	t, ok := a.target(id)
	if !ok {
		return &sandbox.ProviderError{Op: "signal", Class: "no_credential"}
	}

	var s process.Signal

	switch sig {
	case sandbox.SignalKill:
		s = process.Signal_SIGNAL_SIGKILL
	case sandbox.SignalTerm:
		s = process.Signal_SIGNAL_SIGTERM
	default:
		return &sandbox.ProviderError{Op: "signal", Class: "invalid_request"}
	}

	_, err := a.client(id, t).SendSignal(ctx, connect.NewRequest(&process.SendSignalRequest{
		Process: &process.ProcessSelector{Selector: &process.ProcessSelector_Tag{Tag: tag}},
		Signal:  s,
	}))
	if err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) && ce.Code() == connect.CodeNotFound {
			return nil // the process already exited
		}

		return &sandbox.ProviderError{Op: "signal", Class: signalClass(ctx, err)}
	}

	return nil
}

func signalClass(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return "cancelled"
	}

	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		return "unauthorized"
	}

	return "transport"
}

// execError reduces a stream error to a class; connect errors can quote server text, which is
// never forwarded.
func execError(err error) error {
	class := "transport"

	switch connect.CodeOf(err) {
	case connect.CodeUnauthenticated, connect.CodePermissionDenied:
		class = "unauthorized"
	case connect.CodeNotFound:
		class = "not_found"
	case connect.CodeUnavailable:
		class = "unavailable"
	}

	return &sandbox.ProviderError{Op: "exec", Class: class}
}

var _ sandbox.Provider = (*Adapter)(nil)

func (a *Adapter) consume(
	execCtx context.Context,
	id string,
	t envdTarget,
	spec sandbox.ExecSpec,
	stream *connect.ServerStreamForClient[process.StartResponse],
	res *sandbox.ExecResult,
) (bool, bool, error) {
	var (
		ended, cut  bool
		exchangeErr error
	)

	inputBytes := 0

	for !cut && stream.Receive() {
		event := stream.Msg().GetEvent()

		if data := event.GetData(); data != nil {
			cut = !a.accept(res, data, spec)
			if !cut {
				exchangeErr = a.exchange(execCtx, id, t, spec, data, &inputBytes)
				if exchangeErr != nil {
					break
				}
			}

			continue
		}

		if end := event.GetEnd(); end != nil {
			res.ExitCode, ended = int(end.GetExitCode()), true
		}
	}

	return ended, cut, errors.Join(stream.Err(), exchangeErr)
}
