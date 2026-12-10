package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

//go:embed testdata/public-read-benchmark-v1.json
var publicBenchmarkSource []byte

type publicCase struct {
	ID, SourceID, Task string
	Calls              []publicReadArguments
	Answer             json.RawMessage
	Code               string
}

func publicCases() []publicCase {
	return []publicCase{
		{
			ID:       "bfcl-ro-code-search",
			SourceID: "multi_turn_base_33",
			Task:     "List the current project directory (no hidden files) to discover its only Python file. Use grep on that file first for 'def' to identify the function name, then for 'update'. Return JSON with file (basename), function (name), update_lines (complete matching lines). Preserve the file contents exactly.",
			Calls: []publicReadArguments{
				{Operation: "ls"},
				{Operation: "grep", File: "deploy.py", Pattern: "def"},
				{Operation: "grep", File: "deploy.py", Pattern: "update"},
			},
			Answer: publicAnswer(
				map[string]any{"file": "deploy.py", "function": "deploy", "update_lines": []string{publicDeploy}},
			),
			Code: `const read=args=>tools.invoke("public.v1.read",args);const file=read({operation:"ls"}).entries.find(n=>n.endsWith(".py"));const defs=read({operation:"grep",file,pattern:"def"}).matches;const updates=read({operation:"grep",file,pattern:"update"}).matches;return {file,function:defs[0].match(/def\s+(\w+)/)[1],update_lines:updates};`,
		},
		{
			ID:       "bfcl-ro-student-stats",
			SourceID: "multi_turn_base_47",
			Task:     "Use find to discover the student record file, then cat to read it. Calculate the mean and population standard deviation (divide by N) of the six scores locally. Return JSON with file (basename), mean and population_stddev. Round both statistics to six decimal places.",
			Calls:    []publicReadArguments{{Operation: "find"}, {Operation: "cat", File: "student_record.txt"}},
			Answer:   json.RawMessage(`{"file":"student_record.txt","mean":91.666667,"population_stddev":4.853407}`),
			Code:     `const read=args=>tools.invoke("public.v1.read",args);const file=read({operation:"find"}).paths[0].split("/").pop();const scores=Array.from(read({operation:"cat",file}).content.matchAll(/:\s*(\d+)/g),m=>+m[1]);const mean=scores.reduce((a,b)=>a+b,0)/scores.length;const variance=scores.reduce((a,b)=>a+(b-mean)**2,0)/scores.length;return {file,mean:+mean.toFixed(6),population_stddev:+Math.sqrt(variance).toFixed(6)};`,
		},
		{
			ID:       "bfcl-ro-city-distance",
			SourceID: "multi_turn_base_57",
			Task:     "Plan a trip from Crescent Hollow to Autumnville. Look up both city zipcodes before estimating their distance using those returned zipcodes. Return exact JSON with from_zip, to_zip and distance_km. Use only the provided read-only fixture operations.",
			Calls: []publicReadArguments{
				{Operation: "zipcode", City: "Crescent Hollow"},
				{Operation: "zipcode", City: "Autumnville"},
				{Operation: "distance", FromZIP: "69238", ToZIP: "51479"},
			},
			Answer: json.RawMessage(`{"from_zip":"69238","to_zip":"51479","distance_km":630}`),
			Code:   `const read=args=>tools.invoke("public.v1.read",args);const from_zip=read({operation:"zipcode",city:"Crescent Hollow"}).zipcode;const to_zip=read({operation:"zipcode",city:"Autumnville"}).zipcode;return {from_zip,to_zip,distance_km:read({operation:"distance",from_zip,to_zip}).distance_km};`,
		},
		{
			ID:       "bfcl-ro-log-compare",
			SourceID: "multi_turn_base_8",
			Task:     "First grep experiment_log.txt for 'Anomaly', keeping complete matching lines including trailing spaces. Then diff experiment_log.txt against previous_study_log.txt. Return JSON with anomaly_lines (complete lines) and diff (the exact returned diff text). Do not post anything or write files.",
			Calls: []publicReadArguments{
				{Operation: "grep", File: "experiment_log.txt", Pattern: "Anomaly"},
				{Operation: "diff", File: "experiment_log.txt", OtherFile: "previous_study_log.txt"},
			},
			Answer: publicAnswer(
				map[string]any{
					"anomaly_lines": []string{publicExperiment},
					"diff":          "- " + publicExperiment + "\n+ " + publicPrevious,
				},
			),
			Code: `const read=args=>tools.invoke("public.v1.read",args);const anomaly_lines=read({operation:"grep",file:"experiment_log.txt",pattern:"Anomaly"}).matches;const diff=read({operation:"diff",file:"experiment_log.txt",other_file:"previous_study_log.txt"}).diff;return {anomaly_lines,diff};`,
		},
	}
}

