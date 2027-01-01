package main

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/logging"
	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/resource"
)

type obj = map[string]any

func mustResource(t *testing.T, v any) *fnv1.Resource {
	t.Helper()
	bs, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &fnv1.Resource{Resource: resource.MustStructJSON(string(bs))}
}

// set is the spec of the first of three members, one in each cloud, with a Gslb
// and a demo app.
func set() obj {
	members := []any{
		obj{"id": "a", "provider": "aws", "region": "eu-north-1", "geoTag": "eu", "priority": 1},
		obj{"id": "b", "provider": "azure", "region": "eastus", "geoTag": "us", "priority": 2},
		obj{"id": "c", "provider": "gcp", "region": "asia-east1", "geoTag": "ap", "priority": 3},
	}
	return obj{"identity": members[0], "members": members, "gslb": obj{"hostname": "app.example.com", "demoApp": true}}
}

func xr(t *testing.T, spec, status obj) *fnv1.Resource {
	t.Helper()
	return mustResource(t, obj{
		"apiVersion": "resilient.platform.upbound.io/v1alpha1",
		"kind":       "ResilientControlPlane",
		"metadata":   obj{"name": "set", "namespace": "team-a"},
		"spec":       spec,
		"status":     status,
	})
}

// noCloud is for the cases that don't read one.
type noCloud struct{}

func (noCloud) readTags(context.Context, member) (map[string]string, error) {
	return nil, errors.New("this case reads no cloud")
}

func run(t *testing.T, cloud tagReader, req *fnv1.RunFunctionRequest) *fnv1.RunFunctionResponse {
	t.Helper()
	log := logging.NewNopLogger()
	f := &Function{log: log, now: func() time.Time { return at(now) }, direct: &directReader{log: log, cloud: cloud}}
	rsp, err := f.RunFunction(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return rsp
}

func names(rsp *fnv1.RunFunctionResponse) []string {
	return slices.Sorted(maps.Keys(rsp.GetDesired().GetResources()))
}

func messages(rsp *fnv1.RunFunctionResponse) []string {
	var out []string
	for _, r := range rsp.GetResults() {
		out = append(out, strings.TrimPrefix(r.GetSeverity().String(), "SEVERITY_")+": "+r.GetMessage())
	}
	return out
}

func status(rsp *fnv1.RunFunctionResponse) obj {
	s, _ := rsp.GetDesired().GetComposite().GetResource().AsMap()["status"].(obj)
	return s
}

var (
	heartbeatNames = []string{"heartbeat-peer-b", "heartbeat-peer-c", "heartbeat-self"}
	releaseNames   = []string{"k8gb-nginx-ingress", "k8gb-operator"}
	gslbNames      = []string{"gslb-app", "gslb-demo-app", "gslb-demo-svc"}
)

func sorted(lists ...[]string) []string {
	return slices.Sorted(slices.Values(slices.Concat(lists...)))
}

// What is composed for each state of k8gb. A release that is left out is
// uninstalled, and a Gslb that comes too early is refused.
func TestGates(t *testing.T) {
	releaseOf := func(ready string) obj {
		return obj{"apiVersion": "helm.m.crossplane.io/v1beta1", "kind": "Release",
			"status": obj{"conditions": []any{obj{"type": "Synced", "status": "True"}, obj{"type": "Ready", "status": ready}}}}
	}
	own := obj{"apiVersion": "k8gb.absa.oss/v1beta1", "kind": "Gslb"}
	everything := obj{"k8gb-nginx-ingress": releaseOf("False"), "k8gb-operator": releaseOf("False"), "gslb-app": own}
	someoneElses := obj{"gslbs": []any{own}}

	cases := map[string]struct {
		install  string
		unmanage bool
		observed obj
		fetched  obj
		want     [][]string
	}{
		"AutoAtFirst":             {install: "auto", want: [][]string{releaseNames}},
		"AutoNotReady":            {install: "auto", observed: obj{"k8gb-operator": releaseOf("False")}, want: [][]string{releaseNames}},
		"AutoReady":               {install: "auto", observed: obj{"k8gb-operator": releaseOf("True")}, want: [][]string{releaseNames, gslbNames}},
		"AutoOnlyNginxReady":      {install: "auto", observed: obj{"k8gb-nginx-ingress": releaseOf("True")}, want: [][]string{releaseNames}},
		"AutoReadyUnmanaged":      {install: "auto", unmanage: true, observed: obj{"k8gb-operator": releaseOf("True")}, want: [][]string{releaseNames}},
		"AutoSomeoneElses":        {install: "auto", fetched: someoneElses, want: [][]string{gslbNames}},
		"AutoOnlyOperatorStaysOn": {install: "auto", observed: obj{"k8gb-operator": releaseOf("False")}, fetched: someoneElses, want: [][]string{releaseNames, gslbNames}},
		"AutoOnlyNginxStaysOn":    {install: "auto", observed: obj{"k8gb-nginx-ingress": releaseOf("True")}, fetched: someoneElses, want: [][]string{releaseNames, gslbNames}},
		"AutoOnlyGslbStaysOn":     {install: "auto", observed: obj{"gslb-app": own}, want: [][]string{releaseNames, gslbNames}},
		// Every gate is closed again, and everything stays.
		"AutoEverythingStays": {install: "auto", observed: everything, want: [][]string{releaseNames, gslbNames}},
		"AlwaysSomeoneElses":  {install: "always", fetched: someoneElses, want: [][]string{releaseNames, gslbNames}},
		"NeverAtFirst":        {install: "never", want: nil},
		"NeverAfterwards":     {install: "never", observed: everything, want: [][]string{gslbNames}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := set()
			spec["k8gb"] = obj{"install": tc.install}
			spec["gslb"].(obj)["manage"] = !tc.unmanage
			req := &fnv1.RunFunctionRequest{Observed: &fnv1.State{
				Composite: xr(t, spec, nil), Resources: map[string]*fnv1.Resource{},
			}}
			for n, o := range tc.observed {
				req.Observed.Resources[n] = mustResource(t, o)
			}
			if tc.fetched != nil {
				req.Context = mustResource(t, obj{"apiextensions.crossplane.io/extra-resources": tc.fetched}).GetResource()
			}
			rsp := run(t, noCloud{}, req)
			if diff := cmp.Diff(sorted(append(tc.want, heartbeatNames)...), names(rsp)); diff != "" {
				t.Errorf("composed (-want +got):\n%s", diff)
			}
			for n, r := range rsp.GetDesired().GetResources() {
				metadata := r.GetResource().AsMap()["metadata"].(obj)
				if metadata["name"] != n || metadata["namespace"] != "team-a" {
					t.Errorf("%s: metadata is %v", n, metadata)
				}
				if r.GetReady() != fnv1.Ready_READY_UNSPECIFIED {
					t.Errorf("%s: readiness is set, want it left to a later step", n)
				}
			}
		})
	}
}

