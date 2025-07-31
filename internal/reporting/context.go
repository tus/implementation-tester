package reporting

import (
	"sync"
	"time"
)

// TestContext provides a way for tests to report results, warnings, and errors
type TestContext struct {
	Name     string
	start    time.Time
	mu       sync.Mutex
	warnings []string
	errors   []string
	details  map[string]interface{}
	done     bool
}

// NewTestContext creates a new test context
func NewTestContext(name string) *TestContext {
	return &TestContext{
		Name:    name,
		start:   time.Now(),
		details: make(map[string]interface{}),
	}
}

// Warn adds a warning message to the test context
func (t *TestContext) Warn(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.warnings = append(t.warnings, msg)
}

// Error adds an error message to the test context
func (t *TestContext) Error(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errors = append(t.errors, msg)
}

// AddDetail adds a key-value detail to the test context
func (t *TestContext) AddDetail(key string, value interface{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.details[key] = value
}

// Done marks the test as completed
func (t *TestContext) Done() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = true
}

// Result returns the test result based on the current state
func (t *TestContext) Result() TestResult {
	t.mu.Lock()
	defer t.mu.Unlock()

	passed := len(t.errors) == 0 && t.done

	// If Done() was not called, add an error
	if !t.done {
		t.errors = append(t.errors, "test did not call Done()")
		passed = false
	}

	return TestResult{
		Name:     t.Name,
		Passed:   passed,
		Warnings: append([]string{}, t.warnings...),
		Errors:   append([]string{}, t.errors...),
		Details:  t.details,
		Duration: time.Since(t.start),
		Done:     t.done,
	}
}

// TestResult represents the final result of a test
type TestResult struct {
	Name     string
	Passed   bool
	Warnings []string
	Errors   []string
	Details  map[string]interface{}
	Duration time.Duration
	Done     bool
}
