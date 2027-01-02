package main

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
	"k8s.io/utils/ptr"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/logging"
	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/resource"
	"github.com/crossplane/function-sdk-go/response"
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

// leading is the status of a member that leads and has just run. Without it, the
// first member of a set announces at first that it takes over.
func leading() obj { return obj{"role": "leader", "selfHeartbeatEpoch": now} }

// noCloud is for the cases that don't read one.
type noCloud struct{}

func (noCloud) readTags(context.Context, member) (map[string]string, error) {
	return nil, errors.New("this case reads no cloud")
}

func call(t *testing.T, cloud tagReader, req *fnv1.RunFunctionRequest) *fnv1.RunFunctionResponse {
	t.Helper()
	log := logging.NewNopLogger()
	f := &Function{log: log, now: func() time.Time { return at(now) }, direct: &directReader{log: log, cloud: cloud}}
	rsp, err := f.RunFunction(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return rsp
}

// run calls the function as Crossplane does on a control plane that has the
// objects in cluster: again with what it has asked for, until it asks for the
// same again.
func run(t *testing.T, cloud tagReader, req *fnv1.RunFunctionRequest, cluster ...obj) *fnv1.RunFunctionResponse {
	t.Helper()
	rsp, _ := runCounting(t, cloud, req, cluster...)
	return rsp
}

func runCounting(t *testing.T, cloud tagReader, req *fnv1.RunFunctionRequest, cluster ...obj) (last *fnv1.RunFunctionResponse, calls int) {
	t.Helper()
	req = proto.Clone(req).(*fnv1.RunFunctionRequest)
	var before *fnv1.Requirements
	for calls = 1; calls <= 6; calls++ {
		rsp := call(t, cloud, req)
		if len(fatal(rsp)) > 0 || proto.Equal(rsp.GetRequirements(), before) {
			return rsp, calls
		}
		// What is returned here is never used, so a cache of responses may not keep
		// it: it would answer the next call with it.
		if ttl := rsp.GetMeta().GetTtl(); ttl == nil || ttl.AsDuration() != 0 {
			t.Errorf("TTL while an answer is missing: want 0, got %v", ttl)
		}
		if got := messages(rsp); len(got) > 0 {
			t.Errorf("results while an answer is missing: %v", got)
		}
		before = rsp.GetRequirements()
		req.RequiredResources = map[string]*fnv1.Resources{}
		for name, selector := range before.GetResources() {
			req.RequiredResources[name] = fetch(t, selector, cluster)
		}
	}
	t.Fatal("the function never stops asking for something else")
	return nil, 0
}

// fetch answers as Crossplane does: to ask for a kind that the control plane
// doesn't serve is an error, and nil means that there is no such object.
func fetch(t *testing.T, s *fnv1.ResourceSelector, cluster []obj) *fnv1.Resources {
	t.Helper()
	group, _, _ := strings.Cut(s.GetApiVersion(), "/")
	isServed := func(o obj) bool { return o["metadata"].(obj)["name"] == "gslbs."+group && servesGslbs(o) }
	if s.GetKind() != "CustomResourceDefinition" && !slices.ContainsFunc(cluster, isServed) {
		t.Fatalf("no matches for kind %q in version %q", s.GetKind(), s.GetApiVersion())
	}
	var found []*fnv1.Resource
	for _, o := range cluster {
		metadata := o["metadata"].(obj)
		if o["apiVersion"] != s.GetApiVersion() || o["kind"] != s.GetKind() ||
			s.GetMatchName() != "" && metadata["name"] != s.GetMatchName() ||
			s.Namespace != nil && metadata["namespace"] != s.GetNamespace() {
			continue
		}
		found = append(found, mustResource(t, o))
	}
	if s.GetMatchName() != "" && found == nil {
		return nil
	}
	return &fnv1.Resources{Items: found}
}

func fatal(rsp *fnv1.RunFunctionResponse) []string {
	return slices.DeleteFunc(messages(rsp), func(m string) bool { return !strings.HasPrefix(m, "FATAL: ") })
}

// The API groups of the Gslbs. k8gb has the second one since v0.19.0, and brings
// the first one too unless it is told not to.
const (
	absaOSS = "k8gb.absa.oss"
	k8gbIO  = "k8gb.io"
)

// crd is the CRD of the Gslbs of the group k8gb.absa.oss.
func crd(established string, served bool) obj { return crdOf(absaOSS, established, served) }

func crdOf(group, established string, served bool) obj {
	return obj{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": obj{"name": "gslbs." + group},
		"spec":     obj{"versions": []any{obj{"name": "v1alpha1", "served": true}, obj{"name": "v1beta1", "served": served}}},
		"status":   obj{"conditions": []any{obj{"type": "NamesAccepted", "status": "True"}, obj{"type": "Established", "status": established}}},
	}
}

// userGslb is a Gslb that the XR didn't make.
func userGslb(namespace, name, host, health string) obj {
	return obj{
		"apiVersion": "k8gb.absa.oss/v1beta1", "kind": "Gslb",
		"metadata": obj{"name": name, "namespace": namespace},
		"spec":     obj{"ingress": obj{"rules": []any{obj{"host": host}}}},
		"status": obj{
			"serviceHealth":  obj{host: health},
			"healthyRecords": obj{host: []any{"192.0.2.1"}},
			"loadBalancer":   obj{"exposedIps": []any{"192.0.2.1"}},
		},
	}
}

// inK8gbIO is the Gslb in the group k8gb.io.
func inK8gbIO(gslb obj) obj {
	gslb["apiVersion"] = "k8gb.io/v1beta1"
	return gslb
}

// labelled is the Gslb with a label of k8gb's migration to the group k8gb.io.
func labelled(key, value string, gslb obj) obj {
	gslb["metadata"].(obj)["labels"] = obj{key: value}
	return gslb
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
	k8gbThere := []obj{crd("True", true)}

	cases := map[string]struct {
		install  string
		unmanage bool
		observed obj
		listed   []string // in the XR's resourceRefs
		cluster  []obj
		want     [][]string
	}{
		"AutoAtFirst":              {install: "auto", want: [][]string{releaseNames}},
		"AutoNotReady":             {install: "auto", observed: obj{"k8gb-operator": releaseOf("False")}, want: [][]string{releaseNames}},
		"AutoReady":                {install: "auto", observed: obj{"k8gb-operator": releaseOf("True")}, want: [][]string{releaseNames, gslbNames}},
		"AutoOnlyNginxReady":       {install: "auto", observed: obj{"k8gb-nginx-ingress": releaseOf("True")}, want: [][]string{releaseNames}},
		"AutoReadyUnmanaged":       {install: "auto", unmanage: true, observed: obj{"k8gb-operator": releaseOf("True")}, want: [][]string{releaseNames}},
		"AutoUnmanaged":            {install: "auto", unmanage: true, want: [][]string{releaseNames}},
		"AutoSomeoneElses":         {install: "auto", cluster: k8gbThere, want: nil},
		"AutoSomeoneElsesIsNew":    {install: "auto", cluster: []obj{crd("False", true)}, want: nil},
		"AutoSomeoneElsesInK8gbIO": {install: "auto", cluster: []obj{crdOf(k8gbIO, "True", true)}, want: nil},
		"AutoOnlyOperatorStaysOn":  {install: "auto", observed: obj{"k8gb-operator": releaseOf("False")}, cluster: k8gbThere, want: [][]string{releaseNames}},
		"AutoOnlyNginxStaysOn":     {install: "auto", observed: obj{"k8gb-nginx-ingress": releaseOf("True")}, cluster: k8gbThere, want: [][]string{releaseNames}},
		"AutoOnlyGslbStaysOn":      {install: "auto", observed: obj{"gslb-app": own}, cluster: k8gbThere, want: [][]string{releaseNames, gslbNames}},
		"AutoUnmanagedStaysOn":     {install: "auto", unmanage: true, observed: obj{"k8gb-operator": releaseOf("True")}, cluster: k8gbThere, want: [][]string{releaseNames}},
		// Nothing is observed for a moment, but the XR lists what it has composed.
		"AutoListedOperatorStaysOn": {install: "auto", listed: []string{"heartbeat-self", "k8gb-operator"}, cluster: k8gbThere, want: [][]string{releaseNames}},
		"AutoListedNginxStaysOn":    {install: "auto", listed: []string{"k8gb-nginx-ingress"}, cluster: k8gbThere, want: [][]string{releaseNames}},
		"AutoListedGslbStaysOn":     {install: "auto", listed: []string{"gslb-app"}, cluster: k8gbThere, want: [][]string{releaseNames}},
		"AutoListedOthers":          {install: "auto", listed: []string{"heartbeat-self", "heartbeat-peer-b"}, cluster: k8gbThere, want: nil},
		// Every gate is closed again, and everything stays.
		"AutoEverythingStays": {install: "auto", observed: everything, cluster: k8gbThere, want: [][]string{releaseNames, gslbNames}},
		"AlwaysSomeoneElses":  {install: "always", cluster: k8gbThere, want: [][]string{releaseNames}},
		"NeverAtFirst":        {install: "never", want: nil},
		"NeverSomeoneElses":   {install: "never", cluster: k8gbThere, want: nil},
		// The CRD went with k8gb, and the XR still lists the Gslb. To compose it
		// again would fail.
		"NeverUninstalled": {install: "never", listed: []string{"gslb-app"}, want: nil},
		"NeverAfterwards":  {install: "never", observed: everything, want: [][]string{gslbNames}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := set()
			spec["k8gb"] = obj{"install": tc.install}
			spec["gslb"].(obj)["manage"] = !tc.unmanage
			var refs []any
			for _, n := range tc.listed {
				refs = append(refs, obj{"name": n})
			}
			spec["crossplane"] = obj{"resourceRefs": refs}
			req := &fnv1.RunFunctionRequest{Observed: &fnv1.State{
				Composite: xr(t, spec, nil), Resources: map[string]*fnv1.Resource{},
			}}
			for n, o := range tc.observed {
				req.Observed.Resources[n] = mustResource(t, o)
			}
			rsp := run(t, noCloud{}, req, tc.cluster...)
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

// What the function asks Crossplane for, and in how many calls. Crossplane allows
// six, and fails the pipeline when it is asked for a kind that isn't there, as
// fetch does.
func TestLookups(t *testing.T) {
	crdNamed := func(name string) *fnv1.ResourceSelector {
		return &fnv1.ResourceSelector{
			ApiVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition",
			Match: &fnv1.ResourceSelector_MatchName{MatchName: name},
		}
	}
	// The set of labels is empty but there: without any, Crossplane 2.0 refuses
	// the selector.
	gslbsOf := func(apiVersion string) *fnv1.ResourceSelector {
		return &fnv1.ResourceSelector{
			ApiVersion: apiVersion, Kind: "Gslb", Namespace: ptr.To("team-a"),
			Match: &fnv1.ResourceSelector_MatchLabels{MatchLabels: &fnv1.MatchLabels{}},
		}
	}
	successor := &fnv1.ResourceSelector{
		ApiVersion: "k8gb.io/v1beta1", Kind: "Gslb", Namespace: ptr.To("team-a"),
		Match: &fnv1.ResourceSelector_MatchName{MatchName: "gslb-app"},
	}
	// wanted are the CRDs, and what else there is.
	wanted := func(names ...string) map[string]*fnv1.ResourceSelector {
		all := map[string]*fnv1.ResourceSelector{
			"gslb-crd": crdNamed("gslbs.k8gb.absa.oss"), "gslb-crd-k8gb-io": crdNamed("gslbs.k8gb.io"),
		}
		for _, n := range names {
			all[n] = map[string]*fnv1.ResourceSelector{
				"gslbs": gslbsOf("k8gb.absa.oss/v1beta1"), "gslbs-k8gb-io": gslbsOf("k8gb.io/v1beta1"),
				"gslb-successor": successor,
			}[n]
		}
		return all
	}
	there, thereIO := crd("True", true), crdOf(k8gbIO, "True", true)
	shop := func() obj { return userGslb("team-a", "shop", "app.example.com", "Healthy") }
	operator := obj{"k8gb-operator": obj{"apiVersion": "helm.m.crossplane.io/v1beta1", "kind": "Release"}}
	own := func() obj { return userGslb("team-a", "gslb-app", "app.example.com", "Healthy") }
	observedOwn := obj{"gslb-app": own()}
	migratedOwn := obj{"gslb-app": labelled("k8gb.io/migrated-to-k8gb-io", "true", own())}
	ofK8gbIO := map[string]*fnv1.ResourceSelector{"gslb-crd-k8gb-io": crdNamed("gslbs.k8gb.io")}

	cases := map[string]struct {
		install  string
		unmanage bool
		observed obj
		cluster  []obj
		want     map[string]*fnv1.ResourceSelector
		calls    int
	}{
		"UnmanagedWithoutK8gb":       {install: "never", unmanage: true, want: wanted(), calls: 2},
		"UnmanagedWithK8gb":          {install: "never", unmanage: true, cluster: []obj{there}, want: wanted("gslbs"), calls: 3},
		"UnmanagedWithK8gbOfItsOwn":  {install: "auto", unmanage: true, observed: operator, cluster: []obj{there}, want: wanted("gslbs"), calls: 3},
		"UnmanagedNotYetEstablished": {install: "never", unmanage: true, cluster: []obj{crd("False", true)}, want: wanted(), calls: 2},
		"UnmanagedVersionNotServed":  {install: "never", unmanage: true, cluster: []obj{crd("True", false)}, want: wanted(), calls: 2},
		"UnmanagedOnlyK8gbIO":        {install: "never", unmanage: true, cluster: []obj{thereIO}, want: wanted("gslbs-k8gb-io"), calls: 3},
		"UnmanagedK8gbIONotYetEstablished": {
			install: "never", unmanage: true, cluster: []obj{there, crdOf(k8gbIO, "False", true)}, want: wanted("gslbs"), calls: 3,
		},
		"UnmanagedOnlyK8gbIOEstablished": {
			install: "never", unmanage: true, cluster: []obj{crd("False", true), thereIO}, want: wanted("gslbs-k8gb-io"), calls: 3,
		},
		"UnmanagedBothGroups": {install: "never", unmanage: true, cluster: []obj{there, thereIO}, want: wanted("gslbs", "gslbs-k8gb-io"), calls: 4},
		// Crossplane may have the right to read the first group only, as it was
		// enough before the function knew the second one.
		"UnmanagedBothGroupsAndOneFound": {
			install: "never", unmanage: true, cluster: []obj{there, thereIO, shop()}, want: wanted("gslbs"), calls: 3,
		},
		"UnmanagedBothGroupsAndOneMigrated": {
			install: "never", unmanage: true, cluster: []obj{there, thereIO, labelled("k8gb.io/migrated-to-k8gb-io", "true", shop())},
			want: wanted("gslbs", "gslbs-k8gb-io"), calls: 4,
		},
		"AutoWithoutK8gb":      {install: "auto", want: wanted(), calls: 2},
		"AutoWithK8gb":         {install: "auto", cluster: []obj{there, thereIO}, want: wanted(), calls: 2},
		"AutoWithK8gbOfItsOwn": {install: "auto", observed: operator, cluster: []obj{there}, calls: 1},
		"Never":                {install: "never", cluster: []obj{there, thereIO}, calls: 1},
		"Always":               {install: "always", cluster: []obj{there, thereIO}, calls: 1},

		// The XR's own Gslb is observed without being asked for. Only after its
		// migration there is something to ask.
		"OwnGslb":      {install: "auto", observed: observedOwn, cluster: []obj{there, thereIO}, calls: 1},
		"OwnGslbNever": {install: "never", observed: observedOwn, cluster: []obj{there, thereIO}, calls: 1},
		"OwnGslbMigrated": {
			install: "auto", observed: migratedOwn, cluster: []obj{there, thereIO, inK8gbIO(own())}, calls: 3,
			want: map[string]*fnv1.ResourceSelector{"gslb-crd-k8gb-io": crdNamed("gslbs.k8gb.io"), "gslb-successor": successor},
		},
		"OwnGslbMigratedWithoutK8gbIO":       {install: "auto", observed: migratedOwn, cluster: []obj{there}, want: ofK8gbIO, calls: 2},
		"OwnGslbMigratedK8gbIONotYetServing": {install: "auto", observed: migratedOwn, cluster: []obj{there, crdOf(k8gbIO, "False", true)}, want: ofK8gbIO, calls: 2},
		// manage was true before. The XR's Gslb is still there.
		"UnmanagedOwnGslbMigrated": {
			install: "never", unmanage: true, observed: migratedOwn, cluster: []obj{there, thereIO, inK8gbIO(own())},
			want: wanted("gslbs", "gslbs-k8gb-io", "gslb-successor"), calls: 4,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := set()
			spec["k8gb"] = obj{"install": tc.install}
			spec["gslb"].(obj)["manage"] = !tc.unmanage
			req := &fnv1.RunFunctionRequest{Observed: &fnv1.State{
				Composite: xr(t, spec, leading()), Resources: map[string]*fnv1.Resource{},
			}}
			for n, o := range tc.observed {
				req.Observed.Resources[n] = mustResource(t, o)
			}
			rsp, calls := runCounting(t, noCloud{}, req, tc.cluster...)
			if diff := cmp.Diff(tc.want, rsp.GetRequirements().GetResources(), protocmp.Transform()); diff != "" {
				t.Errorf("requirements (-want +got):\n%s", diff)
			}
			if calls != tc.calls {
				t.Errorf("calls: want %d, got %d", tc.calls, calls)
			}
			if s := status(rsp); s["role"] != "leader" {
				t.Errorf("status: want a role at the end, got %v", s)
			}
			if got := rsp.GetMeta().GetTtl().AsDuration(); got != response.DefaultTTL {
				t.Errorf("TTL at the end: want %v, got %v", response.DefaultTTL, got)
			}
		})
	}
}

// While an answer is missing nothing is composed or decided, and no cloud is
// read: Crossplane uses only the last response.
func TestNothingButLookupsAtFirst(t *testing.T) {
	spec := set()
	spec["gslb"].(obj)["manage"] = false
	spec["heartbeat"] = obj{"read": "directApi"}
	req := &fnv1.RunFunctionRequest{
		Observed: &fnv1.State{Composite: xr(t, spec, nil)},
		Desired:  &fnv1.State{Resources: map[string]*fnv1.Resource{"earlier": mustResource(t, obj{"apiVersion": "v1", "kind": "ConfigMap"})}},
	}
	reads := &countedReads{}
	rsp := call(t, reads, req)
	if diff := cmp.Diff([]string{"earlier"}, names(rsp)); diff != "" {
		t.Errorf("composed (-want +got):\n%s", diff)
	}
	if s := status(rsp); s != nil {
		t.Errorf("status: want none, got %v", s)
	}
	if n := reads.n.Load(); n != 0 {
		t.Errorf("reads of a cloud: want none, got %d", n)
	}
	run(t, reads, req, crd("True", true))
	if n := reads.n.Load(); n != 2 {
		t.Errorf("reads of a cloud in all calls: want one per peer, got %d", n)
	}
}

type countedReads struct{ n atomic.Int32 }

func (c *countedReads) readTags(context.Context, member) (map[string]string, error) {
	c.n.Add(1)
	return nil, errors.New("not found")
}

// Crossplane may already know from the last reconcile what the function will ask
// for. Everything is done in the first call then.
func TestAnswersFromTheStart(t *testing.T) {
	spec := set()
	spec["gslb"].(obj)["manage"] = false
	rsp := call(t, noCloud{}, &fnv1.RunFunctionRequest{
		Observed: &fnv1.State{Composite: xr(t, spec, nil)},
		RequiredResources: map[string]*fnv1.Resources{
			"gslb-crd":         {Items: []*fnv1.Resource{mustResource(t, crd("True", true))}},
			"gslb-crd-k8gb-io": {},
			"gslbs":            {Items: []*fnv1.Resource{mustResource(t, userGslb("team-a", "shop", "app.example.com", "Unhealthy"))}},
		},
	})
	if s := status(rsp); s["role"] != "standby" {
		t.Errorf("status: want the role of standby, got %v", s)
	}
}

// Which Gslb decides, and what the reason says where none does.
func TestGslbOfTheUser(t *testing.T) {
	const (
		host    = "app.example.com"
		ill     = "GSLB not eligible (healthy=False, active=True)"
		missing = reasonLeads + "; no Gslb for app.example.com found in namespace team-a"
	)
	gslbs := func(g ...obj) []obj { return append([]obj{crd("True", true)}, g...) }
	inBoth := func(g ...obj) []obj { return append(gslbs(crdOf(k8gbIO, "True", true)), g...) }
	shop := func(health string) obj { return userGslb("team-a", "shop", host, health) }
	const requested, migrated = "k8gb.io/migration-requested", "k8gb.io/migrated-to-k8gb-io"
	cases := map[string]struct {
		manage  bool
		install string
		cluster []obj
		want    string
	}{
		"Healthy":   {install: "never", cluster: gslbs(userGslb("team-a", "shop", host, "Healthy")), want: reasonLeads},
		"Unhealthy": {install: "never", cluster: gslbs(userGslb("team-a", "shop", host, "Unhealthy")), want: ill},
		"AnotherHostname": {
			install: "never", cluster: gslbs(userGslb("team-a", "shop", "other.example.com", "Unhealthy")), want: missing,
		},
		"AnotherNamespace": {install: "never", cluster: gslbs(userGslb("team-b", "shop", host, "Unhealthy")), want: missing},
		"NoK8gb":           {install: "never", want: missing},
		// Crossplane may list them in any order.
		"TheFirstByName": {
			install: "never", cluster: gslbs(userGslb("team-a", "b", host, "Healthy"), userGslb("team-a", "a", host, "Unhealthy")), want: ill,
		},

		"InK8gbIO": {install: "never", cluster: []obj{crdOf(k8gbIO, "True", true), inK8gbIO(shop("Unhealthy"))}, want: ill},
		"InK8gbIOTheFirstByName": {
			install: "never", want: ill,
			cluster: inBoth(inK8gbIO(userGslb("team-a", "b", host, "Healthy")), inK8gbIO(userGslb("team-a", "a", host, "Unhealthy"))),
		},
		"InK8gbIOBesideAnotherHostname": {
			install: "never", cluster: inBoth(userGslb("team-a", "a", "other.example.com", "Healthy"), inK8gbIO(shop("Unhealthy"))), want: ill,
		},
		"InK8gbIOInAnotherNamespace": {install: "never", cluster: inBoth(inK8gbIO(userGslb("team-b", "shop", host, "Unhealthy"))), want: missing},
		// k8gb keeps the status of both up to date.
		"InBothTheOldGroupCounts": {install: "never", cluster: inBoth(shop("Unhealthy"), inK8gbIO(shop("Healthy"))), want: ill},
		// It no longer does once one is labelled. Its successor has the same name.
		"Migrated":      {install: "never", cluster: inBoth(labelled(migrated, "true", shop("Healthy")), inK8gbIO(shop("Unhealthy"))), want: ill},
		"MigratedToOk":  {install: "never", cluster: inBoth(labelled(migrated, "true", shop("Unhealthy")), inK8gbIO(shop("Healthy"))), want: reasonLeads},
		"BeingMigrated": {install: "never", cluster: inBoth(labelled(requested, "true", shop("Healthy")), inK8gbIO(shop("Unhealthy"))), want: ill},
		"NotMigrated":   {install: "never", cluster: inBoth(labelled(requested, "false", shop("Unhealthy")), inK8gbIO(shop("Healthy"))), want: ill},
		// What it says is from before, and nobody knows for how long.
		"MigratedWithoutASuccessor": {install: "never", cluster: inBoth(labelled(migrated, "true", shop("Unhealthy"))), want: missing},
		// A k8gb without the group k8gb.io doesn't know the labels.
		"LabelledWithoutK8gbIO": {install: "never", cluster: gslbs(labelled(requested, "true", shop("Unhealthy"))), want: ill},

		// Only what the XR creates itself counts when it is to manage the Gslb.
		"Managed": {manage: true, install: "never", cluster: gslbs(userGslb("team-a", "shop", host, "Unhealthy")), want: reasonLeads},
		"ManagedOnSomeoneElsesK8gb": {
			manage: true, install: "auto", cluster: gslbs(),
			want: reasonLeads + "; no Gslb is created, because this package didn't install the k8gb that is there",
		},
		"ManagedOnSomeoneElsesK8gbInK8gbIO": {
			manage: true, install: "auto", cluster: []obj{crdOf(k8gbIO, "True", true)},
			want: reasonLeads + "; no Gslb is created, because this package didn't install the k8gb that is there",
		},
		"ManagedBeforeK8gb": {manage: true, install: "auto", want: reasonLeads},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := set()
			spec["k8gb"] = obj{"install": tc.install}
			spec["gslb"].(obj)["manage"] = tc.manage
			rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{Composite: xr(t, spec, leading())}}, tc.cluster...)
			if got := status(rsp)["reason"]; got != tc.want {
				t.Errorf("reason:\nwant %s\ngot  %v", tc.want, got)
			}
		})
	}
}

