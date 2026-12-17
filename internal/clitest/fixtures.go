package clitest

import (
	"crypto/rand"
	"crypto/rsa"
	"sync"
	"testing"

	"github.com/jystringfellow/metronome/internal/store"
)

// OpenFixtureSQLite opens a store that lives only as long as the test process, so commits skip the fsync
// that only power-loss durability needs.
func OpenFixtureSQLite(t *testing.T, path string) (*store.SQLite, error) {
	return store.OpenSQLite(t.Context(), path+"?_pragma=synchronous(OFF)")
}

var AppKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })
