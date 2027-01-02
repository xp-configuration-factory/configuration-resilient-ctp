package main

import (
	"maps"

	"k8s.io/utils/ptr"

	helmv1beta1 "dev.upbound.io/models/io/crossplane/m/helm/v1beta1"
)

// loadBalancer has the annotations of a load balancer in AWS. No other cloud
// needs any.
var loadBalancer = object{"service.beta.kubernetes.io/aws-load-balancer-type": "nlb"}

// nginxRelease is the ingress controller. annotations are those of its load
// balancer.
func nginxRelease(annotations object, providerConfig string) object {
	return release(ingressName, helmv1beta1.ReleaseSpecForProviderChart{
		Name:       ptr.To("ingress-nginx"),
		Repository: ptr.To("https://kubernetes.github.io/ingress-nginx"),
		Version:    ptr.To("4.0.15"),
	}, object{"controller": object{
		"admissionWebhooks": object{"enabled": false, "patch": object{"enabled": false}},
		"kind":              "Deployment",
		"replicaCount":      1,
		"service":           object{"type": "LoadBalancer", "annotations": annotations},
	}}, providerConfig)
}

// k8gbValues are the values of the k8gb chart. Those with a default have it if
// they are nil or empty.
type k8gbValues struct {
	version        string
	geo, otherGeos string
	annotations    object // of the load balancer
	zones          []object
	edgeDNSServers []string
	logLevel       string
	extdns         object // what external-dns has besides the values that are always there
	providerConfig string
}

func (v k8gbValues) release() object {
	if v.version == "" {
		v.version = "v0.15.0"
	}
	if v.zones == nil {
		v.zones = []object{{"parentZone": "example.com", "loadBalancedZone": "cloud.example.com", "dnsZoneNegTTL": 30}}
	}
	if v.edgeDNSServers == nil {
		v.edgeDNSServers = []string{"1.1.1.1"}
	}
	if v.logLevel == "" {
		v.logLevel = "info"
	}
	if v.providerConfig == "" {
		v.providerConfig = "default"
	}
	extdns := object{
		"enabled":     true,
		"interval":    "20s",
		"labelFilter": "k8gb.absa.oss/dnstype=extdns",
		"logLevel":    "debug",
		"policy":      "sync",
		"txtOwnerId":  "k8gb-" + v.geo,
		"txtPrefix":   "k8gb-" + v.geo + "-",
	}
	maps.Copy(extdns, v.extdns)
	return release(operatorName, helmv1beta1.ReleaseSpecForProviderChart{
		Name:       ptr.To("k8gb"),
		Repository: ptr.To("https://www.k8gb.io"),
		Version:    ptr.To(v.version),
	}, object{
		"k8gb": object{
			"deployCrds":              true,
			"deployRbac":              true,
			"clusterGeoTag":           v.geo,
			"extGslbClustersGeoTags":  v.otherGeos,
			"dnsZones":                v.zones,
			"edgeDNSServers":          v.edgeDNSServers,
			"log":                     object{"format": "simple", "level": v.logLevel},
			"reconcileRequeueSeconds": 30,
			"nsRecordTTL":             30,
			"metricsAddress":          "0.0.0.0:8080",
		},
		"extdns": extdns,
		"coredns": object{
			"serviceType": "LoadBalancer",
			"service":     object{"annotations": v.annotations},
		},
	}, v.providerConfig)
}

// An installCase expects a member with the lowest number to compose its
// heartbeats, the releases and more, and nothing else. In its first reconcile it
// is a leader alone and a standby with peers: k8gb is installed in both cases.
type installCase struct {
	name     string
	me       member
	peers    []member
	k8gb     any  // spec.k8gb; nil leaves it out
	manage   bool // spec.gslb.manage
	releases []object
	more     []object
	observed []object
	reason   any // status.reason, if the case is about it
	cluster  []object
	refs     []object // what the composite resource lists as composed
}

func (c installCase) testCase() testCase {
	xr := composite(c.me, append(c.peers[:len(c.peers):len(c.peers)], c.me), object{
		"gslb": object{"manage": c.manage}, "k8gb": c.k8gb,
	})
	if c.refs != nil {
		xr["spec"].(object)["crossplane"] = object{"resourceRefs": resourceRefs(c.refs)}
	}
	role := "leader"
	if len(c.peers) > 0 { // it has to read them first
		role = "standby"
	}
	resources := append([]object{ownHeartbeat(c.me, role)}, peerHeartbeats(c.peers...)...)
	resources = append(resources, c.releases...)
	resources = append(resources, c.more...)
	want := nothingBut(xr, resources...)
	if c.reason != nil {
		want = alsoStatus(want, status{role: "leader", reason: c.reason})
	}
	return testCase{name: c.name, xr: xr, want: want, observed: c.observed, cluster: c.cluster}
}

