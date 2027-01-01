package main

import (
	"strconv"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// now is the clock of the tests, in epoch seconds.
const now = 1_800_000_000

func at(epoch int) time.Time { return time.Unix(int64(epoch), 0) }

// The peers of a member with priority 2. The function for each says what its
// heartbeat shows.
func alive(id string, priority int, role string) peer {
	return peer{member: member{id: id, priority: priority}, readable: true, fresh: true, age: 10, role: role}
}

func dead(id string, priority int, role string) peer {
	return peer{member: member{id: id, priority: priority}, readable: true, age: 1000, role: role}
}

func unreadable(id string, priority int) peer {
	return peer{member: member{id: id, priority: priority}, age: unknownAge}
}

const reasonLeads = "GSLB healthy+active and no higher-priority peer blocking"

func TestDecide(t *testing.T) {
	var (
		noGslb  = gslbSignal{healthy: true, active: true}
		serving = gslbSignal{found: true, healthy: true, active: true}
		passive = gslbSignal{found: true, healthy: true}
		ill     = gslbSignal{found: true, active: true}

		// A candidate whose hysteresis, 3 x 60 seconds, is over.
		waited = priorStatus{role: roleStandby, promotionCandidateSince: now - 180}
	)
	const handoff = "2026-02-03T04:05:06Z"
	const justNow = "2027-01-15T08:00:00Z"

	cases := map[string]struct {
		strategy string // failover if empty
		signal   gslbSignal
		peers    []peer
		prior    priorStatus
		want     decision
	}{
		"Alone": {signal: noGslb, want: decision{role: roleLeader, reason: reasonLeads}},

		// k8gb's verdict on the own geo
		"Unhealthy": {signal: ill, want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=False, active=True)"}},
		"Passive":   {signal: passive, want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=True, active=False)"}},
		"PassiveAndBlocked": {
			signal: passive, peers: []peer{unreadable("a", 1)},
			want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=True, active=False); " +
				"higher-priority peer(s) unreadable, holding standby (fail-safe): ['a']"},
		},
		// An unhealthy geo isn't a candidate, whatever its peers do.
		"UnhealthyWithADeadPeer": {
			signal: ill, peers: []peer{dead("a", 1, roleLeader)}, prior: waited,
			want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=False, active=True)"},
		},

		// A higher priority that is alive as leader always blocks.
		"HigherLeader": {
			signal: noGslb, peers: []peer{alive("a", 1, roleLeader)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority leader(s) still active: ['a']"},
		},
		"HigherLeaderWhileActive": {
			signal: serving, peers: []peer{alive("a", 1, roleLeader)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority leader(s) still active: ['a']"},
		},

		// One that is alive as standby blocks, unless k8gb calls this geo the active
		// one under failover.
		"HigherStandby": {
			signal: noGslb, peers: []peer{alive("a", 1, roleStandby)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority peer(s) alive: ['a']"},
		},
		"HigherStandbyWhileActive": {
			signal: serving, peers: []peer{alive("a", 1, roleStandby)}, prior: waited,
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		"HigherStandbyWhileActiveRoundRobin": {
			strategy: "roundRobin", signal: serving, peers: []peer{alive("a", 1, roleStandby)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority peer(s) alive: ['a']"},
		},
		"HigherStandbyWhileActiveGeoip": {
			strategy: "geoip", signal: serving, peers: []peer{alive("a", 1, roleStandby)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority peer(s) alive: ['a']"},
		},

		// The same for one that can't be read.
		"HigherUnreadable": {
			signal: noGslb, peers: []peer{unreadable("a", 1)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority peer(s) unreadable, holding standby (fail-safe): ['a']"},
		},
		"HigherUnreadableWhileActive": {
			signal: serving, peers: []peer{unreadable("a", 1)}, prior: waited,
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		"HigherUnreadableWhileActiveRoundRobin": {
			strategy: "roundRobin", signal: serving, peers: []peer{unreadable("a", 1)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority peer(s) unreadable, holding standby (fail-safe): ['a']"},
		},
		"HigherUnreadableWhileActiveGeoip": {
			strategy: "geoip", signal: serving, peers: []peer{unreadable("a", 1)}, prior: waited,
			want: decision{role: roleStandby, reason: "higher-priority peer(s) unreadable, holding standby (fail-safe): ['a']"},
		},

		"HigherDead": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)}, prior: waited,
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		"EveryKindOfBlock": {
			signal: noGslb,
			peers:  []peer{unreadable("a", 1), alive("b", 1, roleStandby), alive("c", 1, roleLeader), dead("d", 1, roleLeader), alive("e", 1, roleLeader)},
			want: decision{role: roleStandby, reason: "higher-priority leader(s) still active: ['c', 'e']; " +
				"higher-priority peer(s) alive: ['b']; higher-priority peer(s) unreadable, holding standby (fail-safe): ['a']"},
		},

		// The handoff: a lower priority blocks only while it is alive as leader.
		"LowerLeader": {
			signal: noGslb, peers: []peer{alive("c", 3, roleLeader), alive("d", 4, roleLeader)},
			want: decision{role: roleStandby, reason: "waiting for lower-priority leader(s) ['c', 'd'] to release (two-phase handoff)"},
		},
		"LowerStandby":    {signal: noGslb, peers: []peer{alive("c", 3, roleStandby)}, want: decision{role: roleLeader, reason: reasonLeads}},
		"LowerDead":       {signal: noGslb, peers: []peer{dead("c", 3, roleLeader)}, want: decision{role: roleLeader, reason: reasonLeads}},
		"LowerUnreadable": {signal: noGslb, peers: []peer{unreadable("c", 3)}, want: decision{role: roleLeader, reason: reasonLeads}},
		// Also where this member was the leader before: it has been away.
		"RecoveredLeaderWithALowerLeader": {
			signal: noGslb, peers: []peer{alive("c", 3, roleLeader)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 5000},
			want: decision{role: roleStandby, handoffTime: justNow,
				reason: "waiting for lower-priority leader(s) ['c'] to release (two-phase handoff)"},
		},
		// The handoff comes before the hysteresis, which then starts anew.
		"LowerLeaderAndHigherDead": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader), alive("c", 3, roleLeader)}, prior: waited,
			want: decision{role: roleStandby, reason: "waiting for lower-priority leader(s) ['c'] to release (two-phase handoff)"},
		},

		// The hysteresis
		"HysteresisStarts": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)},
			// Its own recent heartbeat is one of a standby.
			prior: priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 10},
			want:  decision{role: roleStandby, reason: "promotion candidate; starting hysteresis", candidateSince: now},
		},
		"HysteresisGoesOn": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)},
			prior: priorStatus{role: roleStandby, promotionCandidateSince: now - 179},
			want:  decision{role: roleStandby, reason: "hysteresis 179s/180s", candidateSince: now - 179},
		},
		"HysteresisIsOver": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)}, prior: waited,
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},

		// A leader with a dead higher priority
		"LeaderWithoutABreak": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 180, lastHandoffTime: handoff},
			want:  decision{role: roleLeader, reason: reasonLeads, handoffTime: handoff},
		},
		"RecoveredLeader": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 181, lastHandoffTime: handoff},
			want: decision{role: roleStandby, reason: "promotion candidate; starting hysteresis",
				candidateSince: now, handoffTime: justNow},
		},
		"LeaderWithoutAHeartbeat": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)}, prior: priorStatus{role: roleLeader},
			want: decision{role: roleStandby, reason: "promotion candidate; starting hysteresis",
				candidateSince: now, handoffTime: justNow},
		},

		// The time of the handoff changes only with the role.
		"FirstRun":  {signal: ill, want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=False, active=True)"}},
		"SameRole":  {signal: noGslb, prior: priorStatus{role: roleLeader, lastHandoffTime: handoff}, want: decision{role: roleLeader, reason: reasonLeads, handoffTime: handoff}},
		"StepsDown": {signal: ill, prior: priorStatus{role: roleLeader, lastHandoffTime: handoff}, want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=False, active=True)", handoffTime: justNow}},
		"TakesOver": {signal: noGslb, prior: priorStatus{role: roleStandby, lastHandoffTime: handoff}, want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := &parameters{identity: member{id: "b", priority: 2}, hysteresisPeriods: 3}
			p.heartbeat.writeThrottle = 60
			p.gslb.strategy = tc.strategy
			if tc.strategy == "" {
				p.gslb.strategy = strategyFailover
			}
			got := decide(p, tc.signal, tc.peers, tc.prior, at(now))
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(decision{})); diff != "" {
				t.Errorf("decision (-want +got):\n%s", diff)
			}
		})
	}
}

