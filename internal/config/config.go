package config

import (
	"encoding/json"
	"fmt"
	"implementation-tester/internal/protocols"
	"os"
)

type Config struct {
	// URL to send requests for creating uploads to
	URL string `json:"url"`

	// Upload protocol to use
	UploadProtocol protocols.ProtocolName `json:"uploadProtocol"`

	// HTTP version
	HTTPVersion string `json:"httpVersion"`

	// Draft interop version for "Resumable Uploads for HTTP"
	RUFHDraftInteropVersion string `json:"rufhDraftInteropVersion"`
}

// LoadConfig reads configuration from a JSON file at the given path
func LoadConfig(filePath string) (*Config, error) {
	// Read the file
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	// Parse the JSON
	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Validate required fields
	if config.URL == "" {
		return nil, fmt.Errorf("config file must specify a URL")
	}

	if config.UploadProtocol == "" {
		return nil, fmt.Errorf("config file must specify an upload protocol")
	}

	return &config, nil
}