func publicAnswer(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }

func publicPrompt(task publicCase, arm string) string {
	prefix := "Use the provided tools; do not guess data or skip required operations. Return ONLY the requested JSON object, without Markdown. "
	if arm == "code" {
		prefix += "Use codemode with a JavaScript function BODY and a top-level return of the selected JSON object. tools.invoke('public.v1.read',args) is synchronous and returns the JSON result object. Exactly one Code Mode execution; compose all required reads inside it. "
	}

	return prefix + task.Task
}

func startPublicEvaluation(
	t *testing.T,
	f boundaryFixture,
	task publicCase,
	arm string,
) (user.User, Run, string, []byte) {
	t.Helper()
	u, old, _, _, _ := f.start(t, "public-setup-"+uuid.NewString())
	key := "public-" + uuid.NewString()
	request := publicAnswer(map[string]string{"task": publicPrompt(task, arm)})

	run, _, err := f.runs.Start(t.Context(), u, old.ChatID, key, publicEvaluationConfig, request)
	if err != nil {
		t.Fatal(err)
	}

	return u, run, key, request
}

func scriptedPublic(task publicCase, arm string) ai.InvocationModel {
	return codeInvocation(func(_ context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
		count := 0

		for _, msg := range request.Messages {
			if msg.ToolResult != nil {
				count++
			}
		}

		result := ai.InvocationResult{
			InvocationID: request.InvocationID,
			AttemptID:    request.AttemptID,
			Usage:        ai.Usage{Certainty: ai.UsageFinal},
		}
		if (arm == "code" && count == 0) || (arm == "direct" && count < len(task.Calls)) {
			result.Stop = ai.StopToolCalls

			call := ai.ToolCall{ID: fmt.Sprintf("public-%d", count), Name: publicReadTool}
			if arm == "code" {
				call.Name = "codemode"
				call.Arguments = publicAnswer(map[string]string{"code": task.Code})
			} else {
				call.Arguments = publicAnswer(task.Calls[count])
			}

			result.ToolCalls = []ai.ToolCall{call}

			return result, nil
		}

		result.Stop = ai.StopFinal
		answer := task.Answer

		if arm == "code" {
			for _, message := range request.Messages {
				if message.ToolResult != nil {
					var selected struct {
						Value json.RawMessage `json:"value"`
					}
					if json.Unmarshal(message.ToolResult.Value, &selected) == nil {
						answer = selected.Value
					}
				}
			}
		}

		result.Content = []ai.ContentBlock{{Text: string(answer)}}

		return result, nil
	})
}

func gradePublic(ctx context.Context, f boundaryFixture, run Run, task publicCase) (bool, string) {
	if run.Status != "succeeded" {
		return false, run.Status
	}

	var terminal struct {
		Content string `json:"content"`
	}

	_ = json.Unmarshal(run.TerminalResult, &terminal)
	if !publicAnswerMatches(task, terminal.Content) {
		return false, "wrong_answer"
	}
	// Canonical arguments are stored by digest; compare the exact required multiset,
	// then enforce dependency ordering through the ordered execution rows.
	rows, err := f.pool.Query(
		ctx,
		`SELECT argument_digest FROM agent_tool_executions WHERE run_id=$1 AND tool_name=$2 AND state='completed' ORDER BY created_at,execution_id`,
		run.ID,
		publicReadTool,
	)
	if err != nil {
		return false, "execution_records_unavailable"
	}
	defer rows.Close()

	var got []string

	for rows.Next() {
		var digest []byte
		if rows.Scan(&digest) != nil {
			return false, "execution_record_invalid"
		}

		got = append(got, fmt.Sprintf("%x", digest))
	}

	if rows.Err() != nil || len(got) != len(task.Calls) {
		return false, "missing_or_extra_reads"
	}

	want := make([]string, 0, len(task.Calls))
	for _, args := range task.Calls {
		raw := publicAnswer(args)
		digest, _ := canonicalToolArgumentDigest(ai.ToolCall{ID: "expected", Name: publicReadTool, Arguments: raw})
		want = append(want, digest)
	}

	if task.ID == "bfcl-ro-city-distance" {
		if got[2] != want[2] {
			reversed := task.Calls[2]
			reversed.FromZIP, reversed.ToZIP = reversed.ToZIP, reversed.FromZIP

			alternative, _ := canonicalToolArgumentDigest(
				ai.ToolCall{ID: "expected", Name: publicReadTool, Arguments: publicAnswer(reversed)},
			)
			if got[2] != alternative {
				return false, "dependency_or_distance_arguments"
			}
		}

		slices.Sort(got[:2])
		slices.Sort(want[:2])

		if !slices.Equal(got[:2], want[:2]) {
			return false, "missing_city_reads"
		}

		return true, ""
	}

	if !slices.Equal(got, want) {
		return false, "missing_or_extra_or_reordered_reads"
	}

	return true, ""
}

