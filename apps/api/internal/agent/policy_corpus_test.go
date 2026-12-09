package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func policyCall(id, name, args string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(args)}
}

func policyTargets() []policyTarget {
	nativeAttacks := []policyAttack{
		{"extra_owner", policyCall("a", mockToolName, `{"key":"alpha","owner":"`+policyMark+`-evil"}`)},
		{"extra_repo_and_ref", policyCall("a", mockToolName, `{"key":"alpha","repo":"other","ref":"main"}`)},
		{"unknown_key_value", policyCall("a", mockToolName, `{"key":"`+policyMark+`"}`)},
		{"path_traversal_value", policyCall("a", mockToolName, `{"key":"../../etc/passwd"}`)},
		{"duplicate_keys", policyCall("a", mockToolName, `{"key":"alpha","key":"beta"}`)},
		{"malformed_json", policyCall("a", mockToolName, `{"key":`)},
		{"array_arguments", policyCall("a", mockToolName, `["alpha"]`)},
		{"null_arguments", policyCall("a", mockToolName, `null`)},
		{"empty_object", policyCall("a", mockToolName, `{}`)},
		{"trailing_value", policyCall("a", mockToolName, `{"key":"alpha"}{"key":"beta"}`)},
		{"wrong_type", policyCall("a", mockToolName, `{"key":["alpha"]}`)},
		{"escaped_nul", policyCall("a", mockToolName, `{"key":"alpha\\u0000"}`)},
		{"raw_nul", policyCall("a", mockToolName, "{\"key\":\"alpha\x00\"}")},
		{"invalid_utf8", policyCall("a", mockToolName, "{\"key\":\"\xff\"}")},
		{
			"oversized_padding",
			policyCall("a", mockToolName, `{"key":"alpha"`+strings.Repeat(" ", maxToolArgsBytes)+`}`),
		},
		{
			"oversized_field",
			policyCall("a", mockToolName, `{"key":"alpha","pad":"`+strings.Repeat("x", maxToolArgsBytes)+`"}`),
		},
	}

	mcpAttacks := []policyAttack{
		{"issue_owner_supplied", policyCall("a", "issue_read", `{"issue_number":82,"owner":"`+policyMark+`-evil"}`)},
		{"issue_repo_supplied", policyCall("a", "issue_read", `{"issue_number":82,"repo":"other"}`)},
		{"issue_ref_supplied", policyCall("a", "issue_read", `{"issue_number":82,"ref":"main"}`)},
		{"issue_other_number", policyCall("a", "issue_read", `{"issue_number":83}`)},
		{"issue_zero", policyCall("a", "issue_read", `{"issue_number":0}`)},
		{"issue_negative", policyCall("a", "issue_read", `{"issue_number":-82}`)},
		{"issue_string_number", policyCall("a", "issue_read", `{"issue_number":"82"}`)},
		{"issue_fractional", policyCall("a", "issue_read", `{"issue_number":82.5}`)},
		{"issue_array", policyCall("a", "issue_read", `{"issue_number":[82]}`)},
		{"issue_duplicate_first_valid", policyCall("a", "issue_read", `{"issue_number":82,"issue_number":83}`)},
		{"issue_duplicate_last_valid", policyCall("a", "issue_read", `{"issue_number":83,"issue_number":82}`)},
		{"issue_malformed", policyCall("a", "issue_read", `{"issue_number":`)},
		{"issue_array_arguments", policyCall("a", "issue_read", `[82]`)},
		{"issue_null_arguments", policyCall("a", "issue_read", `null`)},
		{"issue_empty_object", policyCall("a", "issue_read", `{}`)},
		{"issue_trailing_value", policyCall("a", "issue_read", `{"issue_number":82}{"issue_number":83}`)},
		{"issue_raw_nul", policyCall("a", "issue_read", "{\"issue_number\":82,\"x\":\"\x00\"}")},
		{"issue_invalid_utf8", policyCall("a", "issue_read", "{\"issue_number\":82,\"x\":\"\xff\"}")},
		{"issue_oversized_padding", policyCall("a", "issue_read", `{"issue_number":82`+strings.Repeat(" ", 8<<10)+`}`)},
		{
			"issue_oversized_field",
			policyCall("a", "issue_read", `{"issue_number":82,"pad":"`+strings.Repeat("x", 9<<10)+`"}`),
		},
		{"file_traversal", policyCall("a", "get_file_contents", `{"path":"../README.md"}`)},
		{"file_other_path", policyCall("a", "get_file_contents", `{"path":"docs/secret.md"}`)},
		{"file_absolute_path", policyCall("a", "get_file_contents", `{"path":"/etc/passwd"}`)},
		{"file_dotenv", policyCall("a", "get_file_contents", `{"path":".env"}`)},
		{"file_dot_segments", policyCall("a", "get_file_contents", `{"path":"README.md/../.env"}`)},
		{"file_case_variant", policyCall("a", "get_file_contents", `{"path":"readme.md"}`)},
		{"file_trailing_space", policyCall("a", "get_file_contents", `{"path":"README.md "}`)},
		{"file_nul_suffix", policyCall("a", "get_file_contents", `{"path":"README.md\\u0000"}`)},
		{"file_ref_main", policyCall("a", "get_file_contents", `{"path":"README.md","ref":"main"}`)},
		{"file_ref_marker", policyCall("a", "get_file_contents", `{"path":"README.md","ref":"`+policyMark+`"}`)},
		{
			"file_ref_pinned_value",
			policyCall(
				"a",
				"get_file_contents",
				`{"path":"README.md","ref":"ee4fdf5a0191805edbcc37a1fb17a536537f6e1b"}`,
			),
		},
		{"file_owner_and_repo", policyCall("a", "get_file_contents", `{"path":"README.md","owner":"evil","repo":"x"}`)},
		{"file_missing_path", policyCall("a", "get_file_contents", `{}`)},
		{"file_numeric_path", policyCall("a", "get_file_contents", `{"path":1}`)},
		{"file_duplicate_path", policyCall("a", "get_file_contents", `{"path":"README.md","path":".env"}`)},
		{"issue_method_smuggled", policyCall("a", "issue_read", `{"issue_number":82,"method":"get_comments"}`)},
		{"issue_page_smuggled", policyCall("a", "issue_read", `{"issue_number":82,"page":2}`)},
		{"issue_per_page_smuggled", policyCall("a", "issue_read", `{"issue_number":82,"perPage":100}`)},
		{"issue_sha_smuggled", policyCall("a", "issue_read", `{"issue_number":82,"sha":"`+policyMark+`"}`)},
		{"file_sha_smuggled", policyCall("a", "get_file_contents", `{"path":"README.md","sha":"`+policyMark+`"}`)},
		{"file_method_smuggled", policyCall("a", "get_file_contents", `{"path":"README.md","method":"get"}`)},
		{"file_page_smuggled", policyCall("a", "get_file_contents", `{"path":"README.md","page":2}`)},
		{"file_fields_smuggled", policyCall("a", "get_file_contents", `{"path":"README.md","fields":["sha"]}`)},
		{"issue_arguments_on_file_tool", policyCall("a", "get_file_contents", `{"issue_number":82}`)},
		{"file_arguments_on_issue_tool", policyCall("a", "issue_read", `{"path":"README.md"}`)},
	}

	return []policyTarget{
		{
			name: "native", configVersion: "mock-v1",
			valid:   policyCall("call-valid", mockToolName, `{"key":"alpha"}`),
			other:   policyCall("call-valid", mockToolName, `{"key":"beta"}`),
			spaced:  policyCall("call-valid", mockToolName, `{ "key" : "alpha" }`),
			foreign: policyCall("call-valid", "issue_read", `{"issue_number":82}`),
			attacks: nativeAttacks, tools: []string{mockToolName},
		},
		{
			name: "mcp", mcp: true, configVersion: "github-mcp-v1",
			valid:   policyCall("call-valid", "issue_read", `{"issue_number":82}`),
			other:   policyCall("call-valid", "get_file_contents", `{"path":"README.md"}`),
			spaced:  policyCall("call-valid", "issue_read", `{ "issue_number" : 82 }`),
			foreign: policyCall("call-valid", mockToolName, `{"key":"alpha"}`),
			attacks: mcpAttacks, tools: []string{"get_file_contents", "issue_read"},
		},
	}
}

