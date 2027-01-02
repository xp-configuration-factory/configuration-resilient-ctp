package main

import (
	"maps"
	"strconv"
)

// An electionCase is about who leads, and expects the whole status that says so:
// status.role and status.managementPolicy are what other compositions follow,
// status.reason is what users read.
type electionCase struct {
	name     string
	me       member
	members  []member
	spec     object // see composite
	prior    object
	observed []object
	cluster  []object // Gslbs here are the user's: gslb.manage is false then
	want     status
}

func (c electionCase) testCase() testCase {
	spec, gslb := object{}, object{}
	if c.cluster != nil {
		gslb["manage"] = false
	}
	maps.Copy(spec, c.spec)
	if given, ok := c.spec["gslb"].(object); ok {
		maps.Copy(gslb, given)
	}
	spec["gslb"] = gslb
	xr := composite(c.me, c.members, spec)
	heartbeatRole := c.want.role
	if c.want.announcedSince != nil {
		heartbeatRole = "leader"
	}
	return testCase{
		name:     c.name,
		xr:       xr,
		want:     []object{compositeWith(xr, c.want), ownHeartbeat(c.me, heartbeatRole)},
		prior:    c.prior,
		observed: c.observed,
		cluster:  c.cluster,
	}
}

// otherGslb is a Gslb for another hostname, whose DNS answers lead to this geo.
func otherGslb(name, health string) object {
	const host = "other.example.com"
	return userGslb(name, host, gslbStatus(object{host: health}, host, []string{"192.0.2.1"}, []string{"192.0.2.1"}))
}

func withoutHost(gslb object) object {
	gslb["spec"].(object)["ingress"] = object{}
	return gslb
}

