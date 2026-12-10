package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
)

const (
	publicEvaluationConfig = "public-evaluation-v1"
	publicReadTool         = "public.v1.read"
	publicReadSchema       = `{"type":"object","properties":{"operation":{"type":"string","enum":["ls","find","cat","grep","diff","zipcode","distance"]},"file":{"type":"string"},"other_file":{"type":"string"},"pattern":{"type":"string"},"city":{"type":"string"},"from_zip":{"type":"string"},"to_zip":{"type":"string"}},"required":["operation"],"additionalProperties":false}`
)

// These immutable public fixtures are adapted from BFCL at the revision recorded in
// testdata/public-read-benchmark-v1.json. No upstream classes, writes or host file access.
const (
	publicDeploy     = "def deploy():    # update the system    pass# update the database# update the server# final checks"
	publicStudents   = "John: 100 Jane: 95 Alice: 85 Bob: 90 Tom: 88 Olivia: 92"
	publicExperiment = "Observation 1: Normal Observation 2: Anomaly detected Observation 3: Normal Observation 4: Anomaly detected "
	publicPrevious   = "Observation A: Normal Observation B: Normal Observation C: Anomaly detected"
)

// SetPublicEvaluationTools enables only immutable BFCL-derived read-only fixtures.
// Production wiring never calls it. It does not authorize any model/VM expenditure.
func (s *Service) SetPublicEvaluationTools(enabled bool) { s.publicEvaluationTools = enabled }

func publicReadDescriptor() toolDescriptor {
	return toolDescriptor{
		Name:           publicReadTool,
		Version:        "1",
		Description:    "Read fixed public benchmark fixtures. Exact arguments and result keys: ls/find accept only {operation} and return {entries:[basename]} / {paths:[basename]}; cat accepts {operation,file} and returns {content:string}; grep accepts {operation,file,pattern} and returns {matches:[complete line]}; diff accepts {operation,file,other_file} and returns {diff:string}; zipcode accepts {operation,city} and returns {zipcode:string}; distance accepts {operation,from_zip,to_zip} and returns {distance_km:number}. Available files: deploy.py, student_record.txt, experiment_log.txt, previous_study_log.txt; find discovers the student file and ls discovers the Python file. Only named task cities/zipcodes and requested grep patterns are allowed. No extra argument fields, writes or local filesystem/network access.",
		InputSchema:    json.RawMessage(publicReadSchema),
		SchemaDigest:   schemaDigest([]byte(publicReadSchema)),
		OutputContract: "Fixed public JSON: entries/paths/content/matches/diff/zipcode/distance_km, depending on operation.",
		Backend:        "native_public_fixture",
		Capability:     "public.fixture.read",
		Effect:         "read",
		RetryClass:     "safe_read",
		TimeoutMillis:  1000,
		MaxInputBytes:  1024,
		MaxOutputBytes: 4096,
	}
}

type publicReadArguments struct {
	Operation string `json:"operation"`
	File      string `json:"file,omitempty"`
	OtherFile string `json:"other_file,omitempty"`
	Pattern   string `json:"pattern,omitempty"`
	City      string `json:"city,omitempty"`
	FromZIP   string `json:"from_zip,omitempty"`
	ToZIP     string `json:"to_zip,omitempty"`
}

func parsePublicRead(raw []byte) (publicReadArguments, error) {
	var args publicReadArguments
	if len(raw) == 0 || len(raw) > 1024 {
		return args, ErrInvalidRequest
	}

	var shape map[string]json.RawMessage
	if strictCodeJSON(raw, &shape) != nil {
		return args, ErrInvalidRequest
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	if decoder.Decode(&args) != nil || decoder.Decode(new(any)) != io.EOF {
		return args, ErrInvalidRequest
	}

	canonical, _ := json.Marshal(args)
	// Omitted optional fields and duplicate/unknown arguments cannot smuggle extra input.
	if !sameJSON(canonical, raw) {
		return args, ErrInvalidRequest
	}

	if _, err := publicReadValue(args); err != nil {
		return args, err
	}

	return args, nil
}

func publicReadValue(args publicReadArguments) (json.RawMessage, error) {
	allowed := publicReadArguments{Operation: args.Operation}

	var result any

	switch args.Operation {
	case "ls":
		result = map[string]any{"entries": []string{"deploy.py"}}
	case "find":
		result = map[string]any{"paths": []string{"student_record.txt"}}
	case "cat":
		allowed.File = "student_record.txt"
		result = map[string]string{"content": publicStudents}
	case "grep":
		allowed.File = args.File
		allowed.Pattern = args.Pattern
		switch {
		case args.File == "deploy.py" && (args.Pattern == "def" || args.Pattern == "update"):
			result = map[string]any{"matches": []string{publicDeploy}}
		case args.File == "experiment_log.txt" && args.Pattern == "Anomaly":
			result = map[string]any{"matches": []string{publicExperiment}}
		default:
			return nil, ErrInvalidRequest
		}
	case "diff":
		allowed.File = "experiment_log.txt"
		allowed.OtherFile = "previous_study_log.txt"
		result = map[string]string{"diff": "- " + publicExperiment + "\n+ " + publicPrevious}
	case "zipcode":
		allowed.City = args.City
		codes := map[string]string{"Crescent Hollow": "69238", "Autumnville": "51479"}

		zip, ok := codes[args.City]
		if !ok {
			return nil, ErrInvalidRequest
		}

		result = map[string]string{"zipcode": zip}
	case "distance":
		allowed.FromZIP = args.FromZIP
		allowed.ToZIP = args.ToZIP
		if (args.FromZIP != "69238" || args.ToZIP != "51479") && (args.FromZIP != "51479" || args.ToZIP != "69238") {
			return nil, ErrInvalidRequest
		}

		result = map[string]int{"distance_km": 630}
	default:
		return nil, ErrInvalidRequest
	}

	if allowed != args {
		return nil, ErrInvalidRequest
	}

	return json.Marshal(result)
}

func dispatchPublicRead(ctx context.Context, args []byte) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	parsed, err := parsePublicRead(args)
	if err != nil {
		return nil, err
	}

	return publicReadValue(parsed)
}

func validPublicDescriptor(tool toolDescriptor, inputBytes int) bool {
	want := publicReadDescriptor()

	return tool.Name == want.Name && tool.Version == want.Version && tool.Backend == want.Backend &&
		tool.Capability == want.Capability &&
		tool.Effect == want.Effect &&
		tool.RetryClass == want.RetryClass &&
		tool.TimeoutMillis == want.TimeoutMillis &&
		tool.SchemaDigest == want.SchemaDigest &&
		tool.OutputContract == want.OutputContract &&
		tool.MaxInputBytes == want.MaxInputBytes &&
		tool.MaxOutputBytes == want.MaxOutputBytes &&
		inputBytes <= want.MaxInputBytes
}

func publicInvocationTools(arm string) map[string]bool {
	return map[string]bool{publicReadTool: arm == "direct"}
}
