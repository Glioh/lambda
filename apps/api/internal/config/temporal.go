package config

import (
	"fmt"
	"net"
	"regexp"
)

var temporalNamespace = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Temporal configures the durable workflow engine and job queue (ADR 0017). It is disabled
// unless Address is set; when disabled, maintenance runs in-process and durable runs are refused.
type Temporal struct {
	// Address is the frontend host:port, for example localhost:7233.
	Address string
	// Namespace defaults to "default".
	Namespace string
	// TaskQueuePrefix separates deployments sharing a namespace; default "lambda".
	TaskQueuePrefix string
}

// Enabled reports whether a Temporal frontend is configured.
func (t Temporal) Enabled() bool { return t.Address != "" }

// LoadTemporal reads TEMPORAL_ADDRESS, TEMPORAL_NAMESPACE and TEMPORAL_TASK_QUEUE_PREFIX.
func LoadTemporal(getenv func(string) string) (Temporal, error) {
	t := Temporal{
		Address: getenv("TEMPORAL_ADDRESS"), Namespace: getenv("TEMPORAL_NAMESPACE"),
		TaskQueuePrefix: getenv("TEMPORAL_TASK_QUEUE_PREFIX"),
	}

	if t.Namespace == "" {
		t.Namespace = "default"
	}

	if t.TaskQueuePrefix == "" {
		t.TaskQueuePrefix = "lambda"
	}

	if !temporalNamespace.MatchString(t.Namespace) {
		return Temporal{}, fmt.Errorf("invalid TEMPORAL_NAMESPACE")
	}

	if !temporalNamespace.MatchString(t.TaskQueuePrefix) {
		return Temporal{}, fmt.Errorf("invalid TEMPORAL_TASK_QUEUE_PREFIX")
	}

	if !t.Enabled() {
		return t, nil
	}

	host, port, err := net.SplitHostPort(t.Address)
	if err != nil || host == "" || port == "" {
		return Temporal{}, fmt.Errorf("invalid TEMPORAL_ADDRESS: use host:port")
	}

	return t, nil
}
