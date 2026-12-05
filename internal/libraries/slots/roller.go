package slots

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
)

// Roller is the randomness source for a spin. Intn returns a uniform integer
// in [0, n) for n > 0. Production uses CryptoRoller; tests inject a scripted
// one to force wins, losses and specific reels.
type Roller interface {
	Intn(n int) int
}

// CryptoRoller draws from crypto/rand.
//
// This is gambling-shaped (even with a play currency), so the outcome must not
// be predictable from earlier spins, which a seeded math/rand stream can be.
// crypto/rand.Read never returns an error on supported platforms (Go 1.24+
// documents that it always fills the buffer), so Intn needs no error path.
// Rejection sampling removes modulo bias.
type CryptoRoller struct{}

func (CryptoRoller) Intn(n int) int {
	if n <= 1 {
		return 0
	}
	bound := uint64(n)
	// Largest multiple of bound that fits in uint64; values at or above it
	// would bias the low residues.
	limit := ^uint64(0) - (^uint64(0) % bound)
	var buf [8]byte
	for {
		_, _ = rand.Read(buf[:])
		v := binary.LittleEndian.Uint64(buf[:])
		if v < limit {
			return int(v % bound)
		}
	}
}

// NewSpinID returns a fresh random spin id: 32 hex characters (128 bits) from
// crypto/rand. "slots:" + id is the overlay event's twitch_message_id, well
// inside its VARCHAR(64).
func NewSpinID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// rollWin decides the outcome: a win is exactly 1 in odds. This is the only
// roll that matters; reels are derived afterwards.
func rollWin(r Roller, odds int) bool {
	return r.Intn(odds) == 0
}

// reels returns the cosmetic symbols for an already-decided outcome. A win is
// three identical symbols; a loss is never three identical symbols, so a losing
// spin can't look like a jackpot. Deterministic for a given Roller sequence:
// a win consumes one roll, a loss three (plus one more only when the first
// three happened to match).
func reels(r Roller, win bool) [3]string {
	n := len(Symbols)
	if win {
		s := Symbols[r.Intn(n)]
		return [3]string{s, s, s}
	}
	a, b, c := r.Intn(n), r.Intn(n), r.Intn(n)
	if a == b && b == c {
		// Move the last reel to any other symbol.
		c = (a + 1 + r.Intn(n-1)) % n
	}
	return [3]string{Symbols[a], Symbols[b], Symbols[c]}
}
