package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"k8s.io/utils/ptr"

	helmv1beta1 "dev.upbound.io/models/io/crossplane/m/helm/v1beta1"
	ssmv1beta1 "dev.upbound.io/models/io/upbound/m/aws/ssm/v1beta1"
	azurev1beta1 "dev.upbound.io/models/io/upbound/m/azure/v1beta1"
	storagev1beta1 "dev.upbound.io/models/io/upbound/m/gcp/storage/v1beta1"
)

// An expression takes the place of a value that a case can't know, because it
// depends on the clock. It is a JMESPath expression with KEY for the key of the
// value, and has to be true.
type expression string

const (
	// Epoch seconds from the clock of the run, as a number or as a string of
	// digits. The bounds tell them from every time that a case puts in.
	newEpoch       expression = "type(KEY) == 'number' && KEY > `1790000000` && KEY < `9999999999`"
	newEpochString expression = "type(KEY) == 'string' && regex_match('^[0-9]{10}$', KEY)" +
		" && to_number(KEY) > `1790000000` && to_number(KEY) < `9999999999`"

	// A date and time from the clock of the run: not in a year that a case puts
	// in.
	newTime expression = "regex_match('^20[2-9][0-9]-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$', KEY) && !starts_with(KEY, '2020-')"

	// The age of a heartbeat from longAgo, and of one from farFuture.
	ageOld    expression = "KEY > `90000000`"
	ageFuture expression = "KEY < `-1000000`"
)

// matching is a text with a part that depends on the clock.
func matching(pattern string) expression {
	return expression(fmt.Sprintf("regex_match('%s', KEY)", pattern))
}

// whole is o with the complete list of keys pinned on every map in it. An
// assertion passes over the keys it doesn't name, so a map with one key too many
// would stay green. The keys in ignore may be there or not.
func whole(o object, ignore ...string) object {
	keys := "keys(@)"
	for _, key := range ignore {
		keys += fmt.Sprintf("[?@ != '%s']", key)
	}
	// Not nil for an empty map: that would be null instead of an empty list.
	listed := slices.AppendSeq([]string{}, maps.Keys(o))
	slices.Sort(listed)

	out := object{fmt.Sprintf("(sort(%s))", keys): listed}
	for key, v := range o {
		if e, ok := v.(expression); ok {
			out["("+strings.ReplaceAll(string(e), "KEY", strconv.Quote(key))+")"] = true
			continue
		}
		out[key] = wholeValue(v)
	}
	return out
}

func wholeValue(v any) any {
	switch v := v.(type) {
	case object:
		return whole(v)
	case []object:
		out := make([]object, len(v))
		for i := range v {
			out[i] = whole(v[i])
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = wholeValue(v[i])
		}
		return out
	case string, bool, int, float64, []string:
		return v
	default:
		panic(fmt.Sprintf("can't pin a %T whole", v)) // rather than not to pin it
	}
}

// toObject converts a model through JSON, which leaves out the fields that
// aren't set.
func toObject(model any) object {
	var o object
	bs, err := json.Marshal(model)
	if err == nil {
		err = json.Unmarshal(bs, &o)
	}
	if err != nil {
		panic(fmt.Sprintf("converting %T: %v", model, err))
	}
	return o
}

// composed is a composed object with the whole spec. Its name is its composition
// resource name too, and it has no other annotations than that and those given.
func composed(apiVersion, kind, name string, annotations, spec object) object {
	all := object{resourceNameAnnotation: name}
	maps.Copy(all, annotations)
	return object{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   object{"name": name, "namespace": namespace, "annotations": whole(all)},
		"spec":       whole(spec),
	}
}

// A heartbeat is the heartbeat of owner as this member composes it.
type heartbeat struct {
	owner          member
	providerConfig string // "default" if empty
	livenessKey    string // the default one if empty
	epoch          any    // a string; a new time if nil
	// pollInterval is how often the provider reads a peer's: the one for the
	// default times if empty, and the provider's own if providersOwn.
	pollInterval string
}

const providersOwn = "provider's own"

// own is the heartbeat of the member itself, which it writes.
func (h heartbeat) own(role string) object {
	if h.livenessKey == "" {
		h.livenessKey = defaultLivenessKey
	}
	if h.epoch == nil {
		h.epoch = newEpochString
	}
	return h.composed(ownHeartbeatName, "*", heartbeatTags(h.owner, h.epoch, role, h.livenessKey), nil)
}

// peer is the heartbeat of another member, which this one only observes.
func (h heartbeat) peer() object {
	var annotations object
	switch h.pollInterval {
	case "":
		annotations = object{pollIntervalAnnotation: "1m0s"}
	case providersOwn:
	default:
		annotations = object{pollIntervalAnnotation: h.pollInterval}
	}
	return h.composed(fmt.Sprintf(peerHeartbeatName, h.owner.id), "Observe", object{}, annotations)
}

