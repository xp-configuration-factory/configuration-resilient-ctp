package main

import (
	"fmt"
	"maps"
	"slices"

	"k8s.io/utils/ptr"

	helmv1beta1 "dev.upbound.io/models/io/crossplane/m/helm/v1beta1"
	metav1 "dev.upbound.io/models/io/k8s/meta/v1"
	metav1alpha1 "dev.upbound.io/models/io/upbound/dev/meta/v1alpha1"
	ssmv1beta1 "dev.upbound.io/models/io/upbound/m/aws/ssm/v1beta1"
	azurev1beta1 "dev.upbound.io/models/io/upbound/m/azure/v1beta1"
	storagev1beta1 "dev.upbound.io/models/io/upbound/m/gcp/storage/v1beta1"
)

// What the cases are made of: members, composite resources, observed objects
// and the CompositionTest itself.

const (
	// longAgo is dead with the default freshnessTTLSeconds and alive with
	// alwaysFresh.
	longAgo = 1700000000
	// farFuture is always recent, whatever the limit: its age is negative.
	farFuture = 9999999999
)

// alwaysFresh makes every heartbeat count as alive that has a time.
var alwaysFresh = object{"freshnessTTLSeconds": 999999999}

// leading is the prior status of a member that leads and has just run. Without
// it, the member with the lowest number first waits until it has read its peers.
func leading() object { return object{"role": "leader", "selfHeartbeatEpoch": farFuture} }

// hasWaited is the prior status of a member that has waited for long enough to
// lead, and has just run: its hysteresis is over, or with the lowest number, it
// has read its peers.
func hasWaited() object {
	return object{"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": "1"}
}

// announced is the prior status of a member that has announced its takeover for
// long enough.
func announced() object {
	return object{
		"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": "1", "takeoverAnnouncedSince": "1",
	}
}

const (
	// namespace has the composite resource in the cases that use composite.
	namespace = "resilience"

	hostname = "app.cloud.example.com"

	// What k8gb says about a hostname.
	healthy   = "Healthy"
	unhealthy = "Unhealthy"

	defaultLivenessKey = "last-reconciliation-timestamp-utc"

	resourceNameAnnotation = "crossplane.io/composition-resource-name"
	externalNameAnnotation = "crossplane.io/external-name"
	pollIntervalAnnotation = "crossplane.io/poll-interval"
)

// An object is a resource, or a part of one, as a plain map: unlike the typed
// models it can carry an expression key.
type object = map[string]any

// A testCase is a CompositionTest.
type testCase struct {
	name string
	xr   object
	want []object // assertResources

	// prior is the status that the member had before. A status in xr would be
	// merged into the rendered composite resource and hide a field that the
	// function no longer writes. So the function gets it from a copy of the
	// composite resource in extraResources, which replaces xr as its input.
	prior    object
	observed []object
	// cluster is what else there is on the control plane, where the function can
	// ask for it: see k8gbWith. To ask for a kind that isn't there is an error on
	// a control plane, and not in a render. The unit tests of the function look
	// at that.
	cluster []object
}

func (c testCase) build() metav1alpha1.CompositionTest {
	spec := &metav1alpha1.CompositionTestSpec{
		CompositionPath: ptr.To("apis/resilientcontrolplane/composition.yaml"),
		XrdPath:         ptr.To("apis/resilientcontrolplane/definition.yaml"),
		TimeoutSeconds:  ptr.To(60),
		Validate:        ptr.To(true),
		Xr:              &c.xr,
		AssertResources: &c.want,
	}
	extra := slices.Clone(c.cluster)
	if c.prior != nil {
		// The copy has to list the observed resources, or they aren't observed.
		before := maps.Clone(c.xr)
		before["status"] = c.prior
		before["spec"] = maps.Clone(c.xr["spec"].(object))
		before["spec"].(object)["crossplane"] = object{"resourceRefs": resourceRefs(c.observed)}
		extra = append(extra, before)
	}
	if len(extra) > 0 {
		spec.ExtraResources = &extra
	}
	if len(c.observed) > 0 {
		spec.ObservedResources = &c.observed
	}
	return metav1alpha1.CompositionTest{
		APIVersion: ptr.To(metav1alpha1.CompositionTestAPIVersionmetaDevUpboundIoV1Alpha1),
		Kind:       ptr.To(metav1alpha1.CompositionTestKindCompositionTest),
		Metadata:   &metav1.ObjectMeta{Name: ptr.To(c.name)},
		Spec:       spec,
	}
}

func resourceRefs(resources []object) []object {
	refs := []object{}
	for _, r := range resources {
		refs = append(refs, object{
			"apiVersion": r["apiVersion"],
			"kind":       r["kind"],
			"name":       r["metadata"].(object)["name"],
		})
	}
	return refs
}

// A member is a control plane of the set.
type member struct {
	id       string
	provider string
	region   string
	geoTag   string
	priority int
	// providerConfigName is left out of spec.members if it is empty.
	providerConfigName string
}

