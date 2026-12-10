package secrets

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const valueCanary = "ghp_value_canary_do_not_leak"

// activityInput mimics a workflow or activity argument: Temporal's default converter encodes
// such structs as JSON, so a Value inside one must serialize only the redaction marker.
type activityInput struct {
	RunID string `json:"runId"`
	Token Value  `json:"token"`
	Ptr   *Value `json:"ptr"`
}

type xmlHolder struct {
	XMLName xml.Name `xml:"holder"`
	Token   Value    `xml:"token,attr"`
	Body    Value    `xml:"body"`
}

func TestValueRedactsEveryEncoding(t *testing.T) {
	v := Value{b: []byte(valueCanary)}
	input := activityInput{RunID: "run", Token: v, Ptr: &v}

	var outputs []string

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10.3s", "%T %v"} {
		outputs = append(outputs, fmt.Sprintf(verb, v), fmt.Sprintf(verb, &v), fmt.Sprintf(verb, input))
	}

	outputs = append(outputs, fmt.Sprint(v, &v), fmt.Sprintln(v, &v, input), v.String(), v.GoString())

	for _, value := range []any{v, &v, input, map[string]Value{"k": v}, []Value{v}} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}

		outputs = append(outputs, string(encoded))
	}

	text, _ := v.MarshalText()
	outputs = append(outputs, string(text))

	xmlText, err := xml.Marshal(xmlHolder{Token: v, Body: v})
	if err != nil {
		t.Fatal(err)
	}

	outputs = append(outputs, string(xmlText))

	var gobBuf bytes.Buffer
	if err := gob.NewEncoder(&gobBuf).Encode(input); err != nil {
		t.Fatal(err)
	}

	outputs = append(outputs, gobBuf.String())

	var logs bytes.Buffer

	for _, handler := range []slog.Handler{slog.NewJSONHandler(&logs, nil), slog.NewTextHandler(&logs, nil)} {
		logger := slog.New(handler)
		logger.Info("resolved", "token", v, "ptr", &v, "input", input, "group", slog.GroupValue(slog.Any("v", v)))
	}

	outputs = append(outputs, logs.String())

	for i, out := range outputs {
		if strings.Contains(out, valueCanary) || strings.Contains(out, fmt.Sprintf("%x", valueCanary)) {
			t.Errorf("output %d leaks the value: %q", i, out)
		}
	}

	encoded, _ := json.Marshal(input)
	if !strings.Contains(string(encoded), `"token":"`+Redacted+`"`) {
		t.Errorf("JSON payload lacks the redaction marker: %s", encoded)
	}

	if v.Reveal() != valueCanary {
		t.Fatal("Reveal lost the value")
	}
}

func TestValueCannotBeDecoded(t *testing.T) {
	var input activityInput
	if err := json.Unmarshal([]byte(`{"runId":"r","token":"ghp_forged"}`), &input); err == nil {
		t.Fatal("decoded a Value from JSON")
	}

	var v Value
	if !errors.Is(v.UnmarshalText([]byte("x")), errRedactedDecode) || !errors.Is(v.GobDecode(nil), errRedactedDecode) {
		t.Fatal("decoded a Value from text or gob")
	}
}

func TestValueDestroy(t *testing.T) {
	backing := []byte(valueCanary)
	v := Value{b: backing}
	v.Destroy()

	if v.Reveal() != "" || !bytes.Equal(backing, make([]byte, len(valueCanary))) {
		t.Fatal("Destroy left the value readable")
	}
}