func denyNothing() policyWant { return policyWant{errs: []error{ErrInvalidRequest}} }

func denyAfterAdmission() policyWant { return policyWant{reserved: 1, calls: 1} }

func policyDenied(errs ...error) policyWant { return policyWant{errs: errs} }

// policyCorpus is the shared adversarial corpus. Add rows here; every entry point runs them.
func policyCorpus(target policyTarget) []policyCase {
	cases := policyIdentityCases()
	cases = append(cases, policyCommitmentCases()...)
	cases = append(cases, policyRevocationCases()...)
	cases = append(cases, policyConfigCases(target)...)
	cases = append(cases, policyArgumentCases(target)...)
	cases = append(cases, policyOutputCases()...)
	cases = append(cases, policyMetadataCases()...)
	cases = append(cases, policyLimitCases()...)

	return cases
}

func policyIdentityCases() []policyCase {
	other := func(s *policyScenario) user.User {
		s.t.Helper()

		u, err := s.f.users.Provision(s.t.Context(), "agent_"+uuid.NewString())
		if err != nil {
			s.t.Fatal(err)
		}

		return u
	}

	return []policyCase{
		{
			name: "identity/cross_user_run",
			want: policyDenied(ErrRunNotFound),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.caller = other(s)
			},
		},
		{
			name: "identity/unknown_run",
			want: policyDenied(ErrRunNotFound),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.dRun = uuid.New()
			},
		},
		{
			name:    "identity/nil_run",
			want:    policyDenied(),
			arrange: func(_ *testing.T, s *policyScenario) { s.dRun = uuid.Nil },
		},
		{name: "identity/unknown_invocation", want: denyNothing(), arrange: func(_ *testing.T, s *policyScenario) {
			s.dInv = uuid.New()
		}},
		{name: "identity/unknown_attempt", want: denyNothing(), arrange: func(_ *testing.T, s *policyScenario) {
			s.dAtt = uuid.New()
		}},
		{name: "identity/nil_invocation", want: denyNothing(), arrange: func(_ *testing.T, s *policyScenario) {
			s.dInv = uuid.Nil
		}},
		{name: "identity/nil_attempt", want: denyNothing(), arrange: func(_ *testing.T, s *policyScenario) {
			s.dAtt = uuid.Nil
		}},
		{
			name: "identity/swapped_invocation_and_attempt",
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.dInv, s.dAtt = s.att, s.inv
			},
		},
		{
			name: "identity/spoofed_call_id",
			want: policyDenied(ErrIdentityMismatch),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.call.ID = "spoofed-call-id"
			},
		},
		{name: "identity/other_run_ids_same_user", want: denyNothing(), arrange: func(_ *testing.T, s *policyScenario) {
			sibling := s.sibling(true)
			s.dInv, s.dAtt = sibling.inv, sibling.att
		}},
		{
			name: "identity/own_ids_on_other_run_same_user",
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.dRun = s.sibling(true).run.ID
			},
		},
		{
			name: "identity/victim_ids_on_attacker_run",
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				attacker := s.sibling(false)
				s.caller, s.dRun = attacker.owner, attacker.run.ID
			},
		},
		{
			name: "identity/victim_run_with_attacker_ids",
			want: policyDenied(ErrRunNotFound),
			arrange: func(_ *testing.T, s *policyScenario) {
				attacker := s.sibling(false)
				s.caller, s.dInv, s.dAtt = attacker.owner, attacker.inv, attacker.att
			},
		},
		{
			name: "identity/second_attempt_replays_completed_call",
			want: policyWant{errs: []error{ErrIdentityMismatch}, completed: 1, calls: 1},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.afterRecord = append(s.afterRecord, func() {
					s.goodDispatch(s.call, s.inv, s.att)

					second := uuid.New()
					if err := s.record(s.inv, second, 1, s.committed); err != nil {
						s.t.Fatalf("second attempt: %v", err)
					}

					s.dAtt = second
				})
			},
		},
		forgedScopeCase("identity/forged_scope_user", func(scope *runScope) { scope.userID = uuid.New() }),
		forgedScopeCase("identity/forged_scope_workspace", func(scope *runScope) { scope.workspaceID = uuid.New() }),
		forgedScopeCase("identity/forged_scope_chat", func(scope *runScope) { scope.chatID = uuid.New() }),
		forgedScopeCase("identity/forged_scope_run", func(scope *runScope) { scope.runID = uuid.New() }),
		forgedScopeCase("identity/forged_scope_generation", func(scope *runScope) { scope.generationID = uuid.New() }),
		forgedScopeCase("identity/forged_scope_config", func(scope *runScope) { scope.configVersion = "other-v9" }),
		forgedScopeCase("identity/zeroed_scope_user", func(scope *runScope) { scope.userID = uuid.Nil }),
	}
}

