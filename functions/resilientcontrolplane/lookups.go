package main

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/resource"
)

const (
	gslbAPIVersion = "k8gb.absa.oss/v1beta1"
	gslbKind       = "Gslb"
	gslbCRDName    = "gslbs.k8gb.absa.oss"
)

// The names under which Crossplane answers.
const (
	lookupGslbCRD = "gslb-crd"
	lookupGslbs   = "gslbs"
)

// lookups are what this run asks Crossplane for, and the answers so far.
//
// Crossplane calls the function again with the answers until it asks for the
// same as the time before. To ask for a kind that the cluster doesn't know fails
// the whole pipeline, so the Gslbs come second, once their CRD is known to be
// there. That makes three calls at most, of the six that Crossplane allows.
type lookups struct {
	selectors map[string]*fnv1.ResourceSelector
	// pending is true while an answer is missing. That there is nothing to be
	// found is an answer.
	pending bool

	k8gb  bool             // there is a k8gb: its CRD is there
	gslbs []map[string]any // in the XR's namespace, by name
}

// lookUp asks for no more than the XR needs to know. Crossplane needs the right
// to read Gslbs, which it doesn't have by default.
func lookUp(p *parameters, namespace string, k8gbInstalled bool, answers map[string][]resource.Required) lookups {
	l := lookups{selectors: map[string]*fnv1.ResourceSelector{}}
	if p.gslb.manage && (p.k8gb.install != installAuto || k8gbInstalled) {
		return l
	}

	ask := func(name string, selector *fnv1.ResourceSelector) []resource.Required {
		l.selectors[name] = selector
		found, ok := answers[name]
		l.pending = l.pending || !ok
		return found
	}
	crds := ask(lookupGslbCRD, &fnv1.ResourceSelector{
		ApiVersion: "apiextensions.k8s.io/v1",
		Kind:       "CustomResourceDefinition",
		Match:      &fnv1.ResourceSelector_MatchName{MatchName: gslbCRDName},
	})
	l.k8gb = len(crds) > 0
	if p.gslb.manage || !l.k8gb || !servesGslbs(crds[0].Resource.Object) {
		return l
	}
	gslbs := ask(lookupGslbs, &fnv1.ResourceSelector{
		ApiVersion: gslbAPIVersion,
		Kind:       gslbKind,
		Namespace:  ptr.To(namespace),
		// All of them. Without the empty set of labels some versions of Crossplane
		// refuse the selector.
		Match: &fnv1.ResourceSelector_MatchLabels{MatchLabels: &fnv1.MatchLabels{}},
	})
	// Not every version of Crossplane sorts them.
	slices.SortFunc(gslbs, func(a, b resource.Required) int {
		return strings.Compare(a.Resource.GetName(), b.Resource.GetName())
	})
	for _, g := range gslbs {
		l.gslbs = append(l.gslbs, g.Resource.Object)
	}
	return l
}

// servesGslbs says whether the API server knows the kind by now: it doesn't at
// once when the CRD appears.
func servesGslbs(crd map[string]any) bool {
	versions, _, _ := unstructured.NestedSlice(crd, "spec", "versions")
	return hasTrueCondition(crd, "Established") && slices.ContainsFunc(versions, func(v any) bool {
		m, _ := v.(map[string]any)
		return m["name"] == "v1beta1" && m["served"] == true
	})
}