// identity is the member as spec.identity.
func (m member) identity() object {
	return object{
		"id": m.id, "provider": m.provider, "region": m.region, "geoTag": m.geoTag, "priority": m.priority,
	}
}

// entry is the member as an entry of spec.members.
func (m member) entry() object {
	entry := m.identity()
	if m.providerConfigName != "" {
		entry["providerConfigName"] = m.providerConfigName
	}
	return entry
}

func entries(members []member) []object {
	out := make([]object, len(members))
	for i, m := range members {
		out[i] = m.entry()
	}
	return out
}

const (
	xrAPIVersion = "resilient.platform.upbound.io/v1alpha1"
	xrKind       = "ResilientControlPlane"
)

// composite is the composite resource of the member me. Its spec has what every
// case needs, and the fields in spec. k8gb isn't installed unless a case says
// so. Of gslb only the fields given are replaced. A field that is nil, of spec
// or of its gslb, is left out.
func composite(me member, members []member, spec object) object {
	full := object{
		"identity": me.identity(),
		"members":  entries(members),
		"k8gb":     object{"install": "never"},
	}
	maps.Copy(full, spec)
	gslb := object{"hostname": hostname, "strategy": "failover"}
	if given, ok := spec["gslb"].(object); ok {
		maps.Copy(gslb, given)
	}
	full["gslb"] = gslb
	for _, o := range []object{full, gslb} {
		maps.DeleteFunc(o, func(_ string, v any) bool { return v == nil })
	}
	return object{
		"apiVersion": xrAPIVersion,
		"kind":       xrKind,
		"metadata":   object{"name": "set-" + me.id, "namespace": namespace},
		"spec":       full,
	}
}

// A heartbeatKind is the heartbeat in one cloud, and the field of forProvider
// that has its tags.
type heartbeatKind struct{ apiVersion, kind, tagsField string }

func heartbeatKindOf(provider string) heartbeatKind {
	switch provider {
	case "aws":
		return heartbeatKind{
			string(ssmv1beta1.ParameterAPIVersionssmAwsMUpboundIoV1Beta1), string(ssmv1beta1.ParameterKindParameter), "tags",
		}
	case "azure":
		return heartbeatKind{
			string(azurev1beta1.ResourceGroupAPIVersionazureMUpboundIoV1Beta1), string(azurev1beta1.ResourceGroupKindResourceGroup), "tags",
		}
	case "gcp":
		return heartbeatKind{
			string(storagev1beta1.BucketAPIVersionstorageGcpMUpboundIoV1Beta1), string(storagev1beta1.BucketKindBucket), "labels",
		}
	default:
		panic(fmt.Sprintf("no heartbeat for the provider %q", provider))
	}
}

// atProvider is what the provider reports of a heartbeat with these tags, the
// member's own one or a peer's. In GCP labels has only the keys that are in
// forProvider, so none of a peer's, and effectiveLabels all that are on the
// bucket.
func (k heartbeatKind) atProvider(own bool, tags object) object {
	if k.tagsField != "labels" {
		return object{k.tagsField: tags}
	}
	labels := object{}
	if own {
		labels = tags
	}
	return object{"labels": labels, "effectiveLabels": tags}
}

const (
	releaseAPIVersion = string(helmv1beta1.ReleaseAPIVersionhelmMCrossplaneIoV1Beta1)
	releaseKind       = string(helmv1beta1.ReleaseKindRelease)

	// The project has no model for a Gslb.
	gslbAPIVersion = absaOSS + "/v1beta1"
	gslbKind       = "Gslb"

	// The API groups of the Gslbs. k8gb has the second one since v0.19.0, and
	// brings the first one too unless it is told not to.
	absaOSS = "k8gb.absa.oss"
	k8gbIO  = "k8gb.io"
)

// The names of the composed objects, in metadata.name and in the annotation.
const (
	ownHeartbeatName  = "heartbeat-self"
	ingressName       = "k8gb-nginx-ingress"
	operatorName      = "k8gb-operator"
	gslbName          = "gslb-app"
	demoAppName       = "gslb-demo-app"
	demoServiceName   = "gslb-demo-svc"
	peerHeartbeatName = "heartbeat-peer-%s" // with the id of the peer
)

func observed(apiVersion, kind, name string, status object) object {
	return object{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata": object{
			"name": name, "namespace": namespace, "annotations": object{resourceNameAnnotation: name},
		},
		"status": status,
	}
}

// observedHeartbeat is the heartbeat of a peer as its provider last read it.
func observedHeartbeat(owner member, epoch any, role string) object {
	return observedHeartbeatAs(fmt.Sprintf(peerHeartbeatName, owner.id), owner, epoch, role, defaultLivenessKey)
}

// observedOwnHeartbeat is the heartbeat of the member itself.
func observedOwnHeartbeat(me member, epoch any, role string) object {
	return observedHeartbeatAs(ownHeartbeatName, me, epoch, role, defaultLivenessKey)
}

