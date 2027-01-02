package main

import (
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/crossplane/function-sdk-go/resource"
)

const (
	keyGslb        resource.Name = "gslb-app"
	keyDemoApp     resource.Name = "gslb-demo-app"
	keyDemoService resource.Name = "gslb-demo-svc"
)

// gslbSignal is what k8gb says about this member's geo.
type gslbSignal struct {
	found bool // there is a Gslb
	// healthy is true when k8gb calls every hostname of the Gslb healthy here.
	healthy bool
	// active is true when k8gb's DNS answers for the hostname lead here: under
	// failover in the primary geo only while that is healthy, otherwise in every
	// healthy one.
	active bool
	// missing is why there is none, for people, if that is worth a word.
	missing string
}

// readGslbs takes the signal from the XR's own Gslb (see lookups.own) or, without
// one, from the first of the others that is for the hostname. Without any both
// answers are yes, so that the heartbeats and the priorities decide alone.
//
// The own one counts also right after the hostname has changed, while it is
// still for the old one: it has no records for the new one, so the geo isn't
// active until k8gb has reported on it.
func readGslbs(own map[string]any, others []map[string]any, hostname string) gslbSignal {
	g := own
	if i := slices.IndexFunc(others, func(o map[string]any) bool { return isForHostname(o, hostname) }); g == nil && i >= 0 {
		g = others[i]
	}
	if g == nil {
		return gslbSignal{healthy: true, active: true}
	}

	// As long as k8gb has reported nothing, the geo isn't healthy.
	health, _, _ := unstructured.NestedMap(g, "status", "serviceHealth")
	healthy := len(health) > 0
	for _, h := range health {
		healthy = healthy && h == "Healthy"
	}

	records, _, _ := unstructured.NestedStringSlice(g, "status", "healthyRecords", hostname)
	exposed, _, _ := unstructured.NestedStringSlice(g, "status", "loadBalancer", "exposedIps")
	isExposed := map[string]bool{}
	for _, ip := range exposed {
		isExposed[ip] = true
	}
	active := false
	for _, ip := range records {
		active = active || isExposed[ip]
	}
	return gslbSignal{found: true, healthy: healthy, active: active}
}

// isForHostname says whether the Gslb balances the hostname. One that refers to
// an ingress of its own doesn't have it in its spec, only in what k8gb reports.
func isForHostname(gslb map[string]any, hostname string) bool {
	rules, _, _ := unstructured.NestedSlice(gslb, "spec", "ingress", "rules")
	for _, r := range rules {
		if m, _ := r.(map[string]any); m["host"] == hostname {
			return true
		}
	}
	for _, field := range []string{"serviceHealth", "healthyRecords"} {
		// A hostname has dots, so this is no field path.
		if _, ok, _ := unstructured.NestedFieldNoCopy(gslb, "status", field, hostname); ok {
			return true
		}
	}
	return false
}

// whyNoGslb tells a user who may expect a Gslb to decide why none does. It is
// empty where that is how it should be, or where the Gslb is still to come.
func whyNoGslb(in *input) string {
	switch {
	case !in.gslb.manage:
		return fmt.Sprintf("no Gslb for %s found in namespace %s", in.gslb.hostname, in.namespace)
	case in.lookups.k8gb && !installsK8gb(in):
		return "no Gslb is created, because this package didn't install the k8gb that is there"
	default:
		return ""
	}
}

// gslb is the Gslb for the hostname, and a demo app behind it if the XR asks for
// one. Crossplane needs the right to manage Gslbs: examples/rbac-k8gb.yaml.
//
// It waits until the cluster knows the kind, which comes with the k8gb of this
// XR: the API server refuses it before. Once there is a Gslb it stays, whatever
// becomes of k8gb's release. On a k8gb of someone else there is none, so that the
// XR's Gslb is always a sign of a k8gb of its own (see installsK8gb). That holds
// after its migration too: it stays as it is, and its successor is k8gb's.
type gslb struct{ noValidate }

func (gslb) Build(in *input) (built, error) {
	if !in.gslb.manage || !in.gslbCRD {
		return built{}, nil
	}
	backend := in.gslb.backendServiceName
	models := map[resource.Name]any{}
	if in.gslb.demoApp {
		backend = string(keyDemoService)
		models[keyDemoApp] = demoDeployment()
		models[keyDemoService] = demoService()
	}
	models[keyGslb] = gslbFor(in, backend)
	resources, err := toComposedResources(in, models)
	return built{resources: resources}, err
}

func gslbFor(in *input, backend string) map[string]any {
	strategy := map[string]any{"type": in.gslb.strategy}
	if in.gslb.strategy == strategyFailover {
		strategy["primaryGeoTag"] = primaryGeoTag(in.parameters)
	}
	return map[string]any{
		"apiVersion": gslbAPIVersion,
		"kind":       gslbKind,
		"spec": map[string]any{
			"ingress": map[string]any{
				"ingressClassName": in.gslb.ingressClassName,
				"rules": []any{map[string]any{
					"host": in.gslb.hostname,
					"http": map[string]any{"paths": []any{map[string]any{
						"path":     "/",
						"pathType": "Prefix",
						"backend": map[string]any{"service": map[string]any{
							"name": backend,
							"port": map[string]any{"number": 80},
						}},
					}}},
				}},
			},
			"strategy": strategy,
		},
	}
}

// primaryGeoTag is the geo of the member with the highest priority, so that DNS
// prefers the same control plane as the election.
func primaryGeoTag(p *parameters) string {
	if len(p.members) == 0 {
		return p.identity.geoTag
	}
	primary := p.members[0]
	for _, m := range p.members {
		if m.priority < primary.priority {
			primary = m
		}
	}
	return primary.geoTag
}

func demoLabels() map[string]any {
	return map[string]any{"app": "gslb-demo"}
}

// demoDeployment gives k8gb something to check. Scaled to 0, it makes this geo
// unhealthy.
func demoDeployment() map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"spec": map[string]any{
			"replicas": 1,
			"selector": map[string]any{"matchLabels": demoLabels()},
			"template": map[string]any{
				"metadata": map[string]any{"labels": demoLabels()},
				"spec": map[string]any{"containers": []any{map[string]any{
					"name":  "nginx",
					"image": "nginx:stable",
					"ports": []any{map[string]any{"containerPort": 80}},
				}}},
			},
		},
	}
}

func demoService() map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"spec": map[string]any{
			"selector": demoLabels(),
			"ports":    []any{map[string]any{"port": 80, "targetPort": 80}},
		},
	}
}
