package main

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
)

// newHash returns the digest collector used for the run fingerprint.
func newHash() hashWriter { return hashWriter{h: sha256.New()} }

type hashWriter struct{ h hash.Hash }

func (w hashWriter) Write(p []byte) (int, error) { return w.h.Write(p) }
func (w hashWriter) hex() string                 { return hex.EncodeToString(w.h.Sum(nil)) }

var _ hash.Hash = sha256.New()
