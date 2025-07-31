package main

import (
	"context"
	"fmt"

	netclient "implementation-tester/internal/network"
	"implementation-tester/internal/protocols"
	"implementation-tester/internal/protocols/rufh"
	"implementation-tester/internal/tests"
	"implementation-tester/internal/tests/core"
	networktests "implementation-tester/internal/tests/network"
)

func main() {
	fmt.Println("Implementation Tester - Resumable Upload Protocol Compliance Testing")

	// Example configuration
	config := &tests.TestConfig{
		ServerURL:      "https://tusd.tusdemo.net/files",
		DataSeed:       12345,
		DataSize:       1024,
		IntegrityCheck: "none",
		HTTPVersion:    "1.1",
	}

	// Create HTTP client
	clientOpts := &netclient.ClientOptions{
		HTTPVersion: netclient.HTTPVersion1_1,
	}
	httpClient := netclient.NewHTTPClient(clientOpts)

	// Create test registry and add scenarios
	registry := tests.NewRegistry()
	registry.AddScenario(core.BasicUploadTest)
	registry.AddScenario(networktests.ConnectionResetTest)

	protocol := rufh.Protocol{
		DraftInteropVersion: "6",
		HTTPClient:          httpClient,
	}

	// Example: Test with RUFH protocol
	fmt.Println("\n=== Testing RUFH Protocol ===")
	testWithProtocol(protocol, "rufh", config, httpClient, registry)

	// Example: Test with TUS protocol
	// fmt.Println("\n=== Testing TUS Protocol ===")
	// testWithProtocol(tus.New(), "tus", config, httpClient, registry)

	fmt.Println("\nTesting complete!")
}

func testWithProtocol(proto protocols.Protocol, protocolName string, config *tests.TestConfig, client *netclient.HTTPClient, registry *tests.Registry) {
	ctx := context.Background()

	// Create test runner
	runner := tests.NewTestRunner(config)

	// Add all scenarios to the runner
	for _, scenario := range registry.GetAllScenarios() {
		runner.AddScenario(scenario)
	}

	// Run all tests
	results := runner.RunAll(ctx, proto, client)

	// Print results
	for _, result := range results {
		fmt.Printf("  %s: ", result.Name)
		if result.Passed {
			fmt.Printf("PASS")
		} else {
			fmt.Printf("FAIL")
		}
		fmt.Printf(" (%v)\n", result.Duration)

		if len(result.Errors) > 0 {
			for _, err := range result.Errors {
				fmt.Printf("    Error: %s\n", err)
			}
		}

		if len(result.Warnings) > 0 {
			for _, warn := range result.Warnings {
				fmt.Printf("    Warning: %s\n", warn)
			}
		}
	}
}
