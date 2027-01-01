package main

import (
	"fmt"
	"strconv"
)

// heartbeatCases are about the heartbeats: the member's own one, which it
// writes, and one per peer, which it only observes. Peers find each other by
// these names, tags and values alone.
func heartbeatCases() []testCase {
	aws := member{id: "aws-1", provider: "aws", region: "eu-north-1", geoTag: "us", priority: 1}
	azure := member{id: "az-1", provider: "azure", region: "westeurope", geoTag: "us", priority: 1}
	gcp := member{id: "gcp-1", provider: "gcp", region: "europe-west4", geoTag: "us", priority: 1}

	// The member's own entry in the list can have a providerConfigName as well.
	// That one is for its peers, and it doesn't use it.
	awsForPeers := aws
	awsForPeers.providerConfigName = "for-the-peers"

	cases := []testCase{
		// Every cloud as the member itself, and as a peer with a providerConfigName
		// of its own and without one.
		setOfThreeClouds("heartbeats-of-an-aws-member", awsForPeers,
			member{id: "aws-2", provider: "aws", region: "ap-south-1", geoTag: "us", priority: 2},
			member{id: "az-3", provider: "azure", region: "eastus", geoTag: "us", priority: 3, providerConfigName: "azure-3"},
			member{id: "gcp-4", provider: "gcp", region: "us-east4", geoTag: "us", priority: 4}),
		setOfThreeClouds("heartbeats-of-an-azure-member", azure,
			member{id: "az-2", provider: "azure", region: "northeurope", geoTag: "us", priority: 2},
			member{id: "gcp-3", provider: "gcp", region: "us-east4", geoTag: "us", priority: 3, providerConfigName: "gcp-3"},
			member{id: "aws-4", provider: "aws", region: "ap-south-1", geoTag: "us", priority: 4}),
		setOfThreeClouds("heartbeats-of-a-gcp-member", gcp,
			member{id: "gcp-2", provider: "gcp", region: "asia-east1", geoTag: "us", priority: 2},
			member{id: "aws-3", provider: "aws", region: "ap-south-1", geoTag: "us", priority: 3, providerConfigName: "aws-3"},
			member{id: "az-4", provider: "azure", region: "northeurope", geoTag: "us", priority: 4}),

		customLivenessKey(),

		// How often the provider reads the peers follows from the times of the set.
		// By default it is a minute (see heartbeat.peer).
		pollInterval("heartbeats-read-with-the-shortest-times", 30, 10, "1m0s"),
		pollInterval("heartbeats-read-with-a-long-freshness-ttl", 1860, 60, "3m0s"),
		pollInterval("heartbeats-read-with-a-long-write-throttle", 1860, 660, "2m0s"),
		pollInterval("heartbeats-read-at-least-every-ten-minutes", 86400, 60, "10m0s"),
	}

	// The write throttle: a recent heartbeat with the same role stays as it is, so
	// that a reconcile doesn't change the object. Another role is written at once.
	for _, me := range []member{aws, azure, gcp} {
		cases = append(cases,
			throttle{
				name:     me.provider + "-heartbeat-recent-is-kept",
				observed: observedOwnHeartbeat(me, farFuture, "leader"),
				kept:     farFuture,
			}.testCase(me),
			throttle{
				name:     me.provider + "-heartbeat-with-another-role-is-written",
				observed: observedOwnHeartbeat(me, farFuture, "standby"),
			}.testCase(me),
			throttle{
				name:     me.provider + "-heartbeat-old-is-written",
				observed: observedOwnHeartbeat(me, longAgo, "leader"),
			}.testCase(me),
			throttle{
				name:     me.provider + "-heartbeat-within-write-throttle-is-kept",
				spec:     object{"heartbeat": object{"writeThrottleSeconds": 999999999}},
				observed: observedOwnHeartbeat(me, longAgo, "leader"),
				kept:     longAgo,
			}.testCase(me),
		)
	}

	// What is no time counts as no heartbeat: a new one is written.
	for _, text := range []string{"inf", "nan"} {
		cases = append(cases, throttle{
			name:     fmt.Sprintf("heartbeat-with-%s-for-a-time-is-written", text),
			observed: observedOwnHeartbeat(aws, text, "leader"),
		}.testCase(aws))
	}
	return cases
}

