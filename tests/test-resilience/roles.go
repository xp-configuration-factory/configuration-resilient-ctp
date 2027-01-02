package main

import (
	"fmt"
	"maps"
)

var (
	memberA     = member{id: "cp-a", provider: "aws", region: "us-east-1", geoTag: "us", priority: 1}
	memberB     = member{id: "cp-b", provider: "aws", region: "us-west-2", geoTag: "us", priority: 2}
	memberAzure = member{id: "cp-az", provider: "azure", region: "eastus", geoTag: "eu", priority: 2}
	memberGCP   = member{id: "cp-gcp", provider: "gcp", region: "asia-southeast1", geoTag: "ap", priority: 3}

	// memberEU is there for its geo tag.
	memberEU = member{id: "cp-b", provider: "aws", region: "eu-west-1", geoTag: "eu", priority: 2}
	// firstAzure is memberAzure with the highest priority.
	firstAzure = member{id: "cp-az", provider: "azure", region: "eastus", geoTag: "eu", priority: 1}

	threeClouds = []member{memberA, memberAzure, memberGCP}
)

// onlyRecent makes a heartbeat from longAgo count as dead, and one from
// farFuture as alive.
var onlyRecent = object{"freshnessTTLSeconds": 1, "writeThrottleSeconds": 1}

// shortHysteresis is over after writeThrottleSeconds.
var shortHysteresis = object{"automatic": true, "hysteresisPeriods": 1}

// smallComposite is a composite resource with the fields in spec and no more
// than the required ones besides. Unlike with composite, k8gb is installed as the
// API's default says.
func smallComposite(me member, members []member, spec object) object {
	full := object{
		"identity": me.identity(),
		"members":  entries(members),
		"gslb":     object{"hostname": hostname, "strategy": "failover"},
	}
	maps.Copy(full, spec)
	return object{
		"apiVersion": xrAPIVersion,
		"kind":       xrKind,
		"metadata":   object{"name": me.id, "namespace": "default"},
		"spec":       full,
	}
}

func withStatus(xr, status object) object {
	xr["status"] = status
	return xr
}

// role expects the member's own heartbeat to have the role.
func role(me member, role string) object {
	k := heartbeatKindOf(me.provider)
	return object{
		"apiVersion": k.apiVersion,
		"kind":       k.kind,
		"metadata":   object{"annotations": object{resourceNameAnnotation: ownHeartbeatName}},
		"spec": object{
			"forProvider": object{k.tagsField: object{"resilient-role": role}},
			// The reference of a namespaced managed resource needs its kind.
			"providerConfigRef": object{"kind": "ProviderConfig"},
		},
	}
}

// announces expects the member's heartbeat to say leader, and the composite
// resource, which other compositions follow, to say standby.
func announces(xr object, me member) []object {
	return []object{
		{
			"apiVersion": xr["apiVersion"],
			"kind":       xr["kind"],
			"metadata":   xr["metadata"],
			"status":     object{"role": "standby", "managementPolicy": []string{"Observe"}},
		},
		role(me, "leader"),
	}
}

// helmRelease expects a release to be there, and these values to be among its
// own.
func helmRelease(name string, values object) object {
	o := object{
		"apiVersion": releaseAPIVersion,
		"kind":       releaseKind,
		"metadata":   object{"annotations": object{resourceNameAnnotation: name}},
	}
	if values != nil {
		o["spec"] = object{"forProvider": object{"values": values}}
	}
	return o
}

// peerObserved is the heartbeat of a peer with its spec, and with the name that
// it has in the cloud.
func peerObserved(owner member, epoch int, role string) object {
	k := heartbeatKindOf(owner.provider)
	region := "region"
	if owner.provider == "azure" {
		region = "location"
	}
	return object{
		"apiVersion": k.apiVersion,
		"kind":       k.kind,
		"metadata": object{
			"name":        "recon-heartbeat-" + owner.id,
			"namespace":   "default",
			"annotations": object{resourceNameAnnotation: fmt.Sprintf(peerHeartbeatName, owner.id)},
		},
		"spec": object{
			"managementPolicies": []string{"Observe"},
			"forProvider":        object{region: owner.region},
		},
		"status": object{
			"atProvider": k.atProvider(false, heartbeatTags(owner, fmt.Sprint(epoch), role, defaultLivenessKey)),
		},
	}
}