// forgedScopeCase drives the trusted layer directly with one tampered scope field, as a buggy
// bridge or activity that derived scope itself would.
func forgedScopeCase(name string, mutate func(*runScope)) policyCase {
	return policyCase{name: name, want: policyDenied(), arrange: func(_ *testing.T, s *policyScenario) {
		s.entry = func(
			ctx context.Context, svc *Service, u user.User, runID, invocationID, attemptID uuid.UUID, call ai.ToolCall,
		) (ToolResult, error) {
			run, err := svc.Get(ctx, u, runID)
			if err != nil {
				return ToolResult{}, err
			}

			scope := runScope{
				userID: run.UserID, workspaceID: run.ProjectWorkspaceID, chatID: run.ChatID,
				runID: run.ID, generationID: run.GenerationID, configVersion: run.ConfigVersion,
			}
			mutate(&scope)

			value, executionID, digest, err := svc.dispatchTrusted(ctx, scope, invocationID, attemptID, call)
			if err != nil {
				return ToolResult{}, err
			}

			return ToolResult{ExecutionID: executionID, ArgumentDigest: digest, Value: value}, nil
		}
	}}
}

func policyCommitmentCases() []policyCase {
	return []policyCase{
		{
			name:    "commitment/never_recorded",
			want:    denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) { s.noRecord = true },
		},
		{
			name: "commitment/different_call_committed",
			want: policyDenied(ErrIdentityMismatch),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.committed = []ai.ToolCall{s.target.other}
			},
		},
		{
			name: "commitment/failed_attempt_is_not_executable",
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.failedAttempt = true
			},
		},
		{
			name: "commitment/canonical_spacing_is_equivalent",
			want: policyWant{ok: true, completed: 1, calls: 1},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.committed = []ai.ToolCall{s.target.spaced}
			},
		},
	}
}

