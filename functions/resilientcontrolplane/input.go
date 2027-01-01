package main

import (
	"cmp"
	"context"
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

	// k8gbInstalled is true once anything that comes with the k8gb of this XR is
	// there.
	k8gbInstalled bool
	// gslbCRD is true once the cluster knows the kind Gslb: the k8gb of this XR is
	// ready, or there is a Gslb.
	gslbCRD bool
}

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

	in := &input{
		parameters: p,
		// On a control plane the XR always has a namespace. In a local render it may
		// have none.
		namespace: cmp.Or(oxr.Resource.GetNamespace(), "default"),
		prior:     prior,
	}

	ownGslb, hasGslb := observed[keyGslb]
	gslbs := fetchedGslbs(req)
	if hasGslb && ownGslb.Resource.GetKind() == "Gslb" {
		gslbs = append(gslbs, ownGslb.Resource.Object)
	}
	in.signal = readGslbs(gslbs, p.gslb.hostname)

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

	in.decision = decide(p, in.signal, in.peers, prior, now)
	own := observedTags(observed, keyOwnHeartbeat, p.identity.provider)
	in.heartbeatEpoch = heartbeatEpoch(own, p.heartbeat, in.decision.role, now)

	_, hasOperator := observed[keyK8gbOperator]
	_, hasNginx := observed[keyIngressNginx]
	in.k8gbInstalled = hasOperator || hasNginx || hasGslb
	in.gslbCRD = in.signal.found || hasOperator && isReady(observed[keyK8gbOperator].Resource.Object)
	return in, nil
}

func isReady(object map[string]any) bool {
	conditions, _, _ := unstructured.NestedSlice(object, "status", "conditions")
	for _, c := range conditions {
		if m, _ := c.(map[string]any); m["type"] == "Ready" && m["status"] == "True" {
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
	// The same in every cloud but for the name: GCP calls them labels.
	field := "tags"
	if provider == providerGCP {
		field = "labels"
	}
	tags, _, _ := unstructured.NestedStringMap(o.Resource.Object, "status", "atProvider", field)
	return tags
}