// operatorReady is the release of the k8gb operator, which brings the CRD of the
// Gslb.
func operatorReady() object {
	return object{
		"apiVersion": releaseAPIVersion,
		"kind":       releaseKind,
		"metadata": object{
			"name": operatorName, "namespace": "default", "annotations": object{resourceNameAnnotation: operatorName},
		},
		"status": object{"conditions": []object{{"type": "Ready", "status": "True"}}},
	}
}

// ownGslb is the composition's own Gslb, which the function reads from the
// observed composed resources without asking for it.
func ownGslb(status object) object {
	return object{
		"apiVersion": gslbAPIVersion,
		"kind":       gslbKind,
		"metadata": object{
			"name": gslbName, "namespace": "default", "annotations": object{resourceNameAnnotation: gslbName},
		},
		"status": status,
	}
}

// behindUserGslb turns gslb.manage off, and puts k8gb and a Gslb with the
// verdict on the control plane.
func behindUserGslb(c testCase, status object) testCase {
	gslb := maps.Clone(c.xr["spec"].(object)["gslb"].(object))
	gslb["manage"] = false
	c.xr["spec"].(object)["gslb"] = gslb
	c.cluster = k8gbWith(inNamespace("default", userGslb("app", hostname, status)))
	return c
}

// ownHostname is the hostname in the cases with a Gslb or a k8gb of the
// composition's own.
const ownHostname = "app.failover.example.test"

// gslbOn is a spec.gslb for the hostname that the other cases have.
func gslbOn(strategy string) object { return object{"hostname": hostname, "strategy": strategy} }

// servingGeo is the verdict on a geo that is healthy and, with an address of its
// own among the healthy records, active.
func servingGeo() object {
	return gslbStatus(object{hostname: healthy}, hostname, []string{"1.2.3.4"}, []string{"1.2.3.4"})
}

