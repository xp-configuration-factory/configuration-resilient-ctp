package main

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
	"github.com/crossplane/function-sdk-go/resource"
)

// The XR's own Gslb stays in this group: in another one it would be a new object,
// and the live one would be deleted.
const (
	gslbAPIVersion = "k8gb.absa.oss/v1beta1"
	gslbKind       = "Gslb"
)

// A gslbGroup is an API group in which k8gb has Gslbs, with the names under
// which Crossplane answers.
type gslbGroup struct {
	apiVersion, crdName    string
	lookupCRD, lookupGslbs string
}

// A k8gb has the group k8gb.io since v0.19.0. It brings the older one too, unless
// it is told not to.
var (
	absaOSSGroup = gslbGroup{
		apiVersion: gslbAPIVersion, crdName: "gslbs.k8gb.absa.oss",
		lookupCRD: "gslb-crd", lookupGslbs: "gslbs",
	}
	k8gbIOGroup = gslbGroup{
		apiVersion: "k8gb.io/v1beta1", crdName: "gslbs.k8gb.io",
		lookupCRD: "gslb-crd-k8gb-io", lookupGslbs: "gslbs-k8gb-io",
	}
)

// lookups are what this run asks Crossplane for, and the answers so far.
//
// Crossplane calls the function again with the answers until it asks for the
// same as the time before. To ask for a kind that the cluster doesn't know fails
// the whole pipeline, so the Gslbs come second, once their CRD is known to be
// there, and those of k8gb.io third. That makes four calls at most, of the six
// that Crossplane allows.
type lookups struct {
	selectors map[string]*fnv1.ResourceSelector
	answers   map[string][]resource.Required
	// pending is true while an answer is missing. That there is nothing to be
	// found is an answer.
	pending bool

	k8gb bool // there is a k8gb: one of its CRDs is there
	// own is the XR's own Gslb or, after its migration, the successor that k8gb
	// reports on. It is nil if the XR has none.
	own map[string]any
	// gslbs are those of the user in the XR's namespace, by name. The first one
	// for the hostname counts.
	gslbs []map[string]any
}

// lookUp asks for no more than the XR needs to know. Crossplane needs the right
// to read Gslbs, which it doesn't have by default.
//
// So it asks for those of k8gb.io only if none of k8gb.absa.oss decides. Where
// one does, Crossplane may have the right to read that group only. It couldn't
// reconcile the XR any more, and a leader that isn't reconciled still says that it
// leads when another member has taken over.
//
// own is the XR's own Gslb as it is observed, nil if there is none. It costs a
// question only after its migration.
func lookUp(p *parameters, namespace string, k8gbInstalled bool, own map[string]any, answers map[string][]resource.Required) lookups {
	l := lookups{selectors: map[string]*fnv1.ResourceSelector{}, answers: answers, own: own}
	if isMigrated(own) {
		if s := l.askSuccessor(namespace); s != nil {
			l.own = s
		}
	}
	if p.gslb.manage && (p.k8gb.install != installAuto || k8gbInstalled) {
		return l
	}

	absaOSS, k8gbIO := l.askCRD(absaOSSGroup), l.askCRD(k8gbIOGroup)
	l.k8gb = absaOSS != nil || k8gbIO != nil
	if p.gslb.manage {
		return l
	}
	if servesGslbs(absaOSS) {
		l.gslbs = l.askGslbs(absaOSSGroup, namespace)
		if servesGslbs(k8gbIO) {
			l.gslbs = slices.DeleteFunc(l.gslbs, isMigrated)
		}
	}
	decides := func(g map[string]any) bool { return isForHostname(g, p.gslb.hostname) }
	if !l.pending && servesGslbs(k8gbIO) && !slices.ContainsFunc(l.gslbs, decides) {
		l.gslbs = append(l.gslbs, l.askGslbs(k8gbIOGroup, namespace)...)
	}
	return l
}

func (l *lookups) ask(name string, selector *fnv1.ResourceSelector) []resource.Required {
	l.selectors[name] = selector
	found, ok := l.answers[name]
	l.pending = l.pending || !ok
	return found
}

// askCRD returns nil if there is none.
func (l *lookups) askCRD(g gslbGroup) map[string]any {
	crds := l.ask(g.lookupCRD, &fnv1.ResourceSelector{
		ApiVersion: "apiextensions.k8s.io/v1",
		Kind:       "CustomResourceDefinition",
		Match:      &fnv1.ResourceSelector_MatchName{MatchName: g.crdName},
	})
	if len(crds) == 0 {
		return nil
	}
	return crds[0].Resource.Object
}

// askSuccessor returns the Gslb of k8gb.io that has taken the place of the XR's
// own one, which has the same name. It is nil until k8gb has reported on it: the
// last verdict on the old one counts until then, or every migration would take the
// leadership from a healthy member.
func (l *lookups) askSuccessor(namespace string) map[string]any {
	if !servesGslbs(l.askCRD(k8gbIOGroup)) {
		return nil
	}
	found := l.ask("gslb-successor", &fnv1.ResourceSelector{
		ApiVersion: k8gbIOGroup.apiVersion,
		Kind:       gslbKind,
		Namespace:  ptr.To(namespace),
		Match:      &fnv1.ResourceSelector_MatchName{MatchName: string(keyGslb)}, // see toComposedResources
	})
	if len(found) == 0 {
		return nil
	}
	successor := found[0].Resource.Object
	if health, _, _ := unstructured.NestedMap(successor, "status", "serviceHealth"); len(health) == 0 {
		return nil
	}
	return successor
}

// askGslbs returns them by name.
func (l *lookups) askGslbs(g gslbGroup, namespace string) []map[string]any {
	found := l.ask(g.lookupGslbs, &fnv1.ResourceSelector{
		ApiVersion: g.apiVersion,
		Kind:       gslbKind,
		Namespace:  ptr.To(namespace),
		// All of them. Without the empty set of labels some versions of Crossplane
		// refuse the selector.
		Match: &fnv1.ResourceSelector_MatchLabels{MatchLabels: &fnv1.MatchLabels{}},
	})
	// Not every version of Crossplane sorts them.
	slices.SortFunc(found, func(a, b resource.Required) int {
		return strings.Compare(a.Resource.GetName(), b.Resource.GetName())
	})
	var gslbs []map[string]any
	for _, f := range found {
		gslbs = append(gslbs, f.Resource.Object)
	}
	return gslbs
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

// isMigrated says whether a k8gb with both groups has left the Gslb of
// k8gb.absa.oss alone, in favor of one of k8gb.io with the same name. Someone
// asks for that with the first label, and k8gb sets the second one when it is
// done. With either it no longer updates the status.
func isMigrated(gslb map[string]any) bool {
	labels, _, _ := unstructured.NestedStringMap(gslb, "metadata", "labels")
	return labels["k8gb.io/migration-requested"] == "true" || labels["k8gb.io/migrated-to-k8gb-io"] == "true"
}