// k8gbCases are about the two Helm releases of the k8gb install. A release that
// drops out of the render is uninstalled, and k8gb takes the CRD of the Gslbs
// with it. So the cases pin when both are there as strictly as what is in them.
func k8gbCases() []testCase {
	me := member{id: "cp-a", provider: "aws", region: "eu-north-1", geoTag: "us", priority: 1}
	both := []object{
		nginxRelease(loadBalancer, "default"),
		k8gbValues{geo: "us", annotations: loadBalancer}.release(),
	}
	secretKey := func(name, key string) object {
		return object{"name": name, "valueFrom": object{"secretKeyRef": object{"name": "route53", "key": key}}}
	}
	// Only temporary credentials have one.
	sessionToken := object{"name": "AWS_SESSION_TOKEN", "valueFrom": object{"secretKeyRef": object{
		"name": "route53", "key": "session_token", "optional": true,
	}}}

	cases := []installCase{
		// Every field given, for a member in AWS: its load balancers are NLBs. The
		// tags of the other geos are sorted, each once, without the member's own.
		// With always a k8gb that is there already doesn't matter.
		{
			name: "k8gb-with-every-field",
			me:   me,
			peers: []member{
				{id: "cp-b", provider: "aws", region: "sa-east-1", geoTag: "sa", priority: 2},
				{id: "cp-c", provider: "aws", region: "ap-south-1", geoTag: "ap", priority: 3},
				{id: "cp-d", provider: "aws", region: "us-east-1", geoTag: "us", priority: 4},
				{id: "cp-e", provider: "aws", region: "sa-west-1", geoTag: "sa", priority: 5},
				{id: "cp-f", provider: "aws", region: "eu-west-1", geoTag: "eu", priority: 6},
			},
			k8gb: object{
				"install":                "always",
				"version":                "v0.14.0",
				"helmProviderConfigName": "helm-eu",
				"dnsZones": []object{
					{"parentZone": "example.org", "loadBalancedZone": "app.example.org", "negTTL": 45},
					// negTTL has a default.
					{"parentZone": "example.net", "loadBalancedZone": "app.example.net"},
				},
				"edgeDNSServers":              []string{"9.9.9.9", "8.8.8.8"},
				"logLevel":                    "warn",
				"dnsProvider":                 "aws",
				"extdnsCredentialsSecretName": "route53",
			},
			cluster: userGslbs(serving()),
			releases: []object{
				nginxRelease(loadBalancer, "helm-eu"),
				k8gbValues{
					version:     "v0.14.0",
					geo:         "us",
					otherGeos:   "ap,eu,sa",
					annotations: loadBalancer,
					// The chart has another name for negTTL, and ignores an unknown key of
					// a zone.
					zones: []object{
						{"parentZone": "example.org", "loadBalancedZone": "app.example.org", "dnsZoneNegTTL": 45},
						{"parentZone": "example.net", "loadBalancedZone": "app.example.net", "dnsZoneNegTTL": 30},
					},
					edgeDNSServers: []string{"9.9.9.9", "8.8.8.8"},
					logLevel:       "warn",
					extdns: object{
						"provider":      object{"name": "aws"},
						"domainFilters": []string{"example.org", "example.net"},
						"env": []object{
							{"name": "AWS_DEFAULT_REGION", "value": "eu-north-1"},
							secretKey("AWS_ACCESS_KEY_ID", "access_key_id"),
							secretKey("AWS_SECRET_ACCESS_KEY", "secret_access_key"),
							sessionToken,
						},
					},
					providerConfig: "helm-eu",
				}.release(),
			},
		},

		// Without spec.k8gb it is installed too. No other cloud needs an annotation.
		{
			name: "k8gb-with-no-field-on-azure",
			me:   member{id: "cp-az", provider: "azure", region: "eastus", geoTag: "us", priority: 1},
			releases: []object{
				nginxRelease(object{}, "default"),
				k8gbValues{geo: "us", annotations: object{}}.release(),
			},
		},

		// Route53 without a Secret: external-dns takes the identity of its Pod.
		{
			name: "k8gb-route53-without-a-secret-on-gcp",
			me:   member{id: "cp-gcp", provider: "gcp", region: "us-east4", geoTag: "na", priority: 1},
			k8gb: object{"dnsProvider": "aws"},
			releases: []object{
				nginxRelease(object{}, "default"),
				k8gbValues{geo: "na", annotations: object{}, extdns: object{
					"provider": object{"name": "aws"}, "domainFilters": []string{"example.com"},
				}}.release(),
			},
		},

		// The variables are AWS's: another DNS provider doesn't get them. Without a
		// zone there is nothing to filter by.
		{
			name: "k8gb-other-dns-provider-without-zones",
			me:   me,
			k8gb: object{"dnsProvider": "cloudflare", "dnsZones": []object{}, "extdnsCredentialsSecretName": "cloudflare"},
			releases: []object{
				nginxRelease(loadBalancer, "default"),
				k8gbValues{geo: "us", annotations: loadBalancer, zones: []object{}, extdns: object{
					"provider": object{"name": "cloudflare"},
				}}.release(),
			},
		},

		// never renders neither, whatever is observed.
		{
			name: "k8gb-never",
			me:   me,
			k8gb: object{"install": "never"},
			observed: []object{
				observedRelease(operatorName, false), observedRelease(ingressName, true),
			},
		},

		// auto installs where there is no k8gb, which the missing CRD of the Gslbs
		// shows.
		{
			name:     "k8gb-auto-without-a-k8gb",
			me:       me,
			k8gb:     object{"install": "auto"},
			releases: both,
		},

		// auto leaves a k8gb alone that it didn't install, whether or not there is a
		// Gslb. Nor does it make a Gslb there.
		{
			name:    "k8gb-auto-with-a-k8gb-of-someone-else",
			me:      me,
			k8gb:    object{"install": "auto"},
			cluster: k8gbWith(),
		},
		{
			name:    "k8gb-auto-with-a-k8gb-and-a-gslb-of-someone-else",
			me:      me,
			k8gb:    object{"install": "auto"},
			cluster: userGslbs(serving()),
		},
		{
			name:    "k8gb-auto-with-a-k8gb-of-someone-else-and-a-gslb-to-manage",
			me:      me,
			k8gb:    object{"install": "auto"},
			manage:  true,
			cluster: k8gbWith(),
			reason:  leads + "; no Gslb is created, because this package didn't install the k8gb that is there",
		},
		// It may have the group k8gb.io only.
		{
			name:    "k8gb-auto-with-a-k8gb-of-someone-else-without-the-old-group",
			me:      me,
			k8gb:    object{"install": "auto"},
			cluster: []object{gslbCRDOf(k8gbIO, true)},
		},
		// It may still be coming up.
		{
			name:    "k8gb-auto-with-a-k8gb-of-someone-else-that-is-new",
			me:      me,
			k8gb:    object{"install": "auto"},
			cluster: []object{gslbCRD(false)},
		},

		// What auto did install stays, although it has brought the CRD too: one of
		// its objects is enough to know, since another one can be missing from what
		// is observed for a moment.
		{
			name:     "k8gb-stays-with-everything-observed",
			me:       me,
			k8gb:     object{"install": "auto"},
			manage:   true,
			cluster:  k8gbWith(),
			observed: []object{observedRelease(operatorName, true), observedRelease(ingressName, true), observedOwnGslb(serving())},
			releases: both,
			more:     []object{gslb{strategy: object{"type": "failover", "primaryGeoTag": "us"}}.composed()},
		},
		{
			name:     "k8gb-stays-with-only-the-operator-observed",
			me:       me,
			k8gb:     object{"install": "auto"},
			cluster:  userGslbs(serving()),
			observed: []object{observedRelease(operatorName, false)},
			releases: both,
		},
		{
			name:     "k8gb-stays-with-only-the-ingress-observed",
			me:       me,
			k8gb:     object{"install": "auto"},
			cluster:  userGslbs(serving()),
			observed: []object{observedRelease(ingressName, true)},
			releases: both,
		},
		// The Gslb stays as well, although the operator isn't known to be ready.
		{
			name:     "k8gb-stays-with-only-the-gslb-observed",
			me:       me,
			k8gb:     object{"install": "auto"},
			manage:   true,
			cluster:  k8gbWith(),
			observed: []object{observedOwnGslb(serving())},
			releases: both,
			more:     []object{gslb{strategy: object{"type": "failover", "primaryGeoTag": "us"}}.composed()},
		},
		// Nor does a migration remove it: it stays what it is, and its successor only
		// has the say. The verdict of the old one would make this member a standby.
		{
			name:    "k8gb-stays-with-a-migrated-gslb",
			me:      me,
			k8gb:    object{"install": "auto"},
			manage:  true,
			cluster: k8gbWithBothGroups(successorOfOwnGslb(serving())),
			observed: []object{
				observedRelease(operatorName, true), observedRelease(ingressName, true),
				migrated(observedOwnGslb(active(object{hostname: unhealthy}))),
			},
			reason:   leads,
			releases: both,
			more:     []object{gslb{strategy: object{"type": "failover", "primaryGeoTag": "us"}}.composed()},
		},
		// Nothing is observed, and the composite resource still lists a release.
		{
			name:     "k8gb-stays-with-nothing-observed",
			me:       me,
			k8gb:     object{"install": "auto"},
			cluster:  userGslbs(serving()),
			refs:     []object{observedRelease(operatorName, true)},
			releases: both,
		},
	}

	out := make([]testCase, len(cases))
	for i, c := range cases {
		out[i] = c.testCase()
	}
	return out
}