// Two members that see each other are never both leader, and after enough time
// one of them is: also through a failover and back.
func TestFailoverAndBack(t *testing.T) {
	h := heartbeatParameters{livenessKey: "time", freshnessTTL: 180, writeThrottle: 60}
	set := []*parameters{
		{identity: member{id: "a", priority: 1}, heartbeat: h, hysteresisPeriods: 3},
		{identity: member{id: "b", priority: 2}, heartbeat: h, hysteresisPeriods: 3},
	}
	tags := make([]map[string]string, 2)
	prior := make([]priorStatus, 2)
	run := func(i int, clock time.Time) {
		peers := []peer{peerOf(set[1-i].identity, tags[1-i], h, clock)}
		d := decide(set[i], gslbSignal{healthy: true, active: true}, peers, prior[i], clock)
		epoch := heartbeatEpoch(tags[i], h, d.role, clock)
		tags[i] = map[string]string{"time": strconv.Itoa(epoch), tagRole: d.role}
		prior[i] = priorStatus{role: d.role, selfHeartbeatEpoch: epoch, promotionCandidateSince: d.candidateSince, lastHandoffTime: d.handoffTime}
	}
	// a runs until minute 10 and again from minute 30 on, b all the time.
	var leaders []string
	for minute := range 40 {
		clock := at(now + 60*minute)
		aRuns := minute < 10 || minute >= 30
		if aRuns {
			run(0, clock)
		}
		run(1, clock)
		leader := ""
		if aRuns && prior[0].role == roleLeader {
			leader = "a"
		}
		if prior[1].role == roleLeader {
			if leader != "" {
				t.Fatalf("minute %d: two leaders", minute)
			}
			leader = "b"
		}
		if len(leaders) == 0 || leaders[len(leaders)-1] != leader {
			leaders = append(leaders, leader)
		}
	}
	// Nobody in between: while b waits for a's heartbeat to expire and for the
	// hysteresis, and while it hands over.
	if diff := cmp.Diff([]string{"a", "", "b", "", "a"}, leaders); diff != "" {
		t.Errorf("leaders, one after the other (-want +got):\n%s", diff)
	}
}