func (h heartbeat) composed(name, policy string, tags, annotations object) object {
	if h.providerConfig == "" {
		h.providerConfig = "default"
	}
	region, config, configKind := ptr.To(h.owner.region), ptr.To(h.providerConfig), ptr.To("ProviderConfig")
	var spec object
	switch h.owner.provider {
	case "aws":
		spec = toObject(ssmv1beta1.ParameterSpec{
			ManagementPolicies: &[]ssmv1beta1.ParameterSpecManagementPoliciesItem{ssmv1beta1.ParameterSpecManagementPoliciesItem(policy)},
			ForProvider: &ssmv1beta1.ParameterSpecForProvider{
				Region: region, Type: ptr.To("String"), InsecureValue: ptr.To("resilient-ctp-heartbeat"),
			},
			ProviderConfigRef: &ssmv1beta1.ParameterSpecProviderConfigRef{Name: config, Kind: configKind},
		})
	case "azure":
		spec = toObject(azurev1beta1.ResourceGroupSpec{
			ManagementPolicies: &[]azurev1beta1.ResourceGroupSpecManagementPoliciesItem{azurev1beta1.ResourceGroupSpecManagementPoliciesItem(policy)},
			ForProvider:        &azurev1beta1.ResourceGroupSpecForProvider{Location: region},
			ProviderConfigRef:  &azurev1beta1.ResourceGroupSpecProviderConfigRef{Name: config, Kind: configKind},
		})
	case "gcp":
		spec = toObject(storagev1beta1.BucketSpec{
			ManagementPolicies: &[]storagev1beta1.BucketSpecManagementPoliciesItem{storagev1beta1.BucketSpecManagementPoliciesItem(policy)},
			ForProvider: &storagev1beta1.BucketSpecForProvider{
				Location: region, UniformBucketLevelAccess: ptr.To(true), ForceDestroy: ptr.To(false),
			},
			ProviderConfigRef: &storagev1beta1.BucketSpecProviderConfigRef{Name: config, Kind: configKind},
		})
	}
	k := heartbeatKindOf(h.owner.provider)
	// Not in the model, whose tags can't have an expression.
	spec["forProvider"].(object)[k.tagsField] = tags
	all := object{externalNameAnnotation: "recon-heartbeat-" + h.owner.id}
	maps.Copy(all, annotations)
	return composed(k.apiVersion, k.kind, name, all, spec)
}

// ownHeartbeat is the heartbeat of the member itself with the defaults and a new
// time.
func ownHeartbeat(me member, role string) object { return heartbeat{owner: me}.own(role) }

// peerHeartbeats are those of the peers with the defaults.
func peerHeartbeats(peers ...member) []object {
	out := make([]object, len(peers))
	for i, p := range peers {
		out[i] = heartbeat{owner: p}.peer()
	}
	return out
}

func release(name string, chart helmv1beta1.ReleaseSpecForProviderChart, values object, providerConfig string) object {
	return composed(releaseAPIVersion, releaseKind, name, nil, toObject(helmv1beta1.ReleaseSpec{
		ForProvider: &helmv1beta1.ReleaseSpecForProvider{
			Chart:     &chart,
			Namespace: ptr.To("k8gb"),
			Values:    &values,
			Wait:      ptr.To(false),
		},
		ProviderConfigRef: &helmv1beta1.ReleaseSpecProviderConfigRef{
			Name: ptr.To(providerConfig), Kind: ptr.To("ProviderConfig"),
		},
	}))
}

// A gslb is the Gslb that the composition makes.
type gslb struct {
	strategy     object
	hostname     string // the one of every composite resource if empty
	ingressClass string // "nginx" if empty
	service      string // "app" if empty
}

func (g gslb) composed() object {
	if g.hostname == "" {
		g.hostname = hostname
	}
	if g.ingressClass == "" {
		g.ingressClass = "nginx"
	}
	if g.service == "" {
		g.service = "app"
	}
	return composed(gslbAPIVersion, gslbKind, gslbName, nil, object{
		"ingress": object{
			"ingressClassName": g.ingressClass,
			"rules": []object{{
				"host": g.hostname,
				"http": object{"paths": []object{{
					"path":     "/",
					"pathType": "Prefix",
					"backend":  object{"service": object{"name": g.service, "port": object{"number": 80}}},
				}}},
			}},
		},
		"strategy": g.strategy,
	})
}

