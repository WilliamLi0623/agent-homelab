package k3s

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type countingEvidenceBody struct {
	io.Reader
	bytes int
}

func (r *countingEvidenceBody) Read(p []byte) (int, error) {
	n, e := r.Reader.Read(p)
	r.bytes += n
	return n, e
}
func (*countingEvidenceBody) Close() error { return nil }

func TestStrictKubernetesReadEvidenceIsBounded(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"job", "pods", "result"} {
		t.Run(kind, func(t *testing.T) {
			body := &countingEvidenceBody{Reader: strings.NewReader(strings.Repeat(" ", maxMutationReplyBytes*3) + `{}`)}
			rt := NewProductionKubernetesRuntime(KubernetesConfig{HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return &http.Response{StatusCode: 200, Body: body}, nil })}})
			var err error
			if kind == "result" {
				_, err = rt.read(context.Background(), http.MethodGet, "http://example.invalid/result")
			} else {
				err = rt.exchange(context.Background(), http.MethodGet, "http://example.invalid/"+kind, nil, &map[string]any{}, true)
			}
			if err == nil || body.bytes > maxMutationReplyBytes+1 {
				t.Fatalf("unbounded %s evidence: bytes=%d error=%v", kind, body.bytes, err)
			}
		})
	}
}
