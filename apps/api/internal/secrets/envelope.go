package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"regexp"

	"github.com/google/uuid"
)

const (
	keyBytes   = 32
	nonceBytes = 12
	tagBytes   = 16
	// wrappedDEKBytes is the DEK wrap: nonce, sealed DEK and its tag.
	wrappedDEKBytes = nonceBytes + keyBytes + tagBytes
	// MaxValueBytes bounds a stored credential.
	MaxValueBytes = 4096

	envelopeMagic   = "LS"
	envelopeVersion = 1
	maxKEKIDBytes   = 32
	// maxEnvelopeBytes is the largest valid encoding; the column check is looser.
	maxEnvelopeBytes = 4 + maxKEKIDBytes + wrappedDEKBytes + nonceBytes + MaxValueBytes + tagBytes
	dekLabel         = "lambda.secret.dek.v1"
	valueLabel       = "lambda.secret.value.v1"
)

var kekIDPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// errEnvelope is the one failure for a malformed, tampered or unopenable envelope.
var errEnvelope = errors.New("secret envelope rejected")

// Keyring holds the key-encryption keys from trusted configuration. The active KEK wraps every
// new DEK; the others are retired and only unwrap until rotation has moved every envelope.
type Keyring struct {
	active string
	keys   map[string]cipher.AEAD
}

// NewKeyring builds a ring from 32-byte KEKs keyed by ID. active must be one of them.
func NewKeyring(active string, keys map[string][]byte) (*Keyring, error) {
	if _, ok := keys[active]; !ok {
		return nil, errors.New("active KEK is not in the ring")
	}

	ring := &Keyring{active: active, keys: make(map[string]cipher.AEAD, len(keys))}

	for id, key := range keys {
		if !kekIDPattern.MatchString(id) || len(key) != keyBytes {
			return nil, errors.New("KEK IDs must match [a-z0-9_-]{1,32} and KEKs must be 32 bytes")
		}

		aead, err := newAEAD(key)
		if err != nil {
			return nil, err
		}

		ring.keys[id] = aead
	}

	return ring, nil
}

// Active returns the ID of the KEK that wraps new DEKs.
func (k *Keyring) Active() string { return k.active }

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	return cipher.NewGCM(block)
}

// binding is everything an envelope is authenticated to besides its KEK.
type binding struct {
	userID, secretID uuid.UUID
	purpose          Purpose
	version          int32
}

// aad length-prefixes every field so no two distinct bindings share an encoding.
func (b binding) aad(label, kekID string) []byte {
	out := make([]byte, 0, 128)

	for _, field := range [][]byte{
		[]byte(label), b.userID[:], b.secretID[:], []byte(b.purpose),
		binary.BigEndian.AppendUint32(nil, uint32(b.version)), //nolint:gosec // Bit pattern only.
		[]byte(kekID),
	} {
		out = binary.BigEndian.AppendUint16(out, uint16(len(field))) //nolint:gosec // Fields are short.
		out = append(out, field...)
	}

	return out
}

// envelope is the decoded stored form. wrappedDEK and sealed both begin with their nonce.
type envelope struct {
	kekID      string
	wrappedDEK []byte
	sealed     []byte
}

// encode writes: "LS", format version, KEK ID length, KEK ID, wrapped DEK, value nonce and
// ciphertext with tag.
func (e envelope) encode() []byte {
	out := make([]byte, 0, 4+len(e.kekID)+len(e.wrappedDEK)+len(e.sealed))
	out = append(out, envelopeMagic...)
	out = append(out, envelopeVersion, byte(len(e.kekID))) //nolint:gosec // KEK IDs are at most 32 bytes.
	out = append(out, e.kekID...)
	out = append(out, e.wrappedDEK...)

	return append(out, e.sealed...)
}