// demoApp is the app behind the Gslb. The project has no models for its kinds.
func demoApp() []object {
	labels := object{"app": "gslb-demo"}
	return []object{
		composed("apps/v1", "Deployment", demoAppName, nil, object{
			"replicas": 1,
			"selector": object{"matchLabels": labels},
			"template": object{
				"metadata": object{"labels": labels},
				"spec": object{"containers": []object{{
					"name":  "nginx",
					"image": "nginx:stable",
					"ports": []object{{"containerPort": 80}},
				}}},
			},
		}),
		composed("v1", "Service", demoServiceName, nil, object{
			"selector": labels,
			"ports":    []object{{"port": 80, "targetPort": 80}},
		}),
	}
}

// A peerState is what this member makes of the heartbeat of a peer.
type peerState int

const (
	alive peerState = iota
	aliveFromTheFuture
	dead
	// unreadable isn't dead: only a heartbeat that was read says that its member
	// is down.
	unreadable
)

// A peer is an entry of status.peers.
type peer struct {
	member
	state peerState
}

// expected is the entry. k8gb says nothing about the geo of a peer here, so
// gslbHealthy is the health of this member's own geo.
func (p peer) expected(gslbHealthy bool) object {
	entry := object{"id": p.id, "gslbHealthy": gslbHealthy, "fresh": false, "definitivelyDown": false}
	switch p.state {
	case alive:
		entry["ageSeconds"], entry["fresh"] = ageOld, true
	case aliveFromTheFuture:
		entry["ageSeconds"], entry["fresh"] = ageFuture, true
	case dead:
		entry["ageSeconds"], entry["definitivelyDown"] = ageOld, true
	case unreadable:
		entry["ageSeconds"] = -1
	}
	return entry
}

func peersIn(state peerState, members ...member) []peer {
	out := make([]peer, len(members))
	for i, m := range members {
		out[i] = peer{m, state}
	}
	return out
}

// noGslb ends the reason of a member that should follow a Gslb that the
// composition doesn't make, and finds none.
const noGslb = "; no Gslb for " + hostname + " found in namespace " + namespace

// leads is the reason of every leader.
const leads = "GSLB healthy+active and no higher-priority peer blocking"

// A status is the whole status, apart from the conditions, which Crossplane
// writes.
type status struct {
	role           string
	reason         any // a string or an expression
	peers          []peer
	unhealthy      bool // k8gb calls this member's geo unhealthy
	inactive       bool // the DNS answers don't lead to this geo
	epoch          any  // a number; a new time if nil
	candidateSince any  // no candidate if nil
	announcedSince any  // not expected to be there if nil
	handoff        any  // not expected to be there if nil
}

func (s status) expected() object {
	peers := make([]object, len(s.peers))
	for i, p := range s.peers {
		peers[i] = p.expected(!s.unhealthy)
	}
	policy := "Observe"
	if s.role == "leader" {
		policy = "*"
	}
	o := object{
		"role":                    s.role,
		"managementPolicy":        []string{policy},
		"reason":                  s.reason,
		"selfHeartbeatEpoch":      any(newEpoch),
		"promotionCandidateSince": "",
		"gslb":                    object{"healthy": !s.unhealthy, "isActiveForGeo": !s.inactive},
		"peers":                   peers,
	}
	if s.epoch != nil {
		o["selfHeartbeatEpoch"] = s.epoch
	}
	if s.candidateSince != nil {
		o["promotionCandidateSince"] = s.candidateSince
	}
	if s.announcedSince != nil {
		o["takeoverAnnouncedSince"] = s.announcedSince
	}
	if s.handoff != nil {
		o["lastHandoffTime"] = s.handoff
	}
	return whole(o, "conditions")
}

// compositeWith expects the rendered composite resource to have the status.
func compositeWith(xr object, s status) object {
	return object{
		"apiVersion": xr["apiVersion"],
		"kind":       xr["kind"],
		"metadata":   xr["metadata"],
		"status":     s.expected(),
	}
}

// nothingBut expects the composite resource, which comes first, to compose the
// resources and nothing beside them: resourceRefs has every composed object,
// sorted by the renderer, and a list is compared whole.
func nothingBut(xr object, resources ...object) []object {
	refs := resourceRefs(resources)
	slices.SortFunc(refs, func(a, b object) int { return strings.Compare(refKey(a), refKey(b)) })
	return append([]object{{
		"apiVersion": xr["apiVersion"],
		"kind":       xr["kind"],
		"metadata":   xr["metadata"],
		"spec":       object{"crossplane": object{"resourceRefs": refs}},
	}}, resources...)
}

// alsoStatus adds the whole status to what nothingBut expects.
func alsoStatus(want []object, s status) []object {
	want[0]["status"] = s.expected()
	return want
}

func refKey(ref object) string {
	return fmt.Sprint(ref["apiVersion"], ref["kind"], ref["name"])
}
