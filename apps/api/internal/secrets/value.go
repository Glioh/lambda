package secrets

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// Redacted is what every encoding of a Value produces.
const Redacted = "[REDACTED]"

var errRedactedDecode = errors.New("a secret value cannot be decoded")

// Value is a resolved credential. Every string, format, JSON, text, slog and gob encoding
// yields Redacted, and decoding always fails, so a Value cannot be logged, returned over
// HTTP, stored in a row or serialized into a workflow or activity payload. Only Reveal
// exposes the credential, for handing it to the trusted transport that needs it.
type Value struct {
	b []byte
}

// Reveal returns the credential. Pass it straight to the transport that uses it; never log,
// store, return or format the result.
func (v Value) Reveal() string { return string(v.b) }

// Destroy zeroes the Value's bytes. Copies already made by Reveal are not affected.
func (v *Value) Destroy() {
	clear(v.b)
	v.b = nil
}

// String implements fmt.Stringer.
func (Value) String() string { return Redacted }

// GoString implements fmt.GoStringer.
func (Value) GoString() string { return Redacted }

// Format implements fmt.Formatter for every verb and flag.
func (Value) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, Redacted) }

// LogValue implements slog.LogValuer.
func (Value) LogValue() slog.Value { return slog.StringValue(Redacted) }

// MarshalJSON implements json.Marshaler.
func (Value) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (Value) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// GobEncode implements gob.GobEncoder.
func (Value) GobEncode() ([]byte, error) { return []byte(Redacted), nil }

// UnmarshalJSON always fails: a Value only comes from Resolve.
func (*Value) UnmarshalJSON([]byte) error { return errRedactedDecode }

// UnmarshalText always fails: a Value only comes from Resolve.
func (*Value) UnmarshalText([]byte) error { return errRedactedDecode }

// GobDecode always fails: a Value only comes from Resolve.
func (*Value) GobDecode([]byte) error { return errRedactedDecode }