// An event tells of every change of the role, and of nothing else.
func TestLeadershipChange(t *testing.T) {
	const reason = ": GSLB healthy+active and no higher-priority peer blocking"
	cases := map[string]struct {
		role string
		want []string
	}{
		"FirstRun":  {"", []string{"NORMAL: leadership change: a none -> leader (policy ['*'])" + reason}},
		"TakesOver": {"standby", []string{"NORMAL: leadership change: a standby -> leader (policy ['*'])" + reason}},
		"Stays":     {"leader", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{Composite: xr(t, set(), obj{"role": tc.role})}})
			if diff := cmp.Diff(tc.want, messages(rsp)); diff != "" {
				t.Errorf("results (-want +got):\n%s", diff)
			}
		})
	}
}

// heartbeatsInTheCloud are the tags by member. One that isn't there can't be
// read.
type heartbeatsInTheCloud map[string]map[string]string

func (c heartbeatsInTheCloud) readTags(_ context.Context, m member) (map[string]string, error) {
	if tags, ok := c[m.id]; ok {
		return tags, nil
	}
	return nil, errors.New("not found")
}

// With directApi the clouds count, and not the observed resources, which are
// composed all the same.
func TestDirectRead(t *testing.T) {
	spec := set()
	spec["identity"] = spec["members"].([]any)[2]
	spec["heartbeat"] = obj{"read": "directApi"}
	spec["k8gb"] = obj{"install": "never"}
	observed := mustResource(t, obj{"apiVersion": "ssm.aws.m.upbound.io/v1beta1", "kind": "Parameter",
		"status": obj{"atProvider": obj{"tags": obj{"last-reconciliation-timestamp-utc": "1000", "resilient-role": "standby"}}}})
	rsp := run(t, heartbeatsInTheCloud{
		"a": {"last-reconciliation-timestamp-utc": "1799999970", "resilient-role": "leader"},
	}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{
		Composite: xr(t, spec, nil), Resources: map[string]*fnv1.Resource{"heartbeat-peer-a": observed},
	}})
	want := obj{
		"role":             "standby",
		"managementPolicy": []any{"Observe"},
		"reason": "higher-priority leader(s) still active: ['a']; " +
			"higher-priority peer(s) unreadable, holding standby (fail-safe): ['b']",
		"selfHeartbeatEpoch":      float64(now),
		"promotionCandidateSince": "",
		"gslb":                    obj{"healthy": true, "isActiveForGeo": true},
		"peers": []any{
			obj{"id": "a", "ageSeconds": 30.0, "fresh": true, "gslbHealthy": true, "definitivelyDown": false},
			obj{"id": "b", "ageSeconds": -1.0, "fresh": false, "gslbHealthy": true, "definitivelyDown": false},
		},
	}
	if diff := cmp.Diff(want, status(rsp)); diff != "" {
		t.Errorf("status (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"heartbeat-peer-a", "heartbeat-peer-b", "heartbeat-self"}, names(rsp)); diff != "" {
		t.Errorf("composed (-want +got):\n%s", diff)
	}
}

