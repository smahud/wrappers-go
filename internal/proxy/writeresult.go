// Parity: nvidia-python/src/main.py:4305-4618,4722-4883; nvidia-python/src/key_pool.py:438-627 | AUTH-019, AUTH-020, AUTH-040, KEYPOOL-019, KEYPOOL-020, KEYPOOL-021, KEYPOOL-022, KEYPOOL-023, KEYPOOL-025, KEYPOOL-026, KEYPOOL-029, KEYPOOL-030, KEYPOOL-050, HOT-017, NVIDIA-015, NVIDIA-016, NVIDIA-025, NVIDIA-026, NVIDIA-027, NVIDIA-030, NVIDIA-031, NVIDIA-032, TRANSLATIONS-048, STREAMING-010, STREAMING-011, STREAMING-034, RESPONSES-029, RESPONSES-030, MODEL-044, MODEL-047, CONTRACT-008, CONTRACT-013, CONTRACT-034, CONTRACT-044, CONTRACT-047
package proxy

import (
	"io"
	"net/http"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/sse"
)

// WriteResult writes the proxy result to the response writer.
// It handles both *Result (success) and *Reply (error) cases.
// This is the only WriteHeader site outside httpx/pump (archlint R4).
func WriteResult(w *httpx.Writer, res *Result, rep *Reply, stream bool, tx sse.Translator, opts pump.Opts) error {
	if rep != nil {
		// Error response: write the final status/body
		// Upstream status preserved; body already normalized by Policy.ErrorBody
		return w.Fail(rep.Status, rep.Header, rep.Body)
	}

	if res == nil {
		return w.Fail(500, http.Header{}, []byte(`{"error":{"message":"no result","type":"server_error"}}`))
	}

	if stream {
		// Streaming response: use pump
		if tx != nil {
			// Translated stream
			src := pump.Source{
				Body: res.Body,
				Close: func() {
					res.Close()
				},
			}
			_, err := pump.Translated(w, res.Status, res.Header, src, tx, opts)
			return err
		}
		// Native stream
		src := pump.Source{
			Body: res.Body,
			Close: func() {
				res.Close()
			},
		}
		_, err := pump.Native(w, res.Status, res.Header, src, opts)
		return err
	}

	// Non-streaming: body already buffered, Result.Close() already ran inside Do
	// Write headers and body
	for k, v := range res.Header {
		for _, vv := range v {
			w.Header().Add(k, vv)
		}
	}
	w.WriteHeader(res.Status)
	if res.Body != nil {
		_, err := io.Copy(w, res.Body)
		res.Body.Close()
		return err
	}
	return nil
}

// WriteResultSimple writes a non-streaming Result or Reply without pump.
// Used for simple handlers that don't need SSE translation.
func WriteResultSimple(w *httpx.Writer, res *Result, rep *Reply) error {
	if rep != nil {
		return w.Fail(rep.Status, rep.Header, rep.Body)
	}

	if res == nil {
		return w.Fail(500, http.Header{}, []byte(`{"error":{"message":"no result","type":"server_error"}}`))
	}

	for k, v := range res.Header {
		for _, vv := range v {
			w.Header().Add(k, vv)
		}
	}
	w.WriteHeader(res.Status)
	if res.Body != nil {
		_, err := io.Copy(w, res.Body)
		res.Body.Close()
		return err
	}
	return nil
}
