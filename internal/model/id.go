package model

import (
	"crypto/rand"
	"encoding/hex"
)

// NewID returns a random, prefixed identifier.
func NewID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("wasl: crypto/rand unavailable: " + err.Error())
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}
