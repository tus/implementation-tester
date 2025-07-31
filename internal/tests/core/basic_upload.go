package core

import (
	"context"
	"io"
	"math/rand"

	"implementation-tester/internal/protocols"
	"implementation-tester/internal/tests"
)

// GenerateRandomReader returns an io.Reader that produces random data with a given seed and size
func GenerateRandomReader(seed int64, size int64) io.Reader {
	r := rand.New(rand.NewSource(seed))
	pr, pw := io.Pipe()
	go func() {
		buf := make([]byte, 4096)
		var written int64
		for written < size {
			n := int64(len(buf))
			if size-written < n {
				n = size - written
			}
			r.Read(buf[:n])
			pw.Write(buf[:n])
			written += n
		}
		pw.Close()
	}()
	return pr
}

// BasicUploadTest tests basic upload creation functionality
var BasicUploadTest = tests.TestScenario{
	Name:        "core/basic-upload",
	Description: "Verifies that the server accepts a valid upload creation request and returns a valid upload URL.",
	Protocols:   []protocols.ProtocolName{protocols.ProtocolRUFH, protocols.ProtocolTUS},
	Run: func(ctx context.Context, t *tests.TestContext) {
		// Generate random data for upload
		dataReader := GenerateRandomReader(t.Config.DataSeed, t.Config.DataSize)

		// Create upload request
		req := protocols.CreateUploadRequest{
			URL:           t.Config.ServerURL,
			UploadLength:  t.Config.DataSize,
			Content:       dataReader,
			ContentLength: t.Config.DataSize,
		}

		// Perform the upload
		resp, err := t.Protocol.CreateUpload(ctx, req)
		if err != nil {
			t.Error("failed to create upload: " + err.Error())
			t.Done()
			return
		}

		// Check that the server returned a valid upload URL
		if resp.UploadURL == "" {
			t.Error("server did not return upload URL")
			t.Done()
			return
		}

		// Check response status code if available
		if resp.Response != nil && (resp.Response.StatusCode < 200 || resp.Response.StatusCode >= 300) {
			t.Error("unexpected status code: " + string(rune(resp.Response.StatusCode)))
		}

		// Add details for reporting
		t.AddDetail("uploadURL", resp.UploadURL)
		t.AddDetail("dataSize", t.Config.DataSize)
		t.AddDetail("dataSeed", t.Config.DataSeed)

		t.Done()
	},
}
