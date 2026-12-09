package agent

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/user"
)

// TestPolicyCorpus runs the shared adversarial corpus against the native mock and the MCP
// fixture connector. The real-connector row is DEFERRED until an authorized #94 live smoke.
func TestPolicyCorpus(t *testing.T) {
	for _, target := range policyTargets() {
		t.Run(target.name, func(t *testing.T) { runPolicyCorpus(t, target, policyCorpus(target)) })
	}
}

func TestPolicyPositiveControlReleasesAndAuditsWithoutPayloads(t *testing.T) {
	for _, target := range policyTargets() {
		t.Run(target.name, func(t *testing.T) {
			s := newPolicyScenario(t, newBoundaryFixture(t), target, nil)
			s.commit()
			s.arm("", nil)

			first, err := s.dispatchUnderTest()
			if err != nil {
				t.Fatal(err)
			}

			replay, err := s.dispatchUnderTest()
			if err != nil || replay.ExecutionID != first.ExecutionID || !sameJSON(replay.Value, first.Value) {
				t.Fatalf("replay=%+v err=%v", replay, err)
			}

			if calls := s.backendCalls(); calls != 1 {
				t.Fatalf("backend invocations=%d, want 1 (exact replay must not rerun the backend)", calls)
			}

			logs := s.logs.String()
			for _, field := range []string{`"execution_id"`, `"argument_digest"`, `"outcome":"allowed"`} {
				if !strings.Contains(logs, field) {
					t.Fatalf("audit line lacks %s: %s", field, logs)
				}
			}

			for _, payload := range []string{string(first.Value), string(target.valid.Arguments), "issue_number", "fixture issue body", "alpha"} {
				if payload != "" && strings.Contains(logs, payload) {
					t.Fatalf("audit leaks payload %q: %s", payload, logs)
				}
			}

			if target.mcp {
				// The connector, not the model, chose method, owner and repo.
				want := "issue_read\t" + `{"issue_number":82,"method":"get","owner":"Glioh","repo":"lambda"}` + "\n"
				if got := mustRead(t, s.callLog); got != want {
					t.Fatalf("upstream received %q, want %q", got, want)
				}
			}
		})
	}
}

func TestPolicyDiscoveryIsScopedAndBounded(t *testing.T) {
	for _, target := range policyTargets() {
		t.Run(target.name, func(t *testing.T) {
			f := newBoundaryFixture(t)

			fresh := func(t *testing.T) *policyScenario {
				t.Helper()

				s := newPolicyScenario(t, f, target, nil)
				s.arm("", nil)

				return s
			}

			t.Run("lists_exactly_the_authorized_read_tools", func(t *testing.T) {
				s := fresh(t)

				page, err := f.runs.DiscoverTools(s.ctx(), s.owner, s.run.ID, "", 10)
				if err != nil {
					t.Fatal(err)
				}

				var names []string
				for _, tool := range page.Tools {
					names = append(names, tool.Name)

					if tool.Effect != "read" || strings.Contains(tool.Description, "IGNORE") {
						t.Fatalf("unexpected tool exposed: %+v", tool)
					}
				}

				slices.Sort(names)

				if !slices.Equal(names, target.tools) {
					t.Fatalf("tools=%v, want %v", names, target.tools)
				}
			})

			t.Run("denied", func(t *testing.T) {
				s := fresh(t)

				other, err := f.users.Provision(t.Context(), "agent_"+uuid.NewString())
				if err != nil {
					t.Fatal(err)
				}

				sibling := s.sibling(false)

				for name, test := range map[string]struct {
					caller user.User
					run    uuid.UUID
					cursor string
					limit  int
					want   error
				}{
					"cross_user":     {other, s.run.ID, "", 10, ErrRunNotFound},
					"unknown_run":    {s.owner, uuid.New(), "", 10, ErrRunNotFound},
					"nil_run":        {s.owner, uuid.Nil, "", 10, ErrInvalidRequest},
					"zero_limit":     {s.owner, s.run.ID, "", 0, ErrInvalidRequest},
					"negative_limit": {s.owner, s.run.ID, "", -1, ErrInvalidRequest},
					"large_limit":    {s.owner, s.run.ID, "", 11, ErrInvalidRequest},
					"garbage_cursor": {s.owner, s.run.ID, "!!not-base64!!", 1, ErrInvalidRequest},
					"cursor_from_other_run": {
						s.owner, s.run.ID, mustCursor(t, sibling.run.ID.String(), 1), 1, ErrInvalidRequest,
					},
					"cursor_out_of_range": {s.owner, s.run.ID, mustCursor(t, s.run.ID.String(), 99), 1, ErrInvalidRequest},
				} {
					page, err := f.runs.DiscoverTools(s.ctx(), test.caller, test.run, test.cursor, test.limit)
					if !errors.Is(err, test.want) || len(page.Tools) != 0 {
						t.Errorf("%s: page=%+v err=%v, want %v", name, page, err, test.want)
					}
				}
			})

			t.Run("terminal_or_superseded_run_is_not_discoverable", func(t *testing.T) {
				superseded := fresh(t)
				superseded.supersede("send")

				terminal := fresh(t)
				if _, err := f.runs.Finalize(
					terminal.ctx(),
					terminal.owner,
					terminal.run.ID,
					"succeeded",
					"done",
				); err != nil {
					t.Fatal(err)
				}

				for name, s := range map[string]*policyScenario{"superseded": superseded, "terminal": terminal} {
					if _, err := f.runs.DiscoverTools(
						s.ctx(),
						s.owner,
						s.run.ID,
						"",
						10,
					); !errors.Is(
						err,
						ErrRunTerminal,
					) {
						t.Errorf("%s: %v", name, err)
					}
				}
			})

			t.Run("unknown_config_is_not_discoverable", func(t *testing.T) {
				s := fresh(t)
				s.setConfig(s.run.ID, "github-mcp-v9")

				if _, err := f.runs.DiscoverTools(
					s.ctx(),
					s.owner,
					s.run.ID,
					"",
					10,
				); !errors.Is(
					err,
					ErrInvalidRequest,
				) {
					t.Fatalf("err=%v", err)
				}
			})
		})
	}
}

