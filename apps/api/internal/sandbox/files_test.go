package sandbox_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/sandbox"
)

func TestConfinePath(t *testing.T) {
	good := map[string]string{
		"a.txt":       sandbox.OutputRoot + "/a.txt",
		"dir/b.csv":   sandbox.OutputRoot + "/dir/b.csv",
		"naïve/ü.txt": sandbox.OutputRoot + "/naïve/ü.txt",
		"a b.txt":     sandbox.OutputRoot + "/a b.txt",
	}

	for rel, want := range good {
		if got, err := sandbox.ConfinePath(sandbox.OutputRoot, rel); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", rel, got, err, want)
		}
	}

	for _, rel := range []string{
		"", "/", "/etc/passwd", "..", "../x", "a/../x", "a/..", "./a", "a/./b", "a//b", "a/", "%2e%2e/x", "a%2fb",
		`a\b`, "a\x00b", "a\nb", "a\x7fb", "\xff\xfe", strings.Repeat("a", 256), strings.Repeat("x/", 9) + "y",
		strings.Repeat("a/", 300),
	} {
		if got, err := sandbox.ConfinePath(sandbox.OutputRoot, rel); !errors.Is(err, sandbox.ErrInvalidPath) {
			t.Errorf("%q accepted as %q", rel, got)
		}
	}
}