// setOfThreeClouds expects the heartbeats of me and its peers. The peer with a
// providerConfigName is read with that one, everything else with the one of the
// set, the member's own heartbeat included.
func setOfThreeClouds(name string, me member, peers ...member) testCase {
	const ofTheSet = "heartbeats"
	xr := composite(me, append([]member{me}, peers...), object{"providerConfigName": ofTheSet})
	heartbeats := []object{heartbeat{owner: me, providerConfig: ofTheSet}.own("leader")}
	for _, p := range peers {
		config := p.providerConfigName
		if config == "" {
			config = ofTheSet
		}
		heartbeats = append(heartbeats, heartbeat{owner: p, providerConfig: config}.peer())
	}
	return testCase{
		name:  name,
		xr:    xr,
		want:  alsoStatus(nothingBut(xr, heartbeats...), status{role: "leader", reason: leads, peers: peersIn(unreadable, peers...)}),
		prior: leading(),
	}
}

// customLivenessKey: a livenessKey of one's own is the key that is written, and
// the only one that is read. The peer that has just the default key can't be
// read.
func customLivenessKey() testCase {
	const key = "beat-epoch"
	me := member{id: "aws-3", provider: "aws", region: "us-west-2", geoTag: "us", priority: 3}
	withKey := member{id: "az-1", provider: "azure", region: "eastus", geoTag: "us", priority: 1}
	withDefaultKey := member{id: "gcp-2", provider: "gcp", region: "us-east4", geoTag: "us", priority: 2}

	xr := composite(me, []member{withKey, withDefaultKey, me}, object{
		"heartbeat": object{"freshnessTTLSeconds": alwaysFresh["freshnessTTLSeconds"], "livenessKey": key},
	})
	return testCase{
		name: "heartbeat-with-a-custom-liveness-key",
		xr:   xr,
		want: alsoStatus(
			nothingBut(xr,
				heartbeat{owner: me, livenessKey: key, epoch: strconv.Itoa(farFuture)}.own("standby"),
				heartbeat{owner: withKey, pollInterval: "10m0s"}.peer(),
				heartbeat{owner: withDefaultKey, pollInterval: "10m0s"}.peer()),
			status{
				role: "standby",
				reason: "higher-priority leader(s) still active: ['az-1']; " +
					"higher-priority peer(s) unreadable, holding standby (fail-safe): ['gcp-2']",
				epoch: farFuture,
				peers: []peer{{withKey, alive}, {withDefaultKey, unreadable}},
			}),
		observed: []object{
			observedHeartbeatAs(ownHeartbeatName, me, farFuture, "standby", key),
			observedHeartbeatAs(fmt.Sprintf(peerHeartbeatName, withKey.id), withKey, longAgo, "leader", key),
			observedHeartbeat(withDefaultKey, longAgo, "leader"),
		},
	}
}

// pollInterval expects the provider to read the heartbeat of a peer that often,
// in every cloud, and the member's own one, which it writes, as often as
// everything else.
func pollInterval(name string, freshnessTTL, writeThrottle int, want string) testCase {
	me := member{id: "aws-1", provider: "aws", region: "us-west-2", geoTag: "us", priority: 1}
	peers := []member{
		{id: "aws-2", provider: "aws", region: "us-east-1", geoTag: "us", priority: 2},
		{id: "az-3", provider: "azure", region: "eastus", geoTag: "us", priority: 3},
		{id: "gcp-4", provider: "gcp", region: "us-east4", geoTag: "us", priority: 4},
	}
	xr := composite(me, append([]member{me}, peers...), object{
		"heartbeat": object{"freshnessTTLSeconds": freshnessTTL, "writeThrottleSeconds": writeThrottle},
	})
	heartbeats := []object{ownHeartbeat(me, "leader")}
	for _, p := range peers {
		heartbeats = append(heartbeats, heartbeat{owner: p, pollInterval: want}.peer())
	}
	return testCase{name: name, xr: xr, want: nothingBut(xr, heartbeats...), prior: leading()}
}

// A throttle is a case of a leader that finds its own heartbeat.
type throttle struct {
	name     string
	spec     object
	observed object
	kept     int // the time it keeps; 0 if it writes a new one
}

func (t throttle) testCase(me member) testCase {
	own := heartbeat{owner: me}
	s := status{role: "leader", reason: leads}
	if t.kept != 0 {
		own.epoch = strconv.Itoa(t.kept)
		s.epoch = t.kept
	}
	xr := composite(me, []member{me}, t.spec)
	return testCase{
		name:     t.name,
		xr:       xr,
		want:     alsoStatus(nothingBut(xr, own.own("leader")), s),
		observed: []object{t.observed},
	}
}