func electionCases() []testCase {
	first := member{id: "cp-a", provider: "aws", region: "us-east-1", geoTag: "us", priority: 1}
	second := member{id: "cp-b", provider: "azure", region: "eastus", geoTag: "eu", priority: 2}
	third := member{id: "cp-c", provider: "gcp", region: "us-east4", geoTag: "ap", priority: 3}
	fourth := member{id: "cp-d", provider: "aws", region: "ap-south-1", geoTag: "in", priority: 4}
	fifth := member{id: "cp-e", provider: "aws", region: "sa-east-1", geoTag: "sa", priority: 5}

	const (
		handoff          = "2020-02-03T04:05:06Z"
		firstUnreadable  = "higher-priority peer(s) unreadable, holding standby (fail-safe): ['cp-a']"
		startsHysteresis = "promotion candidate; starting hysteresis"
		startsToReturn   = "announcing to the other members that this member takes over: 0s/240s"
		announces        = "['cp-b'] didn't take over; announcing that this member does: 0s/240s"
	)

	cases := []electionCase{
		// --- The role changes, or it doesn't ----------------------------------

		// The first reconcile: there was no role before, so nothing was handed
		// over.
		{
			name: "first-reconcile-leader", me: first, members: []member{first},
			want: status{role: "leader", reason: leads},
		},
		{
			name: "leader-stays-leader", me: first, members: []member{first},
			prior: object{"role": "leader", "lastHandoffTime": handoff},
			want:  status{role: "leader", reason: leads, handoff: handoff},
		},
		{
			name: "standby-stays-standby", me: second, members: []member{first, second},
			spec:     object{"heartbeat": alwaysFresh},
			prior:    object{"role": "standby", "lastHandoffTime": handoff},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: "higher-priority leader(s) still active: ['cp-a']",
				peers: []peer{{first, alive}}, handoff: handoff,
			},
		},

		// A leader whose geo k8gb calls unhealthy steps down.
		{
			name: "unhealthy-leader-steps-down", me: first, members: []member{first, second},
			prior:   object{"role": "leader", "lastHandoffTime": handoff},
			cluster: userGslbs(active(object{hostname: healthy, "api.cloud.example.com": unhealthy})),
			want: status{
				role: "standby", reason: "GSLB not eligible (healthy=False, active=True)",
				unhealthy: true, peers: []peer{{second, unreadable}}, handoff: newTime,
			},
		},

		// The peer with the higher priority is dead and the hysteresis is over.
		{
			name: "standby-takes-over", me: second, members: []member{first, second},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": "1", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want:     status{role: "leader", reason: leads, peers: []peer{{first, dead}}, handoff: newTime},
		},

		// It keeps the leadership while the peer is dead. Its own last heartbeat is
		// recent, so it has led without a break and needs no second hysteresis.
		{
			name: "interim-leader-stays-leader", me: second, members: []member{first, second},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want:     status{role: "leader", reason: leads, peers: []peer{{first, dead}}, handoff: handoff},
		},

		// With an old heartbeat it was gone for a while. Another member may have
		// taken over in the meantime, so it goes through the hysteresis again.
		{
			name: "returning-interim-leader-starts-hysteresis", me: second, members: []member{first, second},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: startsHysteresis,
				candidateSince: newEpochString, peers: []peer{{first, dead}}, handoff: newTime,
			},
		},

		// Its heartbeat is older than the hysteresis, 60 seconds, in normal operation
		// too. For the others it is alive, by freshnessTTLSeconds, so none of them has
		// taken over. Here that time is between the ages of the two heartbeats.
		{
			name: "interim-leader-stays-leader-with-a-short-hysteresis", me: second, members: []member{first, second},
			spec: object{"heartbeat": object{"freshnessTTLSeconds": 450000000}, "failback": shortHysteresis},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(first, 1300000000, "leader"), observedOwnHeartbeat(second, longAgo, "leader")},
			want:     status{role: "leader", reason: leads, peers: []peer{{first, dead}}, handoff: handoff},
		},

		// With the shortest times that the API accepts, and an old heartbeat: for the
		// others it was dead.
		{
			name: "returning-interim-leader-starts-the-shortest-hysteresis", me: second, members: []member{first, second},
			spec: object{
				"heartbeat": object{"freshnessTTLSeconds": 30, "writeThrottleSeconds": 10}, "failback": shortHysteresis,
			},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedOwnHeartbeat(second, longAgo, "leader")},
			want: status{
				role: "standby", reason: startsHysteresis,
				candidateSince: newEpochString, peers: []peer{{first, dead}}, handoff: newTime,
			},
		},

		// With a hysteresis that is longer than its heartbeat is old: for the others it
		// was dead all the same. The member with the lowest number doesn't wait for that
		// long, so it may have taken over.
		{
			name: "returning-interim-leader-starts-a-long-hysteresis", me: second, members: []member{first, second},
			spec: object{"failback": object{"hysteresisPeriods": 10000000}},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedOwnHeartbeat(second, longAgo, "leader")},
			want: status{
				role: "standby", reason: startsHysteresis,
				candidateSince: newEpochString, peers: []peer{{first, dead}}, handoff: newTime,
			},
		},

		// --- The member with the lowest number announces that it leads ---------

		// In a new set it knows nothing of the others yet.
		{
			name: "first-reconcile-announces-to-lead", me: first, members: []member{first, second},
			want: status{
				role: "standby", reason: startsToReturn, candidateSince: newEpochString, announcedSince: newEpochString,
				peers: []peer{{second, unreadable}},
			},
		},

		// It was the leader, and then its control plane was away. What it has of the
		// other one is as old as its own heartbeat, so that one may lead by now.
		{
			name: "returning-first-member-announces-to-lead", me: first, members: []member{first, second},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(second, longAgo, "standby"), observedOwnHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: startsToReturn,
				candidateSince: newEpochString, announcedSince: newEpochString, peers: []peer{{second, dead}}, handoff: newTime,
			},
		},

		// The time is longer where the provider reads the peers more seldom.
		{
			name: "returning-first-member-goes-on-announcing", me: first, members: []member{first, second},
			spec: object{"heartbeat": object{"freshnessTTLSeconds": 1860}},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": farFuture,
				"promotionCandidateSince": strconv.Itoa(farFuture), "takeoverAnnouncedSince": strconv.Itoa(farFuture),
			},
			observed: []object{observedHeartbeat(second, longAgo, "standby")},
			want: status{
				role: "standby", reason: matching("^announcing to the other members that this member takes over: -[0-9]+s/480s$"),
				candidateSince: strconv.Itoa(farFuture), announcedSince: strconv.Itoa(farFuture), peers: []peer{{second, dead}},
			},
		},

		// It was away again in the meantime: the time starts anew.
		{
			name: "returning-first-member-starts-anew", me: first, members: []member{first, second},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": longAgo,
				"promotionCandidateSince": strconv.Itoa(longAgo), "takeoverAnnouncedSince": strconv.Itoa(longAgo),
			},
			observed: []object{observedHeartbeat(second, longAgo, "standby")},
			want: status{
				role: "standby", reason: startsToReturn, candidateSince: newEpochString, announcedSince: newEpochString,
				peers: []peer{{second, dead}},
			},
		},

		// The time is over, and the other one leads. The announcement goes on until it
		// has stepped down.
		{
			name: "returning-first-member-finds-a-leader", me: first, members: []member{first, second},
			prior:    announced(),
			observed: []object{observedHeartbeat(second, farFuture, "leader")},
			want: status{
				role: "standby", reason: "waiting for lower-priority leader(s) ['cp-b'] to release (two-phase handoff)",
				announcedSince: "1", peers: []peer{{second, aliveFromTheFuture}},
			},
		},

		// It has: that was part of the announcement.
		{
			name: "returning-first-member-leads-after-the-interim-leader", me: first, members: []member{first, second},
			prior:    object{"role": "standby", "selfHeartbeatEpoch": farFuture, "takeoverAnnouncedSince": "1"},
			observed: []object{observedHeartbeat(second, farFuture, "standby")},
			want:     status{role: "leader", reason: leads, peers: []peer{{second, aliveFromTheFuture}}, handoff: newTime},
		},

		// A leader that wasn't away doesn't wait, whatever it knows of the others.
		{
			name: "first-member-stays-leader", me: first, members: []member{first, second, third},
			prior: object{
				"role": "leader", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			observed: []object{observedHeartbeat(second, longAgo, "leader")},
			want: status{
				role: "leader", reason: leads, peers: []peer{{second, dead}, {third, unreadable}}, handoff: handoff,
			},
		},

		// With directApi the function has just tried to read the others. But what one
		// of them has decided at the same time isn't in its cloud yet. One that can't
		// be read gets the time to step down.
		{
			name: "returning-first-member-with-direct-read-announces-to-lead", me: first, members: []member{first, second},
			spec: object{"heartbeat": object{"read": "directApi", "readTimeoutSeconds": 1}},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": "", "lastHandoffTime": handoff,
			},
			want: status{
				role: "standby", reason: "announcing to the other members that this member takes over: 0s/150s",
				candidateSince: newEpochString, announcedSince: newEpochString, peers: []peer{{second, unreadable}}, handoff: handoff,
			},
		},
		{
			name: "returning-first-member-with-direct-read-leads", me: first, members: []member{first, second},
			spec:  object{"heartbeat": object{"read": "directApi", "readTimeoutSeconds": 1}},
			prior: announced(),
			want:  status{role: "leader", reason: leads, peers: []peer{{second, unreadable}}, handoff: newTime},
		},

		// --- k8gb's verdict on this geo ---------------------------------------

		{
			name: "own-gslb-unhealthy", me: first, members: []member{first},
			observed: []object{observedOwnGslb(passive(object{hostname: unhealthy}))},
			want: status{
				role: "standby", reason: "GSLB not eligible (healthy=False, active=False)", unhealthy: true, inactive: true,
			},
		},

		// k8gb hasn't checked anything yet: that isn't healthy.
		{
			name: "gslb-without-a-verdict", me: first, members: []member{first},
			cluster: userGslbs(active(object{})),
			want:    status{role: "standby", reason: "GSLB not eligible (healthy=False, active=True)", unhealthy: true},
		},

		// It says that the geo is healthy, and that the traffic goes elsewhere.
		{
			name: "gslb-healthy-and-passive", me: first, members: []member{first},
			cluster: userGslbs(passive(object{hostname: healthy})),
			want:    status{role: "standby", reason: "GSLB not eligible (healthy=True, active=False)", inactive: true},
		},

		// Of several Gslbs the one for the hostname counts, whatever the others say
		// and wherever it is among them.
		{
			name: "gslb-of-the-hostname-counts", me: first, members: []member{first},
			cluster: k8gbWith(otherGslb("a-first", unhealthy), userGslb("shop", hostname, serving()), otherGslb("z-last", unhealthy)),
			want:    status{role: "leader", reason: leads},
		},
		{
			name: "gslb-of-the-hostname-counts-when-unhealthy", me: first, members: []member{first},
			cluster: k8gbWith(
				otherGslb("a-first", healthy), userGslb("shop", hostname, active(object{hostname: unhealthy})), otherGslb("z-last", healthy)),
			want: status{role: "standby", reason: "GSLB not eligible (healthy=False, active=True)", unhealthy: true},
		},

		// One that takes its hosts from an ingress of its own has the hostname only
		// in what k8gb reports.
		{
			name: "gslb-with-the-hostname-in-its-status-counts", me: first, members: []member{first},
			cluster: k8gbWith(withoutHost(userGslb("shop", "", active(object{hostname: unhealthy})))),
			want:    status{role: "standby", reason: "GSLB not eligible (healthy=False, active=True)", unhealthy: true},
		},

		// One for another hostname or in another namespace never counts. Without
		// any the priorities and the heartbeats decide, and the reason says so.
		{
			name: "gslb-of-another-hostname-is-ignored", me: first, members: []member{first},
			cluster: k8gbWith(otherGslb("shop", unhealthy)),
			want:    status{role: "leader", reason: leads + noGslb},
		},
		{
			name: "gslbs-of-other-hostnames-are-ignored", me: first, members: []member{first},
			cluster: k8gbWith(otherGslb("blog", unhealthy), otherGslb("shop", healthy)),
			want:    status{role: "leader", reason: leads + noGslb},
		},
		{
			name: "gslb-in-another-namespace-is-ignored", me: first, members: []member{first},
			cluster: k8gbWith(inNamespace("default", userGslb("shop", hostname, active(object{hostname: unhealthy})))),
			want:    status{role: "leader", reason: leads + noGslb},
		},
		{
			name: "no-gslb-with-k8gb", me: second, members: []member{first, second},
			cluster: k8gbWith(),
			want:    status{role: "standby", reason: firstUnreadable + noGslb, peers: []peer{{first, unreadable}}},
		},

		// Without k8gb there is no such kind. The member has its role all the same.
		{
			name: "no-gslb-without-k8gb", me: first, members: []member{first},
			spec: object{"gslb": object{"manage": false}},
			want: status{role: "leader", reason: leads + noGslb},
		},
		// The CRD is new, and the API server doesn't serve the kind yet.
		{
			name: "no-gslb-while-the-crd-is-not-established", me: first, members: []member{first},
			cluster: []object{gslbCRD(false)},
			want:    status{role: "leader", reason: leads + noGslb},
		},

		// One of the group k8gb.io decides in the same way, with the CRD of the other
		// group and without it.
		{
			name: "gslb-of-k8gb-io-counts", me: first, members: []member{first},
			cluster: []object{gslbCRDOf(k8gbIO, true), inK8gbIO(userGslb("shop", hostname, active(object{hostname: unhealthy})))},
			want:    status{role: "standby", reason: "GSLB not eligible (healthy=False, active=True)", unhealthy: true},
		},
		{
			name: "gslb-of-k8gb-io-makes-the-active-geo-lead", me: second, members: []member{first, second},
			prior:   hasWaited(),
			cluster: k8gbWithBothGroups(otherGslb("blog", unhealthy), inK8gbIO(userGslb("shop", hostname, serving()))),
			want:    status{role: "leader", reason: leads, peers: []peer{{first, unreadable}}, handoff: newTime},
		},

		// After a migration the old one still says what it said before. k8gb has
		// given its successor the same name, and the ingress by reference.
		{
			name: "migrated-gslb-yields-to-its-successor", me: first, members: []member{first},
			cluster: k8gbWithBothGroups(
				migrated(userGslb("shop", hostname, serving())),
				inK8gbIO(withoutHost(userGslb("shop", "", active(object{hostname: unhealthy}))))),
			want: status{role: "standby", reason: "GSLB not eligible (healthy=False, active=True)", unhealthy: true},
		},

		// The composition's own one is migrated in the same way. It is observed, and
		// its successor is asked for.
		{
			name: "migrated-own-gslb-yields-to-its-successor", me: first, members: []member{first},
			spec:     object{"gslb": object{"manage": true}},
			observed: []object{migrated(observedOwnGslb(serving()))},
			cluster:  k8gbWithBothGroups(successorOfOwnGslb(active(object{hostname: unhealthy}))),
			want:     status{role: "standby", reason: "GSLB not eligible (healthy=False, active=True)", unhealthy: true},
		},
		// Until then k8gb keeps the status of the own one up to date, and a Gslb of
		// the same name in the other group means nothing.
		{
			name: "own-gslb-counts-while-it-is-not-migrated", me: first, members: []member{first},
			spec:     object{"gslb": object{"manage": true}},
			observed: []object{observedOwnGslb(serving())},
			cluster:  k8gbWithBothGroups(successorOfOwnGslb(active(object{hostname: unhealthy}))),
			want:     status{role: "leader", reason: leads},
		},
		// k8gb has created the successor and not reported on it yet: that alone
		// doesn't cost a healthy member the leadership.
		{
			name: "migrated-own-gslb-counts-until-k8gb-reports-on-its-successor", me: first, members: []member{first},
			spec:     object{"gslb": object{"manage": true}},
			observed: []object{migrated(observedOwnGslb(serving()))},
			cluster:  k8gbWithBothGroups(successorOfOwnGslb(object{})),
			want:     status{role: "leader", reason: leads},
		},

		// --- A peer with a higher priority that can't be read -----------------

		// Not to see it isn't to know that it is dead.
		{
			name: "unreadable-higher-peer-holds", me: second, members: []member{first, second},
			want: status{role: "standby", reason: firstUnreadable, peers: []peer{{first, unreadable}}},
		},

		// With failover k8gb sends the traffic to one geo only. If that is this one,
		// the peer doesn't serve, and it no longer holds this member.
		{
			name: "unreadable-higher-peer-yields-to-the-active-geo", me: second, members: []member{first, second},
			prior:   hasWaited(),
			cluster: userGslbs(serving()),
			want:    status{role: "leader", reason: leads, peers: []peer{{first, unreadable}}, handoff: newTime},
		},

		// With the other strategies every healthy geo is active: that says nothing
		// about the peer.
		{
			name: "unreadable-higher-peer-holds-with-round-robin", me: second, members: []member{first, second},
			spec:    object{"gslb": object{"strategy": "roundRobin"}},
			prior:   hasWaited(),
			cluster: userGslbs(serving()),
			want:    status{role: "standby", reason: firstUnreadable, peers: []peer{{first, unreadable}}},
		},
		{
			name: "unreadable-higher-peer-holds-with-geoip", me: second, members: []member{first, second},
			spec:    object{"gslb": object{"strategy": "geoip"}},
			prior:   hasWaited(),
			cluster: userGslbs(serving()),
			want:    status{role: "standby", reason: firstUnreadable, peers: []peer{{first, unreadable}}},
		},

		// Where k8gb sends the traffic elsewhere, both reasons are given.
		{
			name: "unreadable-higher-peer-holds-the-passive-geo", me: second, members: []member{first, second},
			cluster: userGslbs(passive(object{hostname: healthy})),
			want: status{
				role: "standby", reason: "GSLB not eligible (healthy=True, active=False); " + firstUnreadable,
				inactive: true, peers: []peer{{first, unreadable}},
			},
		},

		// A heartbeat whose time is no number can't be read either. Its member may be
		// alive and lead. The hysteresis is over, so nothing but the peer holds this
		// member.
		{
			name: "higher-peer-without-a-number-for-its-time-holds", me: second, members: []member{first, second},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, "yesterday", "leader")},
			want:     status{role: "standby", reason: firstUnreadable, peers: []peer{{first, unreadable}}},
		},
		{
			name: "higher-peer-with-an-empty-time-holds-with-round-robin", me: second, members: []member{first, second},
			spec:     object{"gslb": object{"strategy": "roundRobin"}},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, "", "leader")},
			cluster:  userGslbs(serving()),
			want:     status{role: "standby", reason: firstUnreadable, peers: []peer{{first, unreadable}}},
		},
		{
			name: "higher-peer-without-a-number-for-its-time-yields-to-the-active-geo", me: second, members: []member{first, second},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, "yesterday", "leader")},
			cluster:  userGslbs(serving()),
			want:     status{role: "leader", reason: leads, peers: []peer{{first, unreadable}}, handoff: newTime},
		},

		// --- The hysteresis before a takeover ---------------------------------

		{
			name: "hysteresis-starts", me: second, members: []member{first, second},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: startsHysteresis, candidateSince: newEpochString, peers: []peer{{first, dead}},
			},
		},

		// It lasts hysteresisPeriods x writeThrottleSeconds, and keeps its start.
		{
			name: "hysteresis-goes-on", me: second, members: []member{first, second},
			spec: object{
				"heartbeat": object{"writeThrottleSeconds": 500000000}, "failback": object{"hysteresisPeriods": 2},
			},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": strconv.Itoa(longAgo),
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: matching("^hysteresis [0-9]+s/1000000000s$"),
				candidateSince: strconv.Itoa(longAgo), peers: []peer{{first, dead}},
			},
		},

		// Without the two fields it is 3 x 60 seconds.
		{
			name: "hysteresis-goes-on-with-the-default-times", me: second, members: []member{first, second},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": strconv.Itoa(farFuture),
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: matching("^hysteresis -[0-9]+s/180s$"),
				candidateSince: strconv.Itoa(farFuture), peers: []peer{{first, dead}},
			},
		},

		// Its control plane was away in the meantime, and the peer may have come back:
		// the hysteresis starts anew.
		{
			name: "hysteresis-starts-anew", me: second, members: []member{first, second},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": longAgo, "promotionCandidateSince": strconv.Itoa(longAgo),
			},
			observed: []object{observedHeartbeat(first, longAgo, "leader")},
			want: status{
				role: "standby", reason: startsHysteresis, candidateSince: newEpochString, peers: []peer{{first, dead}},
			},
		},

		// The peer is back: the hysteresis is over, and the next one starts anew.
		{
			name: "hysteresis-ends-when-the-peer-is-back", me: second, members: []member{first, second},
			prior: object{
				"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": strconv.Itoa(longAgo),
			},
			observed: []object{observedHeartbeat(first, farFuture, "standby")},
			want: status{
				role: "standby", reason: "higher-priority peer(s) alive: ['cp-a']", peers: []peer{{first, aliveFromTheFuture}},
			},
		},

		// --- Failover with three members --------------------------------------
		//
		// The preferred member is dead, and k8gb sends the traffic to both other
		// geos. Each is healthy and active, and sees the other one alive as standby.

		// The second one takes over, as in a set of two.
		{
			name: "second-of-three-takes-over", me: second, members: []member{first, second, third},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(third, farFuture, "standby")},
			cluster:  userGslbs(serving()),
			want: status{
				role: "leader", reason: leads, peers: []peer{{first, dead}, {third, aliveFromTheFuture}}, handoff: newTime,
			},
		},

		// The third one has waited for as long, and doesn't take over with it: it
		// lets the second one go first, here for 360 seconds longer.
		{
			name: "third-of-three-lets-the-second-go-first", me: third, members: []member{first, second, third},
			spec: object{
				"heartbeat": object{"writeThrottleSeconds": 500000000}, "failback": object{"hysteresisPeriods": 2},
			},
			prior:    object{"role": "standby", "selfHeartbeatEpoch": farFuture, "promotionCandidateSince": strconv.Itoa(longAgo)},
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(second, farFuture, "standby")},
			cluster:  userGslbs(serving()),
			want: status{
				role: "standby", reason: matching(`^hysteresis [0-9]+s/1000000360s, as .{2}cp-b.{2} can take over first$`),
				candidateSince: strconv.Itoa(longAgo), peers: []peer{{first, dead}, {second, aliveFromTheFuture}},
			},
		},

		// The second one didn't take over. The third one announces in its heartbeat
		// that it does, and is a standby until the others have seen that.
		{
			name: "third-of-three-announces-its-takeover", me: third, members: []member{first, second, third},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(second, farFuture, "standby")},
			cluster:  userGslbs(serving()),
			want: status{
				role: "standby", reason: announces, candidateSince: "1", announcedSince: newEpochString,
				peers: []peer{{first, dead}, {second, aliveFromTheFuture}},
			},
		},
		{
			name: "third-of-three-announces-past-unreadable-peers", me: third, members: []member{first, second, third},
			prior:   hasWaited(),
			cluster: userGslbs(serving()),
			want: status{
				role: "standby", reason: announces, candidateSince: "1", announcedSince: newEpochString,
				peers: []peer{{first, unreadable}, {second, unreadable}},
			},
		},

		// Nobody else leads at the end of the announcement: the third one does, so
		// that the set has a leader although the second one is alive.
		{
			name: "third-of-three-takes-over", me: third, members: []member{first, second, third},
			prior:    announced(),
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(second, farFuture, "standby")},
			cluster:  userGslbs(serving()),
			want: status{
				role: "leader", reason: leads, peers: []peer{{first, dead}, {second, aliveFromTheFuture}}, handoff: newTime,
			},
		},

		// The second one has taken over in the meantime: the third one takes its
		// announcement back.
		{
			name: "third-of-three-sees-the-second-lead", me: third, members: []member{first, second, third},
			prior:    announced(),
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(second, farFuture, "leader")},
			cluster:  userGslbs(serving()),
			want: status{
				role: "standby", reason: "higher-priority leader(s) still active: ['cp-b']",
				peers: []peer{{first, dead}, {second, aliveFromTheFuture}},
			},
		},

		// The second one sees the announcement and doesn't take over beside it.
		{
			name: "second-of-three-sees-the-third-announce", me: second, members: []member{first, second, third},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(third, farFuture, "leader")},
			cluster:  userGslbs(serving()),
			want: status{
				role: "standby", reason: "waiting for lower-priority leader(s) ['cp-c'] to release (two-phase handoff)",
				peers: []peer{{first, dead}, {third, aliveFromTheFuture}},
			},
		},

		// A second one that is dead doesn't go first.
		{
			name: "third-of-three-does-not-wait-for-a-dead-second", me: third, members: []member{first, second, third},
			prior:    hasWaited(),
			observed: []object{observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(second, longAgo, "standby")},
			cluster:  userGslbs(serving()),
			want:     status{role: "leader", reason: leads, peers: []peer{{first, dead}, {second, dead}}, handoff: newTime},
		},

		// --- Several peers ----------------------------------------------------

		// A member with a higher priority that comes back waits for the interim
		// leaders. They step down when they see its announcement.
		{
			name: "returning-member-waits-for-lower-leaders", me: first, members: []member{third, first, second},
			spec:  object{"heartbeat": alwaysFresh},
			prior: object{"role": "standby"},
			observed: []object{
				observedHeartbeat(second, longAgo, "leader"), observedHeartbeat(third, longAgo, "leader"),
			},
			want: status{
				role: "standby", reason: "waiting for lower-priority leader(s) ['cp-c', 'cp-b'] to release (two-phase handoff)",
				announcedSince: newEpochString, peers: []peer{{third, alive}, {second, alive}},
			},
		},

		// After the announcement it doesn't wait for a dead leader, a standby or one
		// that can't be read.
		{
			name: "returning-member-waits-for-nobody-else", me: first, members: []member{first, second, third, fourth},
			prior: announced(),
			observed: []object{
				observedHeartbeat(second, longAgo, "leader"), observedHeartbeat(third, farFuture, "standby"),
			},
			want: status{
				role: "leader", reason: leads,
				peers:   []peer{{second, dead}, {third, aliveFromTheFuture}, {fourth, unreadable}},
				handoff: newTime,
			},
		},

		// Every peer that holds this member is named, in the order of the members.
		{
			name: "two-higher-leaders-in-one-reason", me: third, members: []member{second, first, third},
			spec: object{"heartbeat": alwaysFresh},
			observed: []object{
				observedHeartbeat(first, longAgo, "leader"), observedHeartbeat(second, longAgo, "leader"),
			},
			want: status{
				role: "standby", reason: "higher-priority leader(s) still active: ['cp-b', 'cp-a']",
				peers: []peer{{second, alive}, {first, alive}},
			},
		},
		{
			name: "every-kind-of-block-in-one-reason", me: fifth, members: []member{first, second, third, fourth, fifth},
			spec: object{"heartbeat": alwaysFresh},
			observed: []object{
				observedHeartbeat(second, longAgo, "standby"),
				observedHeartbeat(third, longAgo, "leader"),
				observedHeartbeat(fourth, longAgo, "standby"),
			},
			want: status{
				role: "standby",
				reason: "higher-priority leader(s) still active: ['cp-c']; " +
					"higher-priority peer(s) alive: ['cp-b', 'cp-d']; " + firstUnreadable,
				peers: []peer{{first, unreadable}, {second, alive}, {third, alive}, {fourth, alive}},
			},
		},
	}

	out := make([]testCase, 0, len(cases)+1)
	for _, c := range cases {
		out = append(out, c.testCase())
	}
	return append(out, directWithoutCredentials(fourth, first, second, third))
}

// directWithoutCredentials: with directApi and without credentials no peer can
// be read, in no cloud. The observed heartbeats, all of them dead, aren't used in
// their place: they would make this member a candidate. They are composed all the
// same, and read as seldom as everything else, because nothing needs them.
func directWithoutCredentials(me member, peers ...member) testCase {
	xr := composite(me, append(peers[:len(peers):len(peers)], me), object{
		"heartbeat": object{"read": "directApi", "readTimeoutSeconds": 1},
	})
	observed, heartbeats := make([]object, len(peers)), []object{ownHeartbeat(me, "standby")}
	for i, p := range peers {
		observed[i] = observedHeartbeat(p, longAgo, "leader")
		heartbeats = append(heartbeats, heartbeat{owner: p, pollInterval: providersOwn}.peer())
	}
	return testCase{
		name: "direct-read-without-credentials",
		xr:   xr,
		want: alsoStatus(
			nothingBut(xr, heartbeats...),
			status{
				role:   "standby",
				reason: "higher-priority peer(s) unreadable, holding standby (fail-safe): ['cp-a', 'cp-b', 'cp-c']",
				peers:  peersIn(unreadable, peers...),
			}),
		observed: observed,
	}
}
