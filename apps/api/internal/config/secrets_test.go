package config

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestLoadSecrets(t *testing.T) {
	k1 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	k2 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	short := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 16))

	for name, tc := range map[string]struct {
		ring, active, want string
		ok                 bool
	}{
		"disabled":          {"", "", "", true},
		"single_implicit":   {"k1:" + k1, "", "k1", true},
		"rotation":          {"k1:" + k1 + ", k2:" + k2, "k2", "k2", true},
		"ambiguous":         {"k1:" + k1 + ",k2:" + k2, "", "", false},
		"unknown_active":    {"k1:" + k1, "k9", "", false},
		"active_no_ring":    {"", "k1", "", false},
		"short_key":         {"k1:" + short, "", "", false},
		"not_base64":        {"k1:not-base64!", "", "", false},
		"duplicate_id":      {"k1:" + k1 + ",k1:" + k2, "k1", "", false},
		"upper_id":          {"K1:" + k1, "", "", false},
		"missing_separator": {"k1" + k1, "", "", false},
		"empty_entry":       {"k1:" + k1 + ",", "", "", false},
	} {
		env := map[string]string{"SECRETS_KEK_RING": tc.ring, "SECRETS_ACTIVE_KEK": tc.active}

		got, err := LoadSecrets(func(key string) string { return env[key] })
		if (err == nil) != tc.ok || (tc.ok && got.ActiveKEK != tc.want) {
			t.Errorf("%s: got=%v err=%v", name, got, err)
		}

		// Neither errors nor formatting may contain key material.
		text := fmt.Sprintf("%v %+v %#v %s", got, got, got, got)
		if err != nil {
			text += err.Error()
		}

		for _, key := range []string{k1, k2, short} {
			if strings.Contains(text, key) || strings.Contains(text, "\x01\x01\x01") {
				t.Errorf("%s: key material in output", name)
			}
		}
	}
}
