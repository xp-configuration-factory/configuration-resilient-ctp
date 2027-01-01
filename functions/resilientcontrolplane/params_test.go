package main

import (
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"
	"sigs.k8s.io/yaml"

	"github.com/crossplane/function-sdk-go/resource"
	"github.com/crossplane/function-sdk-go/resource/composite"
)

// schema is the part of an OpenAPI schema that has the defaults.
type schema struct {
	Default    any               `json:"default"`
	Properties map[string]schema `json:"properties"`
}

// withDefaults is the object as the API server stores it, if every parent object
// is given.
func (s schema) withDefaults(object map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range object {
		out[k] = v
	}
	for name, property := range s.Properties {
		switch {
		case property.Properties != nil:
			child, _ := out[name].(map[string]any)
			out[name] = property.withDefaults(child)
		case out[name] == nil && property.Default != nil:
			out[name] = property.Default
		}
	}
	return out
}

// The XRD's defaults of a nested field apply only where its parent is given. So
// the function has them as well, and both have to say the same.
func TestDefaultsAreTheXRDs(t *testing.T) {
	bs, err := os.ReadFile("../../apis/resilientcontrolplane/definition.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var xrd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema schema `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(bs, &xrd); err != nil {
		t.Fatal(err)
	}

	me := map[string]any{"id": "a", "provider": "aws", "region": "us-east-1", "geoTag": "us", "priority": 1}
	spec := map[string]any{"identity": me, "members": []any{me}, "gslb": map[string]any{"hostname": "app.example.com"}}
	defaulted := xrd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].withDefaults(spec)
	for parent, field := range map[string]string{
		"gslb": "strategy", "k8gb": "install", "heartbeat": "read", "failback": "hysteresisPeriods",
	} {
		if v, ok := defaulted[parent].(map[string]any)[field]; !ok {
			t.Fatalf("the test finds no default of %s.%s in the XRD: %v", parent, field, v)
		}
	}

	read := func(spec map[string]any) *parameters {
		t.Helper()
		c := composite.New()
		c.Object = map[string]any{"apiVersion": "resilient.platform.upbound.io/v1alpha1", "kind": "ResilientControlPlane", "spec": spec}
		p, err := readParameters(&resource.Composite{Resource: c})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	unexported := cmp.AllowUnexported(parameters{}, member{}, gslbParameters{}, k8gbParameters{}, dnsZone{}, heartbeatParameters{})
	if diff := cmp.Diff(read(defaulted), read(spec), unexported); diff != "" {
		t.Errorf("parameters (-with the XRD's defaults +with the function's):\n%s", diff)
	}
}
