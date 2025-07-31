package tests

import (
	"context"

	"implementation-tester/internal/protocols"
)

// TestScenario represents a single test case
type TestScenario struct {
	Name        string
	Description string
	Protocols   []protocols.ProtocolName
	Run         func(ctx context.Context, t *TestContext)
}
