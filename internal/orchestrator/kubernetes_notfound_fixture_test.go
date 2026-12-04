package orchestrator

import (
	"encoding/json"
	"net/http"
	"strings"
)

// kubeNotFoundBody is the Kubernetes API server's 404 body for the single
// object a request path names: a v1 NotFound Status naming the resource
// (plural), its API group and the object name. The k3s runtime accepts a 404
// as absence only with this Status (k3s audit fix, deferred item N3).
func kubeNotFoundBody(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	details := map[string]any{}
	if len(parts) >= 2 {
		details["name"], details["kind"] = parts[len(parts)-1], parts[len(parts)-2]
	}
	if strings.HasPrefix(path, "/apis/batch/") {
		details["group"] = "batch"
	}
	encoded, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "metadata": map[string]any{}, "status": "Failure", "reason": "NotFound", "details": details, "code": 404})
	return string(encoded)
}

func kubeNotFoundReply(r *http.Request) (*http.Response, error) {
	return syntheticReply(404, kubeNotFoundBody(r.URL.Path))
}

func writeKubeNotFound(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(kubeNotFoundBody(r.URL.Path)))
}