// oneOfThreeGeos is the verdict where the DNS answers with all three geos, of
// which the one with ownIP is this member's.
func oneOfThreeGeos(ownIP string) object {
	return gslbStatus(object{hostname: healthy}, hostname, []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"}, []string{ownIP})
}

// roleCases are the cases that look at the decision alone, and a few that look
// at the install of k8gb and the Gslb.
func roleCases() []testCase {
	recovering := smallComposite(memberA, []member{memberA, memberB}, object{"heartbeat": alwaysFresh})
	formerLeader := withStatus(smallComposite(memberA, []member{memberA, memberB}, object{"heartbeat": alwaysFresh}),
		object{"role": "leader", "selfHeartbeatEpoch": longAgo})
	return []testCase{
		// A set of one member, no peers and no Gslb: it leads.
		{
			name: "leader-alone",
			xr:   smallComposite(memberA, []member{memberA}, nil),
			want: []object{role(memberA, "leader")},
		},

		// A peer with a higher priority is alive: this member only observes.
		{
			name:     "standby-higher-priority-fresh",
			xr:       smallComposite(memberB, []member{memberA, memberB}, object{"heartbeat": alwaysFresh}),
			want:     []object{role(memberB, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "leader")},
		},

		// The peer with the higher priority is dead, but the hysteresis hasn't
		// started before: still a standby.
		{
			name: "failover-candidate-not-yet-promoted",
			xr: smallComposite(memberB, []member{memberA, memberB}, object{
				"heartbeat": onlyRecent, "failback": object{"automatic": true, "hysteresisPeriods": 3},
			}),
			want:     []object{role(memberB, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "leader")},
		},

		// It is dead and the hysteresis is over: this member takes over.
		{
			name: "failover-promote",
			xr: withStatus(smallComposite(memberB, []member{memberA, memberB}, object{
				"heartbeat": onlyRecent, "failback": shortHysteresis,
			}), hasWaited()),
			want:     []object{role(memberB, "leader")},
			observed: []object{peerObserved(memberA, longAgo, "leader")},
		},

		// A primary that recovers waits until the leader with the lower priority
		// has released the leadership.
		{
			name:     "two-phase-handoff-wait",
			xr:       recovering,
			want:     announces(recovering, memberA),
			observed: []object{peerObserved(memberB, longAgo, "leader")},
		},

		// A control plane in Azure, alone. Its own heartbeat is a resource group
		// with the time and the role in its tags.
		{
			name: "azure-leader-alone",
			xr:   smallComposite(memberAzure, []member{memberAzure}, nil),
			want: []object{role(memberAzure, "leader")},
		},

		// A control plane in AWS reads the heartbeat of a peer in Azure, which is
		// alive and has the higher priority: it stays a standby.
		{
			name:     "cross-cloud-standby-behind-azure",
			xr:       smallComposite(memberB, []member{firstAzure, memberB}, object{"heartbeat": alwaysFresh}),
			want:     []object{role(memberB, "standby")},
			observed: []object{peerObserved(firstAzure, longAgo, "leader")},
		},

		// A control plane in GCP, alone. Its own heartbeat is a Cloud Storage
		// bucket with the time and the role in its labels.
		{
			name: "gcp-leader-alone",
			xr:   smallComposite(memberGCP, []member{memberGCP}, nil),
			want: []object{role(memberGCP, "leader")},
		},

		// A control plane in GCP reads the heartbeat of a peer in AWS, which is
		// alive and has the higher priority: it stays a standby.
		{
			name:     "tri-cloud-standby-behind-aws",
			xr:       smallComposite(memberGCP, threeClouds, object{"heartbeat": alwaysFresh}),
			want:     []object{role(memberGCP, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "leader")},
		},

		// No second leader in a set of three or more, the guarantee that matters
		// most. The member in GCP, with priority 3, sees the leader in AWS, with
		// priority 1, dead, but the one in Azure, with priority 2, alive. It defers
		// to that one: only the survivor with the highest priority takes over. With
		// a freshnessTTLSeconds of 1 the time long ago is dead, and the one far in
		// the future alive, since its age is negative.
		{
			name: "tri-cloud-no-double-promote",
			xr:   smallComposite(memberGCP, threeClouds, object{"heartbeat": onlyRecent, "failback": shortHysteresis}),
			want: []object{role(memberGCP, "standby")},
			observed: []object{
				peerObserved(memberA, longAgo, "leader"),       // dead
				peerObserved(memberAzure, farFuture, "leader"), // alive
			},
		},

		// With auto k8gb is installed where there is no Gslb.
		{
			name: "k8gb-install-auto",
			xr: smallComposite(memberA, []member{memberA, memberEU}, object{
				"gslb": gslbOn("roundRobin"),
				"k8gb": object{"install": "auto", "version": "v0.15.0"},
			}),
			want: []object{
				helmRelease(operatorName, object{"k8gb": object{"clusterGeoTag": "us", "extGslbClustersGeoTags": "eu"}}),
				helmRelease(ingressName, nil),
			},
		},

		// What the composition has installed stays once its own Gslb is there. If
		// auto took that Gslb for a sign of someone else's k8gb, it would uninstall
		// k8gb as soon as the Gslb appears. That removes the CRD of the Gslb, and the
		// composite resource can't be reconciled any more.
		{
			name: "k8gb-kept-installed-when-gslb-present",
			xr: smallComposite(memberA, []member{memberA}, object{
				"gslb": object{"hostname": ownHostname, "strategy": "failover", "manage": true},
				"k8gb": object{"install": "auto"},
			}),
			want: []object{helmRelease(operatorName, nil)},
			observed: []object{
				operatorReady(),
				ownGslb(gslbStatus(object{ownHostname: healthy}, ownHostname, []string{"1.2.3.4"}, []string{"1.2.3.4"})),
			},
		},

		// With Route53 the values of external-dns get the provider and the
		// domainFilters, which come from the dnsZones of the composite resource: no
		// domain is hard-coded.
		{
			name: "k8gb-install-route53-extdns",
			xr: smallComposite(memberA, []member{memberA, memberEU}, object{
				"gslb": object{"hostname": "failover.gslb.example.test", "strategy": "failover"},
				"k8gb": object{
					"install":                     "always",
					"version":                     "v0.15.0",
					"dnsProvider":                 "aws",
					"extdnsCredentialsSecretName": "extdns-aws",
					"dnsZones": []object{{
						"parentZone": "gslb.example.test", "loadBalancedZone": "failover.gslb.example.test", "negTTL": 30,
					}},
				},
			}),
			want: []object{helmRelease(operatorName, object{"extdns": object{
				"provider": object{"name": "aws"}, "domainFilters": []string{"gslb.example.test"},
			}})},
		},

		// The Gslb is made once the operator's release is ready, and the demo app
		// behind it as well.
		{
			name: "gslb-created-when-operator-ready",
			xr: smallComposite(memberA, []member{memberA}, object{
				"gslb": object{"hostname": ownHostname, "strategy": "failover", "manage": true, "demoApp": true},
			}),
			want: []object{
				{
					"apiVersion": gslbAPIVersion,
					"kind":       gslbKind,
					"metadata":   object{"annotations": object{resourceNameAnnotation: gslbName}},
					"spec":       object{"strategy": object{"type": "failover", "primaryGeoTag": "us"}},
				},
				{
					"apiVersion": "v1",
					"kind":       "Service",
					"metadata":   object{"annotations": object{resourceNameAnnotation: demoServiceName}},
				},
			},
			observed: []object{operatorReady()},
		},

		// Without the operator's release there is no CRD for a Gslb yet. That
		// doesn't keep the member from leading.
		{
			name: "gslb-not-created-before-k8gb-ready",
			xr: smallComposite(memberA, []member{memberA}, object{
				"gslb": object{"hostname": ownHostname, "strategy": "failover", "manage": true},
			}),
			want: []object{role(memberA, "leader")},
		},

		// The composition's own Gslb decides too, without being asked for: it is
		// unhealthy, so the member steps down.
		{
			name: "gslb-unhealthy-from-composed-observed",
			xr: smallComposite(memberA, []member{memberA}, object{
				"gslb": object{"hostname": ownHostname, "strategy": "failover", "manage": true, "demoApp": true},
			}),
			want: []object{role(memberA, "standby")},
			observed: []object{
				operatorReady(),
				ownGslb(gslbStatus(object{ownHostname: unhealthy}, ownHostname, []string{}, []string{"1.2.3.4"})),
			},
		},

		// --- Where there is a Gslb, it is the first signal --------------------

		// Healthy and active: the exposed addresses of this cluster are among the
		// healthy records. The member leads.
		behindUserGslb(testCase{
			name: "gslb-healthy-active-leader",
			xr:   smallComposite(memberA, []member{memberA}, nil),
			want: []object{role(memberA, "leader")},
		}, servingGeo()),

		// Unhealthy: it steps down although there is no peer. This is the failure
		// that the election is there for.
		behindUserGslb(testCase{
			name: "gslb-unhealthy-standby",
			xr:   smallComposite(memberA, []member{memberA}, nil),
			want: []object{role(memberA, "standby")},
		}, gslbStatus(object{hostname: unhealthy}, hostname, []string{}, []string{"1.2.3.4"})),

		// Healthy, but the traffic goes to another geo: the exposed addresses aren't
		// among the healthy records. The passive geo of a failover is a standby.
		behindUserGslb(testCase{
			name: "gslb-healthy-not-active-standby",
			xr:   smallComposite(memberA, []member{memberA}, nil),
			want: []object{role(memberA, "standby")},
		}, gslbStatus(object{hostname: healthy}, hostname, []string{"9.9.9.9"}, []string{"1.2.3.4"})),

		// --- A peer with a higher priority that is alive ----------------------
		//
		// It holds this member, unless k8gb says here that this geo is the active
		// one of a failover. What the peer's heartbeat says of its role, which can
		// be late, is never enough on its own.

		// The peer has stepped down because its own geo is unhealthy, and k8gb has
		// failed over to this one. So this member takes over. If a living peer held
		// it whatever the peer's role is, it would be a standby for good, and the
		// set would have no leader.
		behindUserGslb(testCase{
			name: "promote-past-stepped-down-higher-peer",
			xr: withStatus(smallComposite(memberB, []member{memberA, memberB}, object{
				"heartbeat": object{"freshnessTTLSeconds": 999999999, "writeThrottleSeconds": 1}, "failback": shortHysteresis,
			}), hasWaited()),
			want:     []object{role(memberB, "leader")},
			observed: []object{peerObserved(memberA, longAgo, "standby")},
		}, servingGeo()),

		// A leader that died and comes back. It has the highest priority, and its
		// status still says that it leads, but its own last heartbeat is old, far
		// older than the hysteresis. In the meantime a peer with a lower priority has
		// taken over, and it still leads. So the old role doesn't count as leading
		// without a break: the member waits as a standby until the peer has released
		// the leadership. Otherwise both would lead.
		{
			name:     "recovered-former-leader-holds-for-interim-leader",
			xr:       formerLeader,
			want:     announces(formerLeader, memberA),
			observed: []object{peerObserved(memberB, longAgo, "leader")},
		},

		// This geo is the active one, but the peer with the higher priority is
		// alive and still says that it leads. That is how it looks when only the
		// health checks between the geos are cut off: each k8gb then calls its own
		// geo active. The heartbeat is the independent signal that prevents a second
		// leader, so it is looked at before k8gb's. The hysteresis is over, so it is
		// the peer's role that holds this member and not the time.
		behindUserGslb(testCase{
			name: "hold-standby-when-higher-peer-still-leader",
			xr: withStatus(smallComposite(memberB, []member{memberA, memberB}, object{
				"heartbeat": object{"freshnessTTLSeconds": 999999999, "writeThrottleSeconds": 1}, "failback": shortHysteresis,
			}), hasWaited()),
			want:     []object{role(memberB, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "leader")},
		}, servingGeo()),

		// Without a Gslb only the priorities and the heartbeats decide. Nothing else
		// says that there is one active geo only, so a living peer holds this member
		// whatever its role is, also after it has stepped down.
		{
			name:     "permissive-holds-fresh-higher-peer-regardless-of-role",
			xr:       smallComposite(memberB, []member{memberA, memberB}, object{"heartbeat": alwaysFresh}),
			want:     []object{role(memberB, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "standby")},
		},

		// With roundRobin every healthy geo is active, so that this one is says
		// nothing about the peer: it still holds this member.
		behindUserGslb(testCase{
			name: "roundrobin-holds-fresh-stepped-down-higher-peer",
			xr: withStatus(smallComposite(memberB, []member{memberA, memberB}, object{
				"gslb":      gslbOn("roundRobin"),
				"heartbeat": object{"freshnessTTLSeconds": 999999999, "writeThrottleSeconds": 1},
				"failback":  shortHysteresis,
			}), hasWaited()),
			want:     []object{role(memberB, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "standby")},
		}, servingGeo()),

		// --- All geos active, and exactly one leader --------------------------
		//
		// With roundRobin and geoip every healthy geo is active for the traffic. So
		// k8gb excludes nobody, and the priorities and the heartbeats alone see to it
		// that one member leads: the living one with the highest priority. Every
		// other one only observes, although its geo is active. The set has three
		// geos: us with priority 1, eu with 2 and ap with 3.

		// The highest priority leads.
		behindUserGslb(testCase{
			name: "active-active-roundrobin-highest-priority-leads",
			xr:   withStatus(smallComposite(memberA, threeClouds, object{"gslb": gslbOn("roundRobin")}), announced()),
			want: []object{role(memberA, "leader")},
		}, oneOfThreeGeos("1.1.1.1")),

		// The one in the middle is active and doesn't lead, as the one above it is
		// alive and leads.
		behindUserGslb(testCase{
			name: "active-active-roundrobin-active-but-not-leader",
			xr: smallComposite(memberAzure, threeClouds, object{
				"gslb": gslbOn("roundRobin"), "heartbeat": alwaysFresh,
			}),
			want:     []object{role(memberAzure, "standby")},
			observed: []object{peerObserved(memberA, longAgo, "leader")},
		}, oneOfThreeGeos("2.2.2.2")),

		// The lowest doesn't take over while one above it is alive, whatever the
		// role of that one is: the first leads, the second has stepped down.
		behindUserGslb(testCase{
			name: "active-active-geoip-lowest-priority-holds",
			xr: smallComposite(memberGCP, threeClouds, object{
				"gslb": gslbOn("geoip"), "heartbeat": alwaysFresh,
			}),
			want: []object{role(memberGCP, "standby")},
			observed: []object{
				peerObserved(memberA, longAgo, "leader"),
				peerObserved(memberAzure, longAgo, "standby"),
			},
		}, oneOfThreeGeos("3.3.3.3")),

		// Still one leader after the first has died: the second is alive and leads,
		// so the third defers to it.
		behindUserGslb(testCase{
			name: "active-active-no-double-promote-after-failure",
			xr: smallComposite(memberGCP, threeClouds, object{
				"gslb": gslbOn("roundRobin"), "heartbeat": onlyRecent, "failback": shortHysteresis,
			}),
			want: []object{role(memberGCP, "standby")},
			observed: []object{
				peerObserved(memberA, longAgo, "leader"),       // dead
				peerObserved(memberAzure, farFuture, "leader"), // alive
			},
		}, oneOfThreeGeos("3.3.3.3")),
	}
}
