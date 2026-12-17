package k3s

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAOnlyFrozenRouteFingerprintFitsProductionLabel(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	bad := ""
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		posts++
		var manifest struct {
			Metadata struct {
				Labels      map[string]string `json:"labels"`
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		for key, value := range manifest.Metadata.Labels {
			if !validLabelValue(value) {
				bad = key
				w.WriteHeader(422)
				return
			}
		}
		encoded, _ := json.Marshal(*request.Route)
		sum := sha256.Sum256(encoded)
		full, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(manifest.Metadata.Labels[routeLabelPrefix+"fingerprint"])
		if err != nil || string(full) != string(sum[:]) || manifest.Metadata.Annotations[routeLabelPrefix+"fingerprint"] != hex.EncodeToString(sum[:]) {
			t.Error("manifest lost full frozen-route identity")
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": manifest.Metadata.Name, "uid": "created-uid", "labels": manifest.Metadata.Labels}})
	}))
	defer server.Close()
	rt := newArchivedRouteRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: server.Client()})
	_, err := New(rt, f.db).CreateJob(context.Background(), request)
	if bad != "" || err != nil || posts != 1 {
		t.Fatalf("actual production manifest rejected by label syntax: key=%s length=%d POSTs=%d create=%v", bad, len(routeFingerprint(*request.Route)), posts, err)
	}
}