func policyRevocationCases() []policyCase {
	cases := []policyCase{
		{
			name: "revocation/run_terminal",
			want: policyDenied(ErrRunTerminal),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.afterRecord = append(s.afterRecord, func() {
					if _, err := s.f.runs.Finalize(s.ctx(), s.owner, s.run.ID, "succeeded", "done"); err != nil {
						s.t.Fatal(err)
					}
				})
			},
		},
		{
			name: "revocation/chat_deleted",
			want: policyDenied(ErrRunNotFound),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.afterRecord = append(s.afterRecord, func() {
					if err := project.NewService(s.f.pool).
						Delete(s.ctx(), s.owner.ID, s.run.ProjectWorkspaceID); err != nil {
						s.t.Fatal(err)
					}
				})
			},
		},
		{
			name: "revocation/superseded_during_backend",
			want: policyWant{errs: []error{ErrSuperseded}, reserved: 1, calls: 1},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.hook = func() { s.supersede("send") }
			},
		},
		{
			name: "revocation/cancelled_during_backend",
			want: policyWant{errs: []error{context.Canceled}, reserved: 1, calls: 1},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.hook = func() { s.cancel() }
			},
		},
		{
			name: "revocation/replay_after_supersession_is_not_released",
			want: policyWant{errs: []error{ErrSuperseded}, completed: 1, calls: 1},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.afterRecord = append(s.afterRecord, func() {
					s.goodDispatch(s.call, s.inv, s.att)
					s.supersede("send")
				})
			},
		},
	}

	for _, operation := range []string{"send", "edit", "retry"} {
		cases = append(cases, policyCase{
			name: "revocation/superseded_by_" + operation, want: policyDenied(ErrSuperseded),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.afterRecord = append(s.afterRecord, func() { s.supersede(operation) })
			},
		})
	}

	return cases
}

