package rufh

import (
	"context"
	"fmt"
	"net/http"

	"implementation-tester/internal/network"
	"implementation-tester/internal/protocols"
	"implementation-tester/internal/protocols/utils"

	"github.com/dunglas/httpsfv"
)

// CreateUploadRequestRUFH wraps the generic request with RUFH-specific options
type CreateUploadRequestRUFH struct {
	protocols.CreateUploadRequest
	// Add RUFH-specific fields here
	RUFHOption string
}

type CreateUploadResponseRUFH struct {
	protocols.CreateUploadResponse
	// Add RUFH-specific fields here
}

type Protocol struct {
	HTTPClient *network.HTTPClient

	DraftInteropVersion string
}

func (r Protocol) addDraftInteropVersion(httpReq *http.Request) {
	if r.DraftInteropVersion != "" {
		httpReq.Header.Set("Upload-Draft-Interop-Version", r.DraftInteropVersion)
	}
}

// Generic interface method delegates to protocol-specific method
func (r Protocol) CreateUpload(ctx context.Context, req protocols.CreateUploadRequest) (protocols.CreateUploadResponse, error) {
	rufhReq := CreateUploadRequestRUFH{CreateUploadRequest: req}
	resp, err := r.CreateUploadRUFH(ctx, rufhReq)
	if err != nil {
		return protocols.CreateUploadResponse{}, err
	}
	return resp.CreateUploadResponse, nil
}

func (r Protocol) CreateUploadRUFH(ctx context.Context, req CreateUploadRequestRUFH) (CreateUploadResponseRUFH, error) {
	httpReq, err := http.NewRequestWithContext(ctx, "POST", req.CreateUploadRequest.URL, req.CreateUploadRequest.Content)
	if err != nil {
		return CreateUploadResponseRUFH{}, fmt.Errorf("rufh: failed to create HTTP request: %w", err)
	}

	r.addDraftInteropVersion(httpReq)

	// Set Content-Length if provided
	if req.CreateUploadRequest.ContentLength > -1 && req.CreateUploadRequest.ContentLength != 0 {
		httpReq.ContentLength = req.CreateUploadRequest.ContentLength
	}

	// Set Upload-Length if provided
	if req.CreateUploadRequest.UploadLength > -1 {
		v, err := httpsfv.Marshal(httpsfv.NewItem(req.CreateUploadRequest.UploadLength))
		if err != nil {
			return CreateUploadResponseRUFH{}, fmt.Errorf("rufh: failed to marshal Upload-Length: %w", err)
		}
		httpReq.Header.Set("Upload-Length", string(v))
	}

	resp, err := r.HTTPClient.Do(httpReq, req.CreateUploadRequest.RequestOptions)
	if err != nil {
		return CreateUploadResponseRUFH{}, fmt.Errorf("rufh: HTTP request failed: %w", err)
	}
	defer resp.Body.Close()

	if !utils.Is2XX(resp.StatusCode) {
		return CreateUploadResponseRUFH{}, fmt.Errorf("rufh: HTTP request failed with status code %d", resp.StatusCode)
	}

	uploadURL := resp.Header.Get("Location")
	if uploadURL == "" {
		return CreateUploadResponseRUFH{}, fmt.Errorf("rufh: creation response is missing Location header")
	}

	// Join upload URL with base URL
	uploadURL, err = utils.JoinURL(req.CreateUploadRequest.URL, uploadURL)
	if err != nil {
		return CreateUploadResponseRUFH{}, fmt.Errorf("rufh: failed to join upload URL with base URL: %w", err)
	}

	rufhResp := CreateUploadResponseRUFH{
		CreateUploadResponse: protocols.CreateUploadResponse{
			UploadURL: uploadURL,
			Response:  resp,
		},
	}

	return rufhResp, nil
}

func (r Protocol) AppendToUpload(ctx context.Context, req protocols.AppendToUploadRequest) (protocols.AppendToUploadResponse, error) {
	// TODO: Implement generic resume logic
	return protocols.AppendToUploadResponse{}, nil
}

func (r Protocol) RetrieveOffset(ctx context.Context, req protocols.RetrieveOffsetRequest) (protocols.RetrieveOffsetResponse, error) {
	// TODO: Implement offset retrieval
	return protocols.RetrieveOffsetResponse{}, nil
}

func (r Protocol) CancelUpload(ctx context.Context, req protocols.CancelUploadRequest) (protocols.CancelUploadResponse, error) {
	// TODO: Implement upload cancellation
	return protocols.CancelUploadResponse{}, nil
}