// A local render accepts an XR without a namespace.
func TestNamespaceDefault(t *testing.T) {
	composite := xr(t, set(), nil)
	delete(composite.GetResource().GetFields()["metadata"].GetStructValue().GetFields(), "namespace")
	rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{Composite: composite}})
	for n, r := range rsp.GetDesired().GetResources() {
		if ns := r.GetResource().AsMap()["metadata"].(obj)["namespace"]; ns != "default" {
			t.Errorf("%s: namespace: want default, got %v", n, ns)
		}
	}
}

// An error composes nothing and leaves what earlier steps desire as it was.
func TestErrors(t *testing.T) {
	inAlibaba := func(i int) obj {
		spec := set()
		spec["members"].([]any)[i].(obj)["provider"] = "alibaba"
		return spec
	}
	const notImplemented = "FATAL: resilience function error: heartbeat resource for provider 'alibaba' not implemented yet (see docs/ROADMAP.md)"
	withoutRegion := set()
	delete(withoutRegion["members"].([]any)[1].(obj), "region")

	cases := map[string]struct {
		spec, status obj
		want         string
	}{
		"OwnCloud":  {inAlibaba(0), nil, notImplemented},
		"PeerCloud": {inAlibaba(1), nil, notImplemented},
		"Empty": {obj{}, nil, "FATAL: resilience function error: required but not set: " +
			"spec.identity.id, spec.identity.provider, spec.identity.region, spec.identity.priority"},
		"IncompleteMember": {withoutRegion, nil, "FATAL: resilience function error: required but not set: spec.members[1].region"},
		"CandidateSince": {set(), obj{"promotionCandidateSince": "soon"}, "FATAL: resilience function error: " +
			`cannot read status.promotionCandidateSince: strconv.Atoi: parsing "soon": invalid syntax`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			earlier := &fnv1.State{Resources: map[string]*fnv1.Resource{
				"earlier": mustResource(t, obj{"apiVersion": "v1", "kind": "ConfigMap"}),
			}}
			rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{Composite: xr(t, tc.spec, tc.status)}, Desired: earlier})
			if diff := cmp.Diff([]string{tc.want}, messages(rsp)); diff != "" {
				t.Errorf("results (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(earlier, rsp.GetDesired(), protocmp.Transform()); diff != "" {
				t.Errorf("desired state (-want +got):\n%s", diff)
			}
		})
	}
}

// What earlier pipeline steps desire is added to, never replaced.
func TestEarlierStepsAreKept(t *testing.T) {
	rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{
		Observed: &fnv1.State{Composite: xr(t, set(), nil)},
		Desired: &fnv1.State{
			Composite: mustResource(t, obj{"status": obj{"earlier": "kept"}}),
			Resources: map[string]*fnv1.Resource{"earlier": mustResource(t, obj{"apiVersion": "v1", "kind": "ConfigMap"})},
		},
	})
	if diff := cmp.Diff(sorted([]string{"earlier"}, heartbeatNames, releaseNames), names(rsp)); diff != "" {
		t.Errorf("composed (-want +got):\n%s", diff)
	}
	if s := status(rsp); s["earlier"] != "kept" || s["role"] != "leader" {
		t.Errorf("status: want the earlier step's and the role, got %v", s)
	}
}

// alsoHeartbeat builds a resource under a name that heartbeats uses.
type alsoHeartbeat struct{ noValidate }

func (alsoHeartbeat) Build(in *input) (built, error) {
	resources, err := toComposedResources(in, map[resource.Name]any{keyOwnHeartbeat: obj{"kind": "Other"}})
	return built{resources: resources}, err
}

func TestSameResourceTwiceIsAnError(t *testing.T) {
	in := &input{parameters: &parameters{identity: member{id: "a", provider: providerAWS}}}
	_, err := compose(in, []component{heartbeats{}, alsoHeartbeat{}}, nil)
	want := "more than one component builds the resource heartbeat-self"
	if err == nil || err.Error() != want {
		t.Errorf("error: want %q, got %v", want, err)
	}
}
