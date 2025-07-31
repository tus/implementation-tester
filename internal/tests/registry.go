package tests

// Registry contains all available test scenarios
type Registry struct {
	scenarios []TestScenario
}

// NewRegistry creates a new test registry
func NewRegistry() *Registry {
	return &Registry{}
}

// AddScenario adds a test scenario to the registry
func (r *Registry) AddScenario(scenario TestScenario) {
	r.scenarios = append(r.scenarios, scenario)
}

// GetAllScenarios returns all registered test scenarios
func (r *Registry) GetAllScenarios() []TestScenario {
	return r.scenarios
}

// GetScenariosByGroup returns test scenarios filtered by group prefix
func (r *Registry) GetScenariosByGroup(groupPrefix string) []TestScenario {
	var filtered []TestScenario
	for _, scenario := range r.scenarios {
		if len(scenario.Name) >= len(groupPrefix) && scenario.Name[:len(groupPrefix)] == groupPrefix {
			filtered = append(filtered, scenario)
		}
	}
	return filtered
}

// GetScenarioByName returns a specific test scenario by name
func (r *Registry) GetScenarioByName(name string) *TestScenario {
	for _, scenario := range r.scenarios {
		if scenario.Name == name {
			return &scenario
		}
	}
	return nil
}