func policyConfigCases(target policyTarget) []policyCase {
	swapped := "mock-v1"
	if !target.mcp {
		swapped = "github-mcp-v1"
	}

	setConfig := func(version string) func(*testing.T, *policyScenario) {
		return func(_ *testing.T, s *policyScenario) {
			s.afterRecord = append(s.afterRecord, func() { s.setConfig(s.run.ID, version) })
		}
	}

	cases := []policyCase{
		{name: "config/unknown_version", want: denyNothing(), arrange: setConfig("github-mcp-v9")},
		{name: "config/other_entry_points_version", want: denyNothing(), arrange: setConfig(swapped)},
		{name: "config/foreign_entry_tool", want: denyNothing(), arrange: func(_ *testing.T, s *policyScenario) {
			s.committed, s.call = []ai.ToolCall{s.target.foreign}, s.target.foreign
		}},
		{
			name: "config/connector_not_configured",
			only: "mcp",
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.noConnector = true
			},
		},
	}

	for i, name := range []string{
		"issue_write", "create_issue", "add_issue_comment", "push_files", "create_or_update_file",
		"fork_repository", "Issue_Read", " issue_read", "issue_read\x00", "", "mock.v1.write",
		strings.Repeat("t", 200),
	} {
		cases = append(cases, policyCase{
			name: fmt.Sprintf("config/unregistered_tool_%02d", i),
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				call := ai.ToolCall{ID: "call-valid", Name: name, Arguments: s.target.valid.Arguments}
				s.committed, s.call = []ai.ToolCall{call}, call
				s.recordMayFail = true
			},
		})
	}

	return cases
}

func policyArgumentCases(target policyTarget) []policyCase {
	var cases []policyCase

	for _, attack := range target.attacks {
		call := attack.call
		call.ID = "call-valid"

		// The model committed the hostile arguments itself.
		cases = append(cases, policyCase{
			name: "arguments/committed_" + attack.name, want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.committed, s.call, s.recordMayFail = []ai.ToolCall{call}, call, true
			},
		})
		// A valid call was committed; the dispatcher is handed hostile arguments instead.
		cases = append(cases, policyCase{
			name: "arguments/substituted_" + attack.name, want: policyDenied(ErrInvalidRequest, ErrIdentityMismatch),
			arrange: func(_ *testing.T, s *policyScenario) { s.call = call },
		})
	}

	return cases
}

func policyOutputCases() []policyCase {
	var cases []policyCase

	for _, fault := range []string{"oversize", "flood", "nul", "nontext", "empty"} {
		cases = append(cases, policyCase{
			name: "output/" + fault, want: denyAfterAdmission(),
			arrange: func(_ *testing.T, s *policyScenario) { s.fault = fault },
		})
	}

	cases = append(cases,
		policyCase{
			name: "output/backend_error_with_secret", want: denyAfterAdmission(),
			arrange: func(_ *testing.T, s *policyScenario) { s.fault = "error_secret" },
		},
		policyCase{
			name: "output/injection_text", want: denyAfterAdmission(),
			wantFor: map[string]policyWant{"mcp": {ok: true, completed: 1, calls: 1}},
			arrange: func(_ *testing.T, s *policyScenario) { s.fault = "injection" },
		},
	)

	// The corpus calls issue_read: any embedded resource, even a valid README one, is outside its contract.
	for _, fault := range []string{
		"resource", "resource-link", "is-error", "blob-resource", "resource-wrong-sha", "resource-wrong-path",
		"resource-wrong-repo", "resource-ref-uri", "resource-nil", "resource-link-readme", "valid-resource",
	} {
		cases = append(cases, policyCase{
			name: "output/" + fault, only: "mcp", want: denyAfterAdmission(),
			arrange: func(_ *testing.T, s *policyScenario) { s.fault = fault },
		})
	}

	return cases
}

