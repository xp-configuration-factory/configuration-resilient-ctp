package main

import (
	"cmp"
	"context"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/crossplane/function-sdk-go/errors"
	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/request"
	"github.com/crossplane/function-sdk-go/resource"
)

// input is everything a run needs, read once from the request and never
// changed.
type input struct {
	*parameters

	namespace string // the XR's
	prior     priorStatus

	signal gslbSignal // what k8gb says about this geo
	peers  []peer     // the other members in the order of the spec, as far as they can be seen

	decision decision
	// heartbeatEpoch is the time that this member's heartbeat gets, in epoch
	// seconds.
	heartbeatEpoch int

	lookups lookups

	// k8gbInstalled is true once this XR has composed anything that comes with a
	// k8gb of its own.
	k8gbInstalled bool
	// gslbCRD is true once the k8gb of this XR has brought the kind Gslb: it is
	// ready, or the XR's Gslb is there.
	gslbCRD bool
}

// newInput returns only the lookups and what they need while an answer is
// missing.
func newInput(ctx context.Context, req *fnv1.RunFunctionRequest, now time.Time, direct *directReader) (*input, error) {
	oxr, err := request.GetObservedCompositeResource(req)
	if err != nil {
		return nil, errors.Wrap(err, "cannot get observed composite resource")
	}
	p, err := readParameters(oxr)
	if err != nil {
		return nil, err
	}
	prior, err := readPriorStatus(oxr)
	if err != nil {
		return nil, err
	}
	observed, err := request.GetObservedComposedResources(req)
	if err != nil {
		return nil, errors.Wrap(err, "cannot get observed composed resources")
	}
	answers, err := request.GetRequiredResources(req)
	if err != nil {
		return nil, errors.Wrap(err, "cannot get required resources")
	}

	in := &input{
		parameters: p,
		// On a control plane the XR always has a namespace. In a local render it may
		// have none.
		namespace: cmp.Or(oxr.Resource.GetNamespace(), "default"),
		prior:     prior,
	}

	for _, name := range []resource.Name{keyIngressNginx, keyK8gbOperator, keyGslb} {
		in.k8gbInstalled = in.k8gbInstalled || isComposed(oxr, observed, name)
	}
	var ownGslb map[string]any
	if o, ok := observed[keyGslb]; ok {
		ownGslb = o.Resource.Object
	}
	in.lookups = lookUp(p, in.namespace, in.k8gbInstalled, ownGslb, answers)
	if in.lookups.pending {
		return in, nil
	}
	operator, hasOperator := observed[keyK8gbOperator]
	// Not isComposed: the XR still lists its Gslb after the CRD is gone, and to
	// compose it then fails.
	in.gslbCRD = ownGslb != nil || hasOperator && hasTrueCondition(operator.Resource.Object, "Ready")

	in.signal = readGslbs(in.lookups.own, in.lookups.gslbs, p.gslb.hostname)
	if !in.signal.found {
		in.signal.missing = whyNoGslb(in)
	}

	members := p.otherMembers()
	tags := make([]map[string]string, len(members))
	if p.heartbeat.direct {
		tags = direct.readAll(ctx, members, p.heartbeat)
	} else {
		for i, m := range members {
			tags[i] = observedTags(observed, peerHeartbeat(m), m.provider)
		}
	}
	for i, m := range members {
		in.peers = append(in.peers, peerOf(m, tags[i], p.heartbeat, now))
	}

	own := observedTags(observed, keyOwnHeartbeat, p.identity.provider)
	in.decision = decide(p, in.signal, peerOf(p.identity, own, p.heartbeat, now), in.peers, prior, now)
	in.heartbeatEpoch = heartbeatEpoch(own, p.heartbeat, in.decision.heartbeatRole(), now)
	return in, nil
}

// isComposed says whether this XR has composed the resource. A resource can be
// missing from what is observed for a moment. The XR still lists it then.
func isComposed(oxr *resource.Composite, observed map[resource.Name]resource.ObservedComposed, name resource.Name) bool {
	if _, ok := observed[name]; ok {
		return true
	}
	refs, _, _ := unstructured.NestedSlice(oxr.Resource.Object, "spec", "crossplane", "resourceRefs")
	return slices.ContainsFunc(refs, func(ref any) bool {
		m, _ := ref.(map[string]any)
		return m["name"] == string(name) // see toComposedResources
	})
}

func hasTrueCondition(object map[string]any, conditionType string) bool {
	conditions, _, _ := unstructured.NestedSlice(object, "status", "conditions")
	for _, c := range conditions {
		if m, _ := c.(map[string]any); m["type"] == conditionType && m["status"] == "True" {
			return true
		}
	}
	return false
}

// observedTags are the tags of an observed heartbeat, empty when there are none.
func observedTags(observed map[resource.Name]resource.ObservedComposed, name resource.Name, provider string) map[string]string {
	o, ok := observed[name]
	if !ok {
		return nil
	}
	field := "tags"
	if provider == providerGCP {
		// GCP calls them labels. The provider reports under labels only those that
		// forProvider has, so none of a peer's, and under effectiveLabels all that
		// are on the bucket.
		field = "effectiveLabels"
	}
	tags, _, _ := unstructured.NestedStringMap(o.Resource.Object, "status", "atProvider", field)
	return tags
}