func observedHeartbeatAs(name string, owner member, epoch any, role, livenessKey string) object {
	k := heartbeatKindOf(owner.provider)
	return observed(k.apiVersion, k.kind, name, object{
		"atProvider": k.atProvider(name == ownHeartbeatName, heartbeatTags(owner, fmt.Sprint(epoch), role, livenessKey)),
	})
}

// heartbeatTags are all that the members know of each other. epoch is a string,
// or an expression.
func heartbeatTags(owner member, epoch any, role, livenessKey string) object {
	return object{livenessKey: epoch, "resilient-role": role, "resilient-cp-id": owner.id}
}

func observedRelease(name string, ready bool) object {
	status, reason := "False", "Unavailable"
	if ready {
		status, reason = "True", "Available"
	}
	return observed(releaseAPIVersion, releaseKind, name, object{"conditions": []object{{
		"type":               "Ready",
		"status":             status,
		"reason":             reason,
		"lastTransitionTime": "2026-01-01T00:00:00Z",
	}}})
}

// observedOwnGslb is the Gslb that the composition made itself, with k8gb's
// verdict.
func observedOwnGslb(status object) object {
	return observed(gslbAPIVersion, gslbKind, gslbName, status)
}

// gslbStatus is k8gb's verdict on this member's geo: the health of its
// hostnames, and the healthy records, the addresses that the DNS answers with
// for host. The geo is active if one of the exposed addresses, those of its own
// load balancer, is among them.
func gslbStatus(health object, host string, healthyRecords, exposedIPs []string) object {
	return object{
		"serviceHealth":  health,
		"healthyRecords": object{host: healthyRecords},
		"loadBalancer":   object{"exposedIps": exposedIPs},
	}
}

// active is the status of a Gslb whose DNS answers lead to this geo, and
// passive of one whose answers lead to another.
func active(health object) object {
	return gslbStatus(health, hostname, []string{"192.0.2.1"}, []string{"192.0.2.1"})
}

func passive(health object) object {
	return gslbStatus(health, hostname, []string{"198.51.100.1"}, []string{"192.0.2.1"})
}

// serving is k8gb's verdict on a geo that is healthy and active.
func serving() object { return active(object{hostname: healthy}) }

// gslbCRD is the CRD of the Gslbs of the group k8gb.absa.oss.
func gslbCRD(established bool) object { return gslbCRDOf(absaOSS, established) }

func gslbCRDOf(group string, established bool) object {
	status := "False"
	if established {
		status = "True"
	}
	return object{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   object{"name": "gslbs." + group},
		"spec": object{
			"group":    group,
			"names":    object{"kind": gslbKind, "plural": "gslbs"},
			"scope":    "Namespaced",
			"versions": []object{{"name": "v1beta1", "served": true, "storage": true}},
		},
		"status": object{"conditions": []object{{"type": "Established", "status": status}}},
	}
}

// k8gbWith is a k8gb on the control plane, and the Gslbs.
func k8gbWith(gslbs ...object) []object { return append([]object{gslbCRD(true)}, gslbs...) }

// k8gbWithBothGroups is a k8gb that has the Gslbs of both groups.
func k8gbWithBothGroups(gslbs ...object) []object {
	return append(k8gbWith(gslbCRDOf(k8gbIO, true)), gslbs...)
}

// inK8gbIO is the Gslb in the group k8gb.io.
func inK8gbIO(gslb object) object {
	gslb["apiVersion"] = k8gbIO + "/v1beta1"
	return gslb
}

// migrated is a Gslb of the group k8gb.absa.oss that k8gb has moved to the group
// k8gb.io. It no longer updates the status of this one.
func migrated(gslb object) object {
	gslb["metadata"].(object)["labels"] = object{"k8gb.io/migrated-to-k8gb-io": "true"}
	return gslb
}

// successorOfOwnGslb is what k8gb creates in the group k8gb.io when it migrates the
// Gslb of the composition: one of the same name that has the ingress by reference.
func successorOfOwnGslb(status object) object {
	return inK8gbIO(withoutHost(userGslb(gslbName, "", status)))
}

// userGslb is a Gslb for host that the composition didn't make, with k8gb's
// verdict.
func userGslb(name, host string, status object) object {
	return object{
		"apiVersion": gslbAPIVersion,
		"kind":       gslbKind,
		"metadata":   object{"name": name, "namespace": namespace},
		"spec": object{
			"ingress":  object{"ingressClassName": "traefik", "rules": []object{{"host": host}}},
			"strategy": object{"type": "failover", "primaryGeoTag": "us"},
		},
		"status": status,
	}
}

// userGslbs are k8gb and a Gslb for the hostname of every composite resource.
func userGslbs(status object) []object { return k8gbWith(userGslb("shop", hostname, status)) }

func inNamespace(namespace string, o object) object {
	o["metadata"].(object)["namespace"] = namespace
	return o
}
