package secrets

import (
	"bytes"
	"crypto/rand"
	"testing"

	"github.com/google/uuid"
	"pgregory.net/rapid"
)

func testRing(tb testing.TB, active string, ids ...string) *Keyring {
	tb.Helper()

	keys := make(map[string][]byte, len(ids))

	for _, id := range ids {
		key := make([]byte, keyBytes)
		if _, err := rand.Read(key); err != nil {
			tb.Fatal(err)
		}

		keys[id] = key
	}

	ring, err := NewKeyring(active, keys)
	if err != nil {
		tb.Fatal(err)
	}

	return ring
}

func drawBinding(rt *rapid.T) binding {
	return binding{
		userID:   uuid.UUID(rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(rt, "user")),
		secretID: uuid.UUID(rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(rt, "secret")),
		purpose:  PurposeGitHubMCP,
		version:  rapid.Int32Range(1, 1<<30).Draw(rt, "version"),
	}
}

func drawValue(rt *rapid.T) []byte {
	return rapid.SliceOfN(rapid.Byte(), 1, MaxValueBytes).Draw(rt, "value")
}

// Rule: an envelope opens to exactly what was sealed, both before and after a rewrap to another
// KEK, and the encoding round-trips through the decoder.
func TestEnvelopeRoundTrip(t *testing.T) {
	ring := testRing(t, "k1", "k1", "k2")
	rotated := &Keyring{active: "k2", keys: ring.keys}

	rapid.Check(t, func(rt *rapid.T) {
		b, value := drawBinding(rt), drawValue(rt)

		sealed, err := ring.sealValue(b, value)
		if err != nil {
			rt.Fatal(err)
		}

		decoded, err := decodeEnvelope(sealed)
		if err != nil || !bytes.Equal(decoded.encode(), sealed) {
			rt.Fatalf("decode/encode mismatch: %v", err)
		}

		opened, err := ring.openValue(b, "k1", sealed)
		if err != nil || !bytes.Equal(opened, value) {
			rt.Fatalf("open: %v", err)
		}

		moved, err := rotated.rewrap(b, "k1", sealed)
		if err != nil {
			rt.Fatal(err)
		}

		opened, err = rotated.openValue(b, "k2", moved)
		if err != nil || !bytes.Equal(opened, value) {
			rt.Fatalf("open after rewrap: %v", err)
		}

		// The rewrap moved only the DEK; the value ciphertext is byte-identical.
		after, _ := decodeEnvelope(moved)
		if !bytes.Equal(after.sealed, decoded.sealed) || after.kekID != "k2" {
			rt.Fatal("rewrap changed the value ciphertext or kept the old KEK")
		}
	})
}

// Rule: changing any bound field, the stored KEK ID, or any single envelope byte fails closed.
func TestEnvelopeTamperFailsClosed(t *testing.T) {
	ring := testRing(t, "k1", "k1", "k2")

	rapid.Check(t, func(rt *rapid.T) {
		b, value := drawBinding(rt), drawValue(rt)

		sealed, err := ring.sealValue(b, value)
		if err != nil {
			rt.Fatal(err)
		}

		other := b

		switch rapid.IntRange(0, 3).Draw(rt, "field") {
		case 0:
			other.userID[rapid.IntRange(0, 15).Draw(rt, "i")] ^= 1
		case 1:
			other.secretID[rapid.IntRange(0, 15).Draw(rt, "i")] ^= 1
		case 2:
			other.version++
		case 3:
			other.purpose = "other"
		}

		if _, err := ring.openValue(other, "k1", sealed); err == nil {
			rt.Fatal("opened under a different binding")
		}

		if _, err := ring.openValue(b, "k2", sealed); err == nil {
			rt.Fatal("opened with a mismatched stored KEK ID")
		}

		tampered := append([]byte(nil), sealed...)
		i := rapid.IntRange(0, len(tampered)-1).Draw(rt, "byte")
		tampered[i] ^= rapid.ByteRange(1, 255).Draw(rt, "mask")

		if opened, err := ring.openValue(b, "k1", tampered); err == nil {
			rt.Fatalf("opened a tampered envelope (byte %d) to %d bytes", i, len(opened))
		}

		// Relabelling the envelope's KEK ID (to another key in the ring) must fail too.
		relabelled := append([]byte(nil), sealed...)
		copy(relabelled[4:6], "k2")

		if _, err := ring.openValue(b, "k2", relabelled); err == nil {
			rt.Fatal("opened an envelope relabelled to another KEK")
		}

		if _, err := ring.rewrap(other, "k1", sealed); err == nil {
			rt.Fatal("rewrapped under a different binding")
		}
	})
}

