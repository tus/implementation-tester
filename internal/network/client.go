package network

import (
	"net/http"
	"time"
)

// HTTPVersion specifies which HTTP version to use
type HTTPVersion string

const (
	HTTPVersion1_1 HTTPVersion = "1.1"
	HTTPVersion2   HTTPVersion = "2"
	HTTPVersion3   HTTPVersion = "3"
)

// ClientOptions contains options for creating an HTTP client
type ClientOptions struct {
	// HTTPVersion specifies which HTTP version to use
	HTTPVersion HTTPVersion
}

// RequestOptions contains options for influencing HTTP requests during testing
type RequestOptions struct {
	// ConnectionReset is a channel that, when closed, causes the connection to be reset
	ConnectionReset chan struct{}
}

// HTTPClient wraps Go's http.Client with testing capabilities
type HTTPClient struct {
	client *http.Client
}

// NewHTTPClient creates a new HTTP client wrapper
func NewHTTPClient(opts *ClientOptions) *HTTPClient {
	client := &http.Client{
		Timeout: 30 * time.Second, // Default timeout
	}

	// Configure HTTP version if specified
	if opts != nil && opts.HTTPVersion != "" {
		// TODO: Configure transport based on HTTP version
		// For now, this is a placeholder for future implementation
		switch opts.HTTPVersion {
		case HTTPVersion1_1:
			// Default HTTP/1.1 (no special configuration needed)
		case HTTPVersion2:
			// TODO: Configure HTTP/2 transport
		case HTTPVersion3:
			// TODO: Configure HTTP/3 transport using go-quic
		}
	}

	return &HTTPClient{
		client: client,
	}
}

// Do performs an HTTP request with optional failure injection
func (c *HTTPClient) Do(req *http.Request, opts *RequestOptions) (*http.Response, error) {
	if opts == nil {
		return c.client.Do(req)
	}

	// If we have a connection reset channel, set up monitoring
	if opts.ConnectionReset != nil {
		go c.monitorConnectionReset(req, opts.ConnectionReset)
	}

	return c.client.Do(req)
}

// monitorConnectionReset monitors the reset channel and closes the connection when triggered
func (c *HTTPClient) monitorConnectionReset(req *http.Request, resetChan chan struct{}) {
	select {
	case <-resetChan:
		// Close the underlying connection
		if req.Body != nil {
			req.Body.Close()
		}
		// Note: This is a simplified approach. In practice, you might need to
		// access the underlying transport to force-close the connection.
	case <-req.Context().Done():
		// Request was cancelled normally
	}
}
