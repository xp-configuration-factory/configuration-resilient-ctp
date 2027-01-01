package main

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/request"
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
	// failover in one geo only, otherwise in every healthy one.
	active bool
}

// fetchedGslbs are the Gslbs that the pipeline's first step has put into the
// context.
func fetchedGslbs(req *fnv1.RunFunctionRequest) []map[string]any {
	v, ok := request.GetContextKey(req, "apiextensions.crossplane.io/extra-resources")
	if !ok {
		return nil
	}
	fetched, _ := v.AsInterface().(map[string]any)
	list, _ := fetched["gslbs"].([]any)
	var gslbs []map[string]any
	for _, g := range list {
		if m, ok := g.(map[string]any); ok {
			gslbs = append(gslbs, m)
		}
	}
	return gslbs
}

// readGslbs takes the signal from the first Gslb that has DNS records for the
// hostname, or from the first of all. Without any Gslb both answers are yes, so
// that the heartbeats and the priorities decide alone.
func readGslbs(gslbs []map[string]any, hostname string) gslbSignal {
	if len(gslbs) == 0 {
		return gslbSignal{healthy: true, active: true}
	}
	g := gslbs[0]
	for _, candidate := range gslbs {
		// A hostname has dots, so this is no field path.
		if _, ok, _ := unstructured.NestedFieldNoCopy(candidate, "status", "healthyRecords", hostname); ok {
			g = candidate
			break
		}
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

// gslb is the Gslb for the hostname, and a demo app behind it if the XR asks for
// one. Crossplane needs the right to manage Gslbs: examples/rbac-k8gb.yaml.
//
// It waits until the cluster knows the kind, which comes with k8gb: the API
// server refuses it before. Once there is a Gslb it stays, whatever becomes of
// k8gb's release.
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
		"apiVersion": "k8gb.absa.oss/v1beta1",
		"kind":       "Gslb",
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
