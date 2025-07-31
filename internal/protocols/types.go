package protocols

import (
	"context"
	"io"
	"net/http"

	"implementation-tester/internal/network"
)

// ProtocolName defines supported protocols as strings
type ProtocolName string

const (
	ProtocolRUFH ProtocolName = "rufh" // Resumable Uploads for HTTP (IETF draft)
	ProtocolTUS  ProtocolName = "tus"  // TUS Resumable Upload Protocol
)

func (p ProtocolName) String() string {
	return string(p)
}

// Protocol defines the interface for resumable upload protocols
type Protocol interface {
	// Core operations
	CreateUpload(ctx context.Context, req CreateUploadRequest) (CreateUploadResponse, error)
	AppendToUpload(ctx context.Context, req AppendToUploadRequest) (AppendToUploadResponse, error)
	RetrieveOffset(ctx context.Context, req RetrieveOffsetRequest) (RetrieveOffsetResponse, error)
	CancelUpload(ctx context.Context, req CancelUploadRequest) (CancelUploadResponse, error)
}

// CreateUploadRequest represents a request to create a new upload
type CreateUploadRequest struct {
	// URL to send the request to.
	URL string

	// UploadLength is the total length of the representation that will be uploaded.
	// Use -1 if the length is unknown.
	UploadLength int64

	// Content provides representation data that will be uploaded in the initial request.
	Content io.Reader

	// ContentLength is the value of Content-Length header in the request.
	// Use -1 to exclude the header.
	ContentLength int64

	RequestOptions *network.RequestOptions
}

// CreateUploadResponse represents the response from creating an upload
type CreateUploadResponse struct {
	UploadURL string
	Response  *http.Response
}

// AppendToUploadRequest represents a request to resume an upload
type AppendToUploadRequest struct {
	UploadURL      string
	Offset         int64
	Body           io.Reader
	RequestOptions *network.RequestOptions
}

// AppendToUploadResponse represents the response from resuming an upload
type AppendToUploadResponse struct {
	Response *http.Response
}

// RetrieveOffsetRequest represents a request to retrieve the current offset
type RetrieveOffsetRequest struct {
	UploadURL      string
	RequestOptions *network.RequestOptions
}

// RetrieveOffsetResponse represents the response from retrieving the offset
type RetrieveOffsetResponse struct {
	Offset   int64
	Response *http.Response
}

// CancelUploadRequest represents a request to cancel an upload
type CancelUploadRequest struct {
	UploadURL      string
	RequestOptions *network.RequestOptions
}

// CancelUploadResponse represents the response from cancelling an upload
type CancelUploadResponse struct {
	Response *http.Response
}
