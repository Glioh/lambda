package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var kekID = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// Secrets configures the secrets manager's KEK ring (ADR 0018). It is disabled unless the ring
// is set.
type Secrets struct {
	// ActiveKEK names the KEK that wraps new DEKs.
	ActiveKEK string
	// KEKs are trusted 32-byte keys by ID. They must never be logged, returned or stored.
	KEKs map[string][]byte
}

// Enabled reports whether a ring is configured.
func (s Secrets) Enabled() bool { return len(s.KEKs) > 0 }

// String keeps the keys out of accidental %v output of a Config.
func (s Secrets) String() string {
	return fmt.Sprintf("Secrets{enabled:%t active:%q keys:%d}", s.Enabled(), s.ActiveKEK, len(s.KEKs))
}

// GoString mirrors String for %#v.
func (s Secrets) GoString() string { return s.String() }

// LoadSecrets reads SECRETS_KEK_RING, a comma-separated list of id:base64 (standard encoding,
// 32 decoded bytes), and SECRETS_ACTIVE_KEK, which must name one of them. A one-entry ring may
// omit SECRETS_ACTIVE_KEK.
func LoadSecrets(getenv func(string) string) (Secrets, error) {
	ring, active := getenv("SECRETS_KEK_RING"), getenv("SECRETS_ACTIVE_KEK")
	if ring == "" {
		if active != "" {
			return Secrets{}, errors.New("SECRETS_ACTIVE_KEK requires SECRETS_KEK_RING")
		}

		return Secrets{}, nil
	}

	keys := make(map[string][]byte)

	for entry := range strings.SplitSeq(ring, ",") {
		id, encoded, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok || !kekID.MatchString(id) || keys[id] != nil {
			return Secrets{}, errors.New("invalid SECRETS_KEK_RING: use unique id:base64 entries, ids [a-z0-9_-]{1,32}")
		}

		key, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(key) != 32 {
			return Secrets{}, fmt.Errorf("invalid SECRETS_KEK_RING: key %q must be 32 base64-encoded bytes", id)
		}

		keys[id] = key
	}

	if active == "" && len(keys) == 1 {
		for id := range keys {
			active = id
		}
	}

	if keys[active] == nil {
		return Secrets{}, errors.New("SECRETS_ACTIVE_KEK must name a key in SECRETS_KEK_RING")
	}

	return Secrets{ActiveKEK: active, KEKs: keys}, nil
}