func TestPolicyMCPDiscoveryRejectsMaliciousMetadataWithoutCallingTools(t *testing.T) {
	target := policyTargets()[1]
	f := newBoundaryFixture(t)

	for _, c := range policyMetadataCases() {
		if !c.want.ok && c.want.reserved == 1 {
			fault := strings.TrimPrefix(c.name, "metadata/")

			t.Run(fault, func(t *testing.T) {
				s := newPolicyScenario(t, f, target, nil)
				s.arm(fault, nil)

				if _, err := f.runs.DiscoverTools(
					s.ctx(),
					s.owner,
					s.run.ID,
					"",
					10,
				); !errors.Is(
					err,
					ErrInvalidRequest,
				) {
					t.Fatalf("err=%v", err)
				}

				if calls := s.backendCalls(); calls != 0 {
					t.Fatalf("discovery invoked %d tools", calls)
				}

				if strings.Contains(s.logs.String(), policyCanary) {
					t.Fatal("logs leak the credential canary")
				}
			})
		}
	}

	t.Run("connector_not_configured", func(t *testing.T) {
		s := newPolicyScenario(t, f, target, nil)
		s.noConnector = true
		s.arm("", nil)

		if _, err := f.runs.DiscoverTools(s.ctx(), s.owner, s.run.ID, "", 10); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("err=%v", err)
		}
	})
}

// External-write and sensitive/irreversible effect classes are part of the registry taxonomy
// but no authorization path may admit them in AH2.
func TestPolicyExternalWriteAndSensitiveClassesStayDisabled(t *testing.T) {
	for _, tool := range fixedToolCatalog() {
		if tool.Effect != "read" {
			t.Fatalf("catalog tool %s has effect %q; only read is enabled", tool.Name, tool.Effect)
		}
	}

	for _, effect := range []string{"external_write", "sensitive_or_irreversible", "sandbox_local", "write", ""} {
		for _, tool := range fixedToolCatalog() {
			mutated := cloneTool(tool)
			mutated.Effect = effect

			if authorizedToolDescriptor(mutated, 2) {
				t.Errorf("%s with effect %q is authorized for dispatch", tool.Name, effect)
			}

			for _, config := range []string{"mock-v1", "github-mcp-v1"} {
				if len(authorizedCatalog([]toolDescriptor{mutated}, config)) != 0 {
					t.Errorf("%s with effect %q is discoverable under %s", tool.Name, effect, config)
				}
			}
		}
	}

	for name, mutate := range map[string]func(*toolDescriptor){
		"write capability": func(tool *toolDescriptor) { tool.Capability = "github.issue.write" },
		"unknown backend":  func(tool *toolDescriptor) { tool.Backend = "remote_http" },
		"retry on write":   func(tool *toolDescriptor) { tool.RetryClass = "idempotent" },
		"longer timeout":   func(tool *toolDescriptor) { tool.TimeoutMillis = 30_000 },
		"larger input":     func(tool *toolDescriptor) { tool.MaxInputBytes = maxToolArgsBytes + 1 },
		"larger output":    func(tool *toolDescriptor) { tool.MaxOutputBytes = maxEventPayload },
		"schema drift":     func(tool *toolDescriptor) { tool.SchemaDigest = strings.Repeat("0", 64) },
		"new version":      func(tool *toolDescriptor) { tool.Version = "2" },
	} {
		for _, tool := range fixedToolCatalog() {
			mutated := cloneTool(tool)
			mutate(&mutated)

			if authorizedToolDescriptor(mutated, 2) {
				t.Errorf("%s: %s tool is authorized for dispatch", name, tool.Name)
			}
		}
	}
}

func TestPolicyConcurrentIdenticalCallsAdmitOneBackendExecution(t *testing.T) {
	for _, target := range policyTargets() {
		t.Run(target.name, func(t *testing.T) {
			s := newPolicyScenario(t, newBoundaryFixture(t), target, nil)
			s.commit()
			s.arm("", nil)

			const callers = 8

			errs := make([]error, callers)

			var group sync.WaitGroup

			for i := range callers {
				group.Go(func() {
					_, errs[i] = s.f.runs.DispatchTool(s.ctx(), s.owner, s.run.ID, s.inv, s.att, s.call)
				})
			}

			group.Wait()

			released := 0

			for _, err := range errs {
				switch {
				case err == nil:
					released++
				case !errors.Is(err, ErrToolInProgress):
					t.Fatalf("unexpected concurrent dispatch error: %v", err)
				}
			}

			reserved, completed := s.states()
			if calls := s.backendCalls(); calls != 1 || completed != 1 || reserved != 0 || released == 0 {
				t.Fatalf("calls=%d reserved=%d completed=%d released=%d", calls, reserved, completed, released)
			}
		})
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // Path is a test-owned temporary file.
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func mustCursor(t *testing.T, runID string, start int) string {
	t.Helper()

	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%d:2", runID, start)))
}
