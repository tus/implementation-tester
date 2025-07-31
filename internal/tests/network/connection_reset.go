package network

import (
	"context"
	"io"
	"math/rand"
	"time"

	"implementation-tester/internal/network"
	"implementation-tester/internal/protocols"
	"implementation-tester/internal/tests"
)

// ConnectionResetTest tests upload behavior when connection is reset during transfer
var ConnectionResetTest = tests.TestScenario{
	Name:        "network/connection-reset",
	Description: "Tests that the server handles connection resets gracefully during upload.",
	Protocols:   []protocols.ProtocolName{protocols.ProtocolRUFH, protocols.ProtocolTUS},
	Run: func(ctx context.Context, t *tests.TestContext) {
		// Generate random data for upload
		dataReader := GenerateRandomReader(t.Config.DataSeed, t.Config.DataSize)

		// Create a channel for triggering connection reset
		resetChan := make(chan struct{})

		// Create upload request with connection reset option
		req := protocols.CreateUploadRequest{
			URL:           t.Config.ServerURL,
			UploadLength:  t.Config.DataSize,
			Content:       dataReader,
			ContentLength: t.Config.DataSize,
			RequestOptions: &network.RequestOptions{
				ConnectionReset: resetChan,
			},
		}

		// Start the upload in a goroutine
		uploadDone := make(chan error, 1)
		go func() {
			_, err := t.Protocol.CreateUpload(ctx, req)
			uploadDone <- err
		}()

		// Wait a bit, then trigger connection reset
		time.Sleep(500 * time.Millisecond)
		close(resetChan)

		// Wait for upload to complete (should fail due to reset)
		select {
		case err := <-uploadDone:
			if err == nil {
				t.Warn("upload completed successfully despite connection reset - this might be expected behavior")
			} else {
				t.AddDetail("expectedError", err.Error())
			}
		case <-time.After(10 * time.Second):
			t.Error("upload did not complete within timeout after connection reset")
		}

		// Add details for reporting
		t.AddDetail("dataSize", t.Config.DataSize)
		t.AddDetail("resetDelay", "500ms")

		t.Done()
	},
}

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
