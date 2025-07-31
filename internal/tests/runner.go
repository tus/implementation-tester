package tests

import (
	"context"

	"implementation-tester/internal/network"
	"implementation-tester/internal/protocols"
)

// TestRunner manages the execution of test scenarios
type TestRunner struct {
	scenarios []TestScenario
	config    *TestConfig
}

// NewTestRunner creates a new test runner
func NewTestRunner(config *TestConfig) *TestRunner {
	return &TestRunner{
		config: config,
	}
}

// AddScenario adds a test scenario to the runner
func (r *TestRunner) AddScenario(scenario TestScenario) {
	r.scenarios = append(r.scenarios, scenario)
}

// RunAll executes all test scenarios and returns the results
func (r *TestRunner) RunAll(ctx context.Context, proto protocols.Protocol, client *network.HTTPClient) []TestResult {
	var results []TestResult

	for _, scenario := range r.scenarios {
		// Create test context
		testCtx := NewTestContext(scenario.Name, r.config, proto, client)

		// Run the scenario
		scenario.Run(ctx, testCtx)
		results = append(results, testCtx.Result())
	}

	return results
}