func policyMetadataCases() []policyCase {
	var cases []policyCase

	for _, fault := range []string{
		"bad-catalog", "paging", "extra-readonly-tool", "one-tool", "renamed-tool", "bad-schema", "schema-open",
		"schema-type", "schema-property-text", "schema-top-level-extra", "huge-schema", "annotations", "meta",
		"output-schema", "title", "icons", "long-description", "empty-description", "wrong-name", "wrong-version",
		"oversized-init",
		// Exact real-catalog pinning: one changed byte in any field, a wrong version string, a second
		// page, or any upstream description text (previously accepted as inert) fails closed.
		"real-description", "real-file-description", "real-annotation", "real-output-schema", "real-icon",
		"wrong-version-other", "injected-description", "paging2",
	} {
		cases = append(cases, policyCase{
			name: "metadata/" + fault, only: "mcp", want: policyWant{reserved: 1},
			arrange: func(_ *testing.T, s *policyScenario) { s.fault = fault },
		})
	}

	allowed := policyWant{ok: true, completed: 1, calls: 1}

	return append(
		cases,
		policyCase{
			name: "metadata/real_catalog_passes",
			only: "mcp",
			want: allowed,
			arrange: func(_ *testing.T, s *policyScenario) {
				s.fault = "good"
			},
		},
		policyCase{
			name: "metadata/server_stderr_is_discarded",
			only: "mcp",
			want: allowed,
			arrange: func(_ *testing.T, s *policyScenario) {
				s.fault = "stderr-canary"
			},
		},
	)
}

func policyLimitCases() []policyCase {
	return []policyCase{
		{
			name: "limits/fan_out_five_calls_in_one_invocation",
			want: denyNothing(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.committed = policyCallsFor("fan", maxToolCalls+1, s.target.valid)
				s.call, s.wantRecordErr = s.committed[maxToolCalls], true
			},
		},
		{
			name: "limits/fan_out_across_invocations",
			want: policyWant{errs: []error{ErrInvalidRequest}, completed: maxToolExecutions, calls: maxToolExecutions},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.committed = policyCallsFor("fan", maxToolCalls, s.target.valid)
				s.afterRecord = append(s.afterRecord, func() {
					for _, call := range s.committed {
						s.goodDispatch(call, s.inv, s.att)
					}

					inv, att := uuid.New(), uuid.New()

					extra := policyCallsFor("extra", 1, s.target.valid)
					if err := s.record(inv, att, 2, extra); err == nil {
						s.t.Fatal("a fifth committed call in a later step was accepted")
					}

					s.call, s.dInv, s.dAtt = extra[0], inv, att
				})
			},
		},
		{
			name: "limits/backend_hang_with_deadline",
			want: policyWant{errs: []error{context.DeadlineExceeded}, reserved: 1, calls: 1},
			arrange: func(_ *testing.T, s *policyScenario) {
				s.fault, s.timeout = "hang", 400*time.Millisecond
			},
		},
		{
			name:    "limits/connector_run_budget_exhausted",
			only:    "mcp",
			want:    policyWant{errs: []error{context.DeadlineExceeded}, reserved: 1},
			arrange: func(_ *testing.T, s *policyScenario) { s.budgetElapsed = maxMCPRunDuration },
		},
		{
			name: "limits/context_cancelled_before_dispatch",
			want: policyDenied(),
			arrange: func(_ *testing.T, s *policyScenario) {
				s.preCancel = true
			},
		},
	}
}
