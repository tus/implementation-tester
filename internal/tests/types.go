package tests

import (
	"net/http"
)

// TestConfig contains configuration for running tests
type TestConfig struct {
	ServerURL      string
	AuthHeaders    http.Header
	DataSeed       int64
	DataSize       int64
	IntegrityCheck string // "download", "checksum", "none"
	HTTPVersion    string // "1.1", "2", "3"
}
