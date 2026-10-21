// Package idgen generates lexicographically sortable unique identifiers (ULIDs).
package idgen

import (
	"crypto/rand"
	"encoding/binary"
	"time"
)

// Crockford base32 alphabet as used by the ULID spec.
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// Len is the length of an encoded ID.
const Len = 26

// New returns a ULID for the current time: a 48-bit millisecond timestamp
// followed by 80 random bits, encoded as 26 Crockford base32 characters.
// IDs sort by creation time at millisecond granularity.
func New() string { return NewAt(time.Now()) }

// NewAt returns a ULID for the given time.
func NewAt(t time.Time) string {
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(max(t.UnixMilli(), 0)))
	var b [16]byte
	copy(b[:6], ts[2:])     // 48-bit timestamp
	_, _ = rand.Read(b[6:]) // crypto/rand.Read never fails (it aborts the program instead)
	return encode(b)
}

// Valid reports whether s is a well-formed ID.
func Valid(s string) bool {
	if len(s) != Len || s[0] > '7' { // the top two of the 130 encoded bits are always zero
		return false
	}
	for i := range len(s) {
		if decodeChar(s[i]) < 0 {
			return false
		}
	}
	return true
}

// encode emits the 128-bit big-endian value as 26 base32 digits (130 bits,
// the two most significant bits being zero).
func encode(b [16]byte) string {
	var out [Len]byte
	for i := Len - 1; i >= 0; i-- {
		out[i] = alphabet[b[15]&31]
		shiftRight5(&b)
	}
	return string(out[:])
}

func shiftRight5(b *[16]byte) {
	var carry byte
	for i := range b {
		v := b[i]
		b[i] = v>>5 | carry
		carry = v << 3
	}
}

func decodeChar(c byte) int {
	for i := range len(alphabet) {
		if alphabet[i] == c {
			return i
		}
	}
	return -1
}
