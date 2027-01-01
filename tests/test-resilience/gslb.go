package main

var (
	gslbMember  = member{id: "cp-b", provider: "aws", region: "us-east-1", geoTag: "us", priority: 2}
	gslbHighest = member{id: "cp-a", provider: "azure", region: "westeurope", geoTag: "eu", priority: 1}
	gslbLowest  = member{id: "cp-c", provider: "gcp", region: "asia-east1", geoTag: "ap", priority: 3}
)

// gslbCases are about the Gslb that the composition makes itself, and the demo
// app behind it.
func gslbCases() []testCase {
	ready, notReady := observedRelease(operatorName, true), observedRelease(operatorName, false)
	alone := []member{gslbMember}
	return []testCase{
		// With failover the member with the lowest priority number is the primary
		// geo, wherever it is in the list: DNS and the election prefer the same one.
		gslbCase("gslb-failover", []member{gslbLowest, gslbMember, gslbHighest}, ready,
			object{"hostname": "shop.example.org", "ingressClassName": "traefik", "backendServiceName": "shop"},
			gslb{
				strategy: object{"type": "failover", "primaryGeoTag": "eu"},
				hostname: "shop.example.org", ingressClass: "traefik", service: "shop",
			}.composed()),

		// A composite resource without a strategy is one with failover.
		failoverCase("gslb-strategy-failover", "failover"),
		failoverCase("gslb-strategy-left-out", nil),

		// The other strategies have no primary geo.
		gslbCase("gslb-round-robin", alone, ready, object{"strategy": "roundRobin"},
			gslb{strategy: object{"type": "roundRobin"}}.composed()),
		gslbCase("gslb-geoip", alone, ready, object{"strategy": "geoip"},
			gslb{strategy: object{"type": "geoip"}}.composed()),

		// The demo app takes the place of the Service of one's own.
		gslbCase("gslb-demo-app", alone, ready, object{"demoApp": true, "backendServiceName": "shop"},
			append([]object{gslb{
				strategy: object{"type": "failover", "primaryGeoTag": "us"}, service: demoServiceName,
			}.composed()}, demoApp()...)...),

		// The demo app belongs to the Gslb: without one there is none.
		gslbCase("gslb-not-managed", alone, ready, object{"manage": false, "demoApp": true}),

		// Until the operator is ready the CRD of the Gslb may be missing.
		gslbCase("gslb-waits-for-the-operator", alone, notReady, object{"demoApp": true}),
	}
}

// gslbCase expects the member's heartbeats and the resources, and nothing else.
// The member is a leader alone and a standby behind a peer with a higher
// priority: the Gslb is made in both cases. k8gb is there, and this composite
// resource doesn't install it.
func gslbCase(name string, members []member, operator, spec object, resources ...object) testCase {
	role := "leader"
	var peers []member
	for _, m := range members {
		if m == gslbMember {
			continue
		}
		peers = append(peers, m)
		if m.priority < gslbMember.priority {
			role = "standby"
		}
	}
	xr := composite(gslbMember, members, object{"gslb": spec})
	heartbeats := append([]object{ownHeartbeat(gslbMember, role)}, peerHeartbeats(peers...)...)
	return testCase{
		name:     name,
		xr:       xr,
		want:     nothingBut(xr, append(heartbeats, resources...)...),
		observed: []object{operator},
	}
}

// failoverCase expects both effects of failover: the Gslb has a primary geo, and
// the member whose geo is the active one leads although a peer with a higher
// priority can't be read. The composite resource has the strategy, whether it
// was given or, with nil, not.
func failoverCase(name string, strategy any) testCase {
	xr := composite(gslbMember, []member{gslbHighest, gslbMember}, object{"gslb": object{"strategy": strategy}})
	want := alsoStatus(
		nothingBut(xr,
			ownHeartbeat(gslbMember, "leader"),
			heartbeat{owner: gslbHighest}.peer(),
			gslb{strategy: object{"type": "failover", "primaryGeoTag": "eu"}}.composed()),
		status{role: "leader", reason: leads, handoff: newTime, peers: []peer{{gslbHighest, unreadable}}})
	want[0]["spec"].(object)["gslb"] = object{"strategy": "failover"}
	return testCase{
		name:     name,
		xr:       xr,
		want:     want,
		prior:    object{"role": "standby", "promotionCandidateSince": "1"},
		observed: []object{observedRelease(operatorName, true), observedOwnGslb(serving())},
	}
}