// decodeEnvelope is strict: every accepted input re-encodes to the same bytes.
func decodeEnvelope(data []byte) (envelope, error) {
	if len(data) < 4 || len(data) > maxEnvelopeBytes || string(data[:2]) != envelopeMagic ||
		data[2] != envelopeVersion {
		return envelope{}, errEnvelope
	}

	idLen := int(data[3])
	rest := data[4:]

	if idLen == 0 || idLen > maxKEKIDBytes || len(rest) < idLen+wrappedDEKBytes+nonceBytes+tagBytes+1 {
		return envelope{}, errEnvelope
	}

	kekID := string(rest[:idLen])
	if !kekIDPattern.MatchString(kekID) {
		return envelope{}, errEnvelope
	}

	rest = rest[idLen:]
	if len(rest)-wrappedDEKBytes > nonceBytes+MaxValueBytes+tagBytes {
		return envelope{}, errEnvelope
	}

	return envelope{
		kekID:      kekID,
		wrappedDEK: append([]byte(nil), rest[:wrappedDEKBytes]...),
		sealed:     append([]byte(nil), rest[wrappedDEKBytes:]...),
	}, nil
}

func seal(aead cipher.AEAD, plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, nonceBytes, nonceBytes+len(plaintext)+tagBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}

	return aead.Seal(nonce, nonce, plaintext, aad), nil
}

func open(aead cipher.AEAD, sealed, aad []byte) ([]byte, error) {
	if len(sealed) < nonceBytes+tagBytes {
		return nil, errEnvelope
	}

	plaintext, err := aead.Open(nil, sealed[:nonceBytes], sealed[nonceBytes:], aad)
	if err != nil {
		return nil, errEnvelope
	}

	return plaintext, nil
}

// sealValue encrypts plaintext under a fresh DEK wrapped by the active KEK.
func (k *Keyring) sealValue(b binding, plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 || len(plaintext) > MaxValueBytes {
		return nil, ErrInvalid
	}

	dek := make([]byte, keyBytes)
	defer clear(dek)

	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}

	dekAEAD, err := newAEAD(dek)
	if err != nil {
		return nil, err
	}

	sealed, err := seal(dekAEAD, plaintext, b.aad(valueLabel, ""))
	if err != nil {
		return nil, err
	}

	wrapped, err := seal(k.keys[k.active], dek, b.aad(dekLabel, k.active))
	if err != nil {
		return nil, err
	}

	return envelope{kekID: k.active, wrappedDEK: wrapped, sealed: sealed}.encode(), nil
}

// unwrap decodes data, requires its KEK ID to equal the stored column and opens the DEK.
func (k *Keyring) unwrap(b binding, kekID string, data []byte) (envelope, []byte, error) {
	e, err := decodeEnvelope(data)
	if err != nil || e.kekID != kekID {
		return envelope{}, nil, errEnvelope
	}

	kek, ok := k.keys[e.kekID]
	if !ok {
		return envelope{}, nil, errEnvelope
	}

	dek, err := open(kek, e.wrappedDEK, b.aad(dekLabel, e.kekID))
	if err != nil || len(dek) != keyBytes {
		return envelope{}, nil, errEnvelope
	}

	return e, dek, nil
}

// openValue authenticates and decrypts an envelope stored for b under kekID.
func (k *Keyring) openValue(b binding, kekID string, data []byte) ([]byte, error) {
	e, dek, err := k.unwrap(b, kekID, data)
	if err != nil {
		return nil, err
	}
	defer clear(dek)

	dekAEAD, err := newAEAD(dek)
	if err != nil {
		return nil, errEnvelope
	}

	plaintext, err := open(dekAEAD, e.sealed, b.aad(valueLabel, ""))
	if err != nil || len(plaintext) == 0 || len(plaintext) > MaxValueBytes {
		return nil, errEnvelope
	}

	return plaintext, nil
}

// rewrap moves the DEK under the active KEK. The value ciphertext is unchanged.
func (k *Keyring) rewrap(b binding, kekID string, data []byte) ([]byte, error) {
	e, dek, err := k.unwrap(b, kekID, data)
	if err != nil {
		return nil, err
	}
	defer clear(dek)

	wrapped, err := seal(k.keys[k.active], dek, b.aad(dekLabel, k.active))
	if err != nil {
		return nil, err
	}

	return envelope{kekID: k.active, wrappedDEK: wrapped, sealed: e.sealed}.encode(), nil
}