// After its migration the XR's own Gslb says what it said before, and k8gb reports
// on the successor of the same name.
func TestOwnGslbMigrated(t *testing.T) {
	const (
		host                = "app.example.com"
		ill                 = "GSLB not eligible (healthy=False, active=True)"
		requested, migrated = "k8gb.io/migration-requested", "k8gb.io/migrated-to-k8gb-io"
	)
	own := func(health string) obj { return userGslb("team-a", "gslb-app", host, health) }
	// successor has the ingress by reference, as k8gb creates it. So the hostname is
	// only in its status.
	successor := func(health string) obj {
		g := inK8gbIO(own(health))
		g["spec"] = obj{"resourceRef": obj{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "name": "gslb-app"}}
		return g
	}
	unreported := successor("")
	delete(unreported, "status")
	cases := map[string]struct {
		own           obj
		unmanage      bool
		cluster       []obj // besides the CRDs
		withoutK8gbIO bool
		want          string
	}{
		"Unhealthy":       {own: labelled(migrated, "true", own("Healthy")), cluster: []obj{successor("Unhealthy")}, want: ill},
		"Healthy":         {own: labelled(migrated, "true", own("Unhealthy")), cluster: []obj{successor("Healthy")}, want: reasonLeads},
		"OnlyRequested":   {own: labelled(requested, "true", own("Healthy")), cluster: []obj{successor("Unhealthy")}, want: ill},
		"NotMigrated":     {own: own("Healthy"), cluster: []obj{successor("Unhealthy")}, want: reasonLeads},
		"NoLongerManaged": {own: labelled(migrated, "true", own("Healthy")), unmanage: true, cluster: []obj{successor("Unhealthy")}, want: ill},
		// The Gslb of the user is for the same hostname, and comes first by name.
		"BesideOneOfTheUser": {
			own:     labelled(migrated, "true", own("Healthy")),
			cluster: []obj{inK8gbIO(userGslb("team-a", "a", host, "Healthy")), successor("Unhealthy")}, want: ill,
		},

		// Until k8gb has reported on a successor the last verdict counts. Otherwise a
		// migration would take the leadership from a healthy member.
		"NoSuccessorYet":     {own: labelled(requested, "true", own("Healthy")), want: reasonLeads},
		"NoSuccessorYetIll":  {own: labelled(requested, "true", own("Unhealthy")), want: ill},
		"SuccessorIsNew":     {own: labelled(migrated, "true", own("Healthy")), cluster: []obj{unreported}, want: reasonLeads},
		"SuccessorElsewhere": {own: labelled(migrated, "true", own("Healthy")), cluster: []obj{inK8gbIO(userGslb("team-b", "gslb-app", host, "Unhealthy"))}, want: reasonLeads},
		// A k8gb without the group k8gb.io doesn't know the labels.
		"LabelledWithoutK8gbIO": {own: labelled(requested, "true", own("Unhealthy")), withoutK8gbIO: true, want: ill},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := set()
			spec["k8gb"] = obj{"install": "auto"}
			spec["gslb"].(obj)["manage"] = !tc.unmanage
			cluster := append([]obj{crd("True", true)}, tc.cluster...)
			if !tc.withoutK8gbIO {
				cluster = append(cluster, crdOf(k8gbIO, "True", true))
			}
			rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{
				Composite: xr(t, spec, leading()), Resources: map[string]*fnv1.Resource{"gslb-app": mustResource(t, tc.own)},
			}}, cluster...)
			if got := status(rsp)["reason"]; got != tc.want {
				t.Errorf("reason:\nwant %s\ngot  %v", tc.want, got)
			}
			if tc.unmanage {
				return
			}
			// The live object stays, in its group: without it the XR would lose the sign
			// of its own k8gb, and a new group means a new object.
			g := rsp.GetDesired().GetResources()["gslb-app"].GetResource().AsMap()
			if g["apiVersion"] != "k8gb.absa.oss/v1beta1" {
				t.Errorf("gslb-app: want it composed in k8gb.absa.oss, got %v", g)
			}
			if diff := cmp.Diff(sorted(heartbeatNames, releaseNames, gslbNames), names(rsp)); diff != "" {
				t.Errorf("composed (-want +got):\n%s", diff)
			}
		})
	}
}

// An event tells of every change of the role, and of nothing else.
func TestLeadershipChange(t *testing.T) {
	const reason = ": GSLB healthy+active and no higher-priority peer blocking"
	cases := map[string]struct {
		status obj
		want   []string
	}{
		"FirstRun": {nil, []string{"NORMAL: leadership change: a none -> standby (policy ['Observe'])" +
			": announcing to the other members that this member takes over: 0s/240s"}},
		"StillWaits": {obj{"role": "standby", "selfHeartbeatEpoch": now - 60, "takeoverAnnouncedSince": strconv.Itoa(now - 60)}, nil},
		"TakesOver": {obj{"role": "standby", "selfHeartbeatEpoch": now - 60, "takeoverAnnouncedSince": strconv.Itoa(now - 240)},
			[]string{"NORMAL: leadership change: a standby -> leader (policy ['*'])" + reason}},
		"Stays": {leading(), nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{Composite: xr(t, set(), tc.status)}})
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
		Observed: &fnv1.State{Composite: xr(t, set(), leading())},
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
