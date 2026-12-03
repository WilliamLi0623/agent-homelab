package k3s

// These historical operation/route fixtures assume no worker control protocol.
// They still require their explicit route; the production constructor always
// additionally requires the R4 launch binding, covered by control_template_test.
func newArchivedRouteRuntime(config KubernetesConfig) *KubernetesRuntime {
	r := NewKubernetesRuntime(config)
	r.requireRoute = true
	return r
}