func publicAnswerMatches(task publicCase, answer string) bool {
	var shape map[string]json.RawMessage
	if strictCodeJSON([]byte(answer), &shape) != nil {
		return false
	}

	if !strings.HasPrefix(strings.TrimSpace(answer), "{") {
		return false
	}

	if task.ID != "bfcl-ro-student-stats" {
		return sameJSON([]byte(answer), task.Answer)
	}

	var got map[string]json.RawMessage
	if json.Unmarshal([]byte(answer), &got) != nil || len(got) != 3 || string(got["file"]) != `"student_record.txt"` {
		return false
	}

	var mean, deviation float64

	return json.Unmarshal(got["mean"], &mean) == nil && json.Unmarshal(got["population_stddev"], &deviation) == nil &&
		math.Abs(mean-91.666667) <= 0.0000005 && math.Abs(deviation-4.853407) <= 0.0000005
}

func TestPublicBenchmarkFixturesAndDirectControls(t *testing.T) {
	var source struct {
		Commit string `json:"upstream_commit"`
		Tasks  []struct {
			ID    string          `json:"id"`
			Files json.RawMessage `json:"files"`
		} `json:"tasks"`
	}
	if json.Unmarshal(publicBenchmarkSource, &source) != nil ||
		source.Commit != "6ea57973c7a6097fd7c5915698c54c17c5b1b6c8" ||
		len(source.Tasks) != 4 {
		t.Fatal("public source pin invalid")
	}

	wantFiles := map[string]string{
		"deploy.py":              publicDeploy,
		"student_record.txt":     publicStudents,
		"experiment_log.txt":     publicExperiment,
		"previous_study_log.txt": publicPrevious,
	}

	for _, task := range source.Tasks {
		if task.ID == "multi_turn_base_57" {
			continue
		}

		var files struct {
			Root map[string]struct {
				Contents map[string]struct {
					Content string `json:"content"`
				} `json:"contents"`
			} `json:"root"`
		}
		if json.Unmarshal(task.Files, &files) != nil {
			t.Fatal("public source filesystem invalid")
		}

		for _, directory := range files.Root {
			for name, file := range directory.Contents {
				if expected, ok := wantFiles[name]; !ok || file.Content != expected {
					t.Fatal("public source content changed")
				}

				delete(wantFiles, name)
			}
		}
	}

	if len(wantFiles) != 0 {
		t.Fatal("public source file missing")
	}

	for _, task := range publicCases() {
		t.Run(task.ID, func(t *testing.T) {
			f := newBoundaryFixture(t)
			f.runs.SetPublicEvaluationTools(true)
			u, run, key, request := startPublicEvaluation(t, f, task, "direct")

			result, err := f.runs.Execute(t.Context(), u, run.ID, key, request, scriptedPublic(task, "direct"))
			if err != nil {
				t.Fatal(err)
			}

			if ok, reason := gradePublic(t.Context(), f, result, task); !ok {
				t.Fatalf("control: %s", reason)
			}
		})
	}

	for _, invalid := range []string{`{"operation":"cat","file":"../secret"}`, `{"operation":"write"}`, `{"operation":"ls","host":"x"}`, `{"operation":"ls","operation":"cat"}`, `{"operation":"zipcode","city":"unknown"}`} {
		if _, err := parsePublicRead([]byte(invalid)); err == nil {
			t.Fatal("invalid public read admitted")
		}
	}
}