func TestKeyringRejectsBadKeys(t *testing.T) {
	good := make([]byte, keyBytes)

	for name, tc := range map[string]struct {
		active string
		keys   map[string][]byte
	}{
		"missing_active": {"k2", map[string][]byte{"k1": good}},
		"short_key":      {"k1", map[string][]byte{"k1": good[:16]}},
		"bad_id":         {"K1", map[string][]byte{"K1": good}},
		"long_id":        {"k", map[string][]byte{"k": good, string(bytes.Repeat([]byte("a"), 33)): good}},
		"empty":          {"", nil},
	} {
		if ring, err := NewKeyring(tc.active, tc.keys); err == nil || ring != nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzDecodeEnvelope(f *testing.F) {
	ring := testRing(f, "k1", "k1")
	b := binding{uuid.New(), uuid.New(), PurposeGitHubMCP, 1}

	sealed, err := ring.sealValue(b, []byte("ghp_fuzz_seed"))
	if err != nil {
		f.Fatal(err)
	}

	f.Add(sealed)
	f.Add([]byte{})
	f.Add([]byte("LS"))
	f.Add([]byte("LS\x01\x00"))
	f.Add(append([]byte("LS\x02"), sealed[3:]...))
	f.Add(sealed[:len(sealed)-1])

	f.Fuzz(func(t *testing.T, data []byte) {
		e, err := decodeEnvelope(data)
		if err != nil {
			return
		}

		// Accepted inputs follow the format rules and are canonical.
		if !bytes.Equal(e.encode(), data) {
			t.Fatal("accepted input does not re-encode to itself")
		}

		if !kekIDPattern.MatchString(e.kekID) || len(e.wrappedDEK) != wrappedDEKBytes ||
			len(e.sealed) <= nonceBytes+tagBytes || len(e.sealed) > nonceBytes+MaxValueBytes+tagBytes {
			t.Fatalf("accepted out-of-format envelope: kek=%q wrapped=%d sealed=%d",
				e.kekID, len(e.wrappedDEK), len(e.sealed))
		}

		// Nothing but the genuine envelope opens under the binding.
		if opened, err := ring.openValue(b, e.kekID, data); err == nil &&
			(!bytes.Equal(data, sealed) || string(opened) != "ghp_fuzz_seed") {
			t.Fatal("a forged envelope opened")
		}
	})
}

// The crypto-only benchmarks separate envelope cost from PostgreSQL round trips.

func BenchmarkSealValue(b *testing.B) {
	ring := testRing(b, "k1", "k1")
	bound := binding{uuid.New(), uuid.New(), PurposeGitHubMCP, 1}
	value := bytes.Repeat([]byte("a"), 93) // fine-grained GitHub token length

	for b.Loop() {
		if _, err := ring.sealValue(bound, value); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkOpenValue(b *testing.B) {
	ring := testRing(b, "k1", "k1")
	bound := binding{uuid.New(), uuid.New(), PurposeGitHubMCP, 1}

	sealed, err := ring.sealValue(bound, bytes.Repeat([]byte("a"), 93))
	if err != nil {
		b.Fatal(err)
	}

	for b.Loop() {
		if _, err := ring.openValue(bound, "k1", sealed); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRewrap(b *testing.B) {
	ring := testRing(b, "k1", "k1", "k2")
	rotated := &Keyring{active: "k2", keys: ring.keys}
	bound := binding{uuid.New(), uuid.New(), PurposeGitHubMCP, 1}

	sealed, err := ring.sealValue(bound, bytes.Repeat([]byte("a"), 93))
	if err != nil {
		b.Fatal(err)
	}

	for b.Loop() {
		if _, err := rotated.rewrap(bound, "k1", sealed); err != nil {
			b.Fatal(err)
		}
	}
}
