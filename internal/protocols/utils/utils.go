package utils

import (
	"fmt"
	"net/url"
)

func Is2XX(statusCode int) bool {
	return statusCode >= 200 && statusCode < 300
}

func JoinURL(baseURL, uploadURL string) (string, error) {
	baseURLParsed, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse base URL: %w", err)
	}

	uploadURLParsed, err := url.Parse(uploadURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse upload URL: %w", err)
	}

	return baseURLParsed.ResolveReference(uploadURLParsed).String(), nil
}
