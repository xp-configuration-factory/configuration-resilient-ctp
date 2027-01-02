package main

import (
	"fmt"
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

func aged(p peer, age int) peer {
	p.age = age
	return p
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
		waited = priorStatus{role: roleStandby, promotionCandidateSince: now - 180, selfHeartbeatEpoch: now - 60}

		// What a member without a higher one above it waits for at first.
		startsToReturn = decision{role: roleStandby, candidateSince: now, announcedSince: now,
			reason: "announcing to the other members that this member takes over: 0s/240s"}
	)
	// It has done so for a while, and has run until now.
	announcedFor := func(seconds int) priorStatus {
		return priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 60,
			promotionCandidateSince: now - seconds, takeoverAnnouncedSince: now - seconds}
	}
	announces := func(seconds, announcement int) decision {
		return decision{role: roleStandby, candidateSince: now - seconds, announcedSince: now - seconds,
			reason: fmt.Sprintf("announcing to the other members that this member takes over: %ds/%ds", seconds, announcement)}
	}
	const handoff = "2026-02-03T04:05:06Z"
	const justNow = "2027-01-15T08:00:00Z"

	cases := map[string]struct {
		strategy string // failover if empty
		direct   bool
		signal   gslbSignal
		own      peer // can't be read if empty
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

		// The handoff: a lower priority blocks only while it is alive as leader. It
		// steps down when it sees the announcement.
		"LowerLeader": {
			signal: noGslb, peers: []peer{alive("c", 3, roleLeader), alive("d", 4, roleLeader)},
			want: decision{role: roleStandby, announcedSince: now,
				reason: "waiting for lower-priority leader(s) ['c', 'd'] to release (two-phase handoff)"},
		},
		"LowerLeaderGoesOn": {
			signal: noGslb, peers: []peer{alive("c", 3, roleLeader)}, prior: announcedFor(300),
			want: decision{role: roleStandby, announcedSince: now - 300,
				reason: "waiting for lower-priority leader(s) ['c'] to release (two-phase handoff)"},
		},
		// That was part of the announcement.
		"LowerLeaderHasSteppedDown": {
			signal: noGslb, peers: []peer{alive("c", 3, roleStandby)},
			prior: priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 60, takeoverAnnouncedSince: now - 240},
			want:  decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		// Without one it still waits until it would know of one that takes over now.
		"LowerStandby":         {signal: noGslb, peers: []peer{alive("c", 3, roleStandby)}, want: startsToReturn},
		"LowerDead":            {signal: noGslb, peers: []peer{dead("c", 3, roleLeader)}, want: startsToReturn},
		"LowerUnreadable":      {signal: noGslb, peers: []peer{unreadable("c", 3)}, want: startsToReturn},
		"LowerDeadWhileActive": {signal: serving, peers: []peer{dead("c", 3, roleLeader)}, want: startsToReturn},
		"AnnouncementGoesOn": {
			signal: noGslb, peers: []peer{dead("c", 3, roleStandby)}, prior: announcedFor(239), want: announces(239, 240),
		},
		"AnnouncementIsOver": {
			signal: noGslb, prior: announcedFor(240),
			peers: []peer{alive("c", 3, roleStandby), dead("d", 4, roleLeader), unreadable("e", 5)},
			want:  decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		"AnnouncementHasFoundALeader": {
			signal: noGslb, prior: announcedFor(240), peers: []peer{dead("c", 3, roleStandby), alive("d", 4, roleLeader)},
			want: decision{role: roleStandby, announcedSince: now - 240,
				reason: "waiting for lower-priority leader(s) ['d'] to release (two-phase handoff)"},
		},
		// The heartbeat of a living leader can get that old until it is read again.
		"AnnouncementIsOverWithALeaderThatMayBeAlive": {
			signal: noGslb, prior: announcedFor(240), peers: []peer{aged(dead("c", 3, roleLeader), 270), aged(dead("d", 4, roleStandby), 181)},
			want: decision{role: roleStandby, candidateSince: now - 240, announcedSince: now - 240,
				reason: "lower-priority leader(s) ['c'] may still be alive, waiting until their last heartbeat is older than 270s"},
		},
		"AnnouncementIsOverWithALeaderThatIsDead": {
			signal: noGslb, prior: announcedFor(240), peers: []peer{aged(dead("c", 3, roleLeader), 271)},
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		// It was away again in the meantime.
		"AnnouncementIsInterrupted": {
			signal: noGslb, peers: []peer{dead("c", 3, roleStandby)},
			prior: priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 3600,
				promotionCandidateSince: now - 3600, takeoverAnnouncedSince: now - 3600},
			want: startsToReturn,
		},
		// Its geo is unhealthy again, so it takes the announcement back.
		"AnnouncementIsTakenBack": {
			signal: ill, peers: []peer{alive("c", 3, roleStandby)}, prior: announcedFor(200),
			want: decision{role: roleStandby, reason: "GSLB not eligible (healthy=False, active=True)"},
		},
		// The function has read the others in this very run. But what one of them has
		// decided just before isn't in its cloud yet.
		"LowerStandbyWithADirectRead": {
			direct: true, signal: noGslb, peers: []peer{alive("c", 3, roleStandby)}, want: announces(0, 60),
		},
		"LowerDeadWithADirectRead": {
			direct: true, signal: noGslb, peers: []peer{dead("c", 3, roleLeader)}, prior: announcedFor(59), want: announces(59, 60),
		},
		"AnnouncementIsOverWithADirectRead": {
			direct: true, signal: noGslb, peers: []peer{alive("c", 3, roleStandby)}, prior: announcedFor(60),
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		// Nothing would say that it leads, so it gets the time to step down.
		"LowerUnreadableWithADirectRead": {
			direct: true, signal: noGslb, peers: []peer{alive("c", 3, roleStandby), unreadable("d", 4)},
			prior: announcedFor(149), want: announces(149, 150),
		},
		"AnnouncementIsOverWithAnUnreadableLower": {
			direct: true, signal: noGslb, peers: []peer{unreadable("c", 3)}, prior: announcedFor(150),
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		"LeaderWithADirectRead": {
			direct: true, signal: noGslb, peers: []peer{unreadable("c", 3)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 180, lastHandoffTime: handoff},
			want:  decision{role: roleLeader, reason: reasonLeads, handoffTime: handoff},
		},
		"RecoveredLeaderWithADirectRead": {
			direct: true, signal: noGslb, peers: []peer{dead("c", 3, roleStandby)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 181, lastHandoffTime: handoff},
			want: decision{role: roleStandby, candidateSince: now, announcedSince: now, handoffTime: justNow,
				reason: "announcing to the other members that this member takes over: 0s/60s"},
		},
		"RecoveredLeaderWithADeadLower": {
			signal: noGslb, peers: []peer{dead("c", 3, roleStandby)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 3600, lastHandoffTime: handoff},
			want: decision{role: roleStandby, candidateSince: now, announcedSince: now, handoffTime: justNow,
				reason: "announcing to the other members that this member takes over: 0s/240s"},
		},
		// Also where this member was the leader before: it has been away.
		"RecoveredLeaderWithALowerLeader": {
			signal: noGslb, peers: []peer{alive("c", 3, roleLeader)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 5000},
			want: decision{role: roleStandby, announcedSince: now, handoffTime: justNow,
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
			prior: priorStatus{role: roleStandby, promotionCandidateSince: now - 179, selfHeartbeatEpoch: now - 60},
			want:  decision{role: roleStandby, reason: "hysteresis 179s/180s", candidateSince: now - 179},
		},
		"HysteresisIsOver": {
			signal: noGslb, peers: []peer{dead("a", 1, roleLeader)}, prior: waited,
			want: decision{role: roleLeader, reason: reasonLeads, handoffTime: justNow},
		},
		// It was away before the hysteresis was over. What it knows of the other one
		// is from before that.
		"HysteresisIsInterrupted": {
			signal: noGslb, peers: []peer{aged(dead("a", 1, roleLeader), 3700)},
			prior: priorStatus{role: roleStandby, promotionCandidateSince: now - 3660, selfHeartbeatEpoch: now - 3600},
			want:  decision{role: roleStandby, reason: "promotion candidate; starting hysteresis", candidateSince: now},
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

		// Its own heartbeat counts by its role, and only with a status as recent.
		"LeaderInTheCloudWithAnOldStatus": {
			signal: noGslb, own: alive("b", 2, roleLeader), peers: []peer{dead("a", 1, roleLeader)},
			prior: priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 181, lastHandoffTime: handoff},
			want: decision{role: roleStandby, reason: "promotion candidate; starting hysteresis",
				candidateSince: now, handoffTime: justNow},
		},
		"StandbyWithALeadersHeartbeat": {
			signal: noGslb, own: alive("b", 2, roleLeader), peers: []peer{dead("a", 1, roleLeader)},
			prior: priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 10},
			want:  decision{role: roleStandby, reason: "promotion candidate; starting hysteresis", candidateSince: now},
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
			p.heartbeat.freshnessTTL, p.heartbeat.writeThrottle, p.heartbeat.direct = 180, 60, tc.direct
			p.gslb.strategy = tc.strategy
			if tc.strategy == "" {
				p.gslb.strategy = strategyFailover
			}
			got := decide(p, tc.signal, tc.own, tc.peers, tc.prior, at(now))
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(decision{})); diff != "" {
				t.Errorf("decision (-want +got):\n%s", diff)
			}
		})
	}
}

// A candidate that took over stays leader for as long as its own heartbeat counts
// as alive for the others, whether the hysteresis is shorter or longer than that.
// Where that time is too short for normal operation, it stays it a little longer.
func TestHowLongALeaderStaysLeader(t *testing.T) {
	cases := map[string]struct {
		times setTimes
		own   map[string]string // its heartbeat in the cloud
		want  int               // the age in seconds up to which it stays leader
	}{
		"Defaults":        {setTimes{180, 60, 3}, heartbeatOf(now, roleLeader), 180},
		"ShortHysteresis": {setTimes{180, 60, 1}, heartbeatOf(now, roleLeader), 180},
		"LongHysteresis":  {setTimes{180, 60, 5}, heartbeatOf(now, roleLeader), 180},
		"ShortTTL":        {setTimes{120, 60, 3}, heartbeatOf(now, roleLeader), 180},
		"ShorterTTL":      {setTimes{120, 60, 5}, heartbeatOf(now, roleLeader), 180},
		"Shortest":        {setTimes{30, 10, 1}, heartbeatOf(now, roleLeader), 30},
		// What didn't reach the cloud, no other member has seen.
		"RoleIsNotInTheCloud":                  {setTimes{180, 60, 1}, heartbeatOf(now, roleStandby), 60},
		"TimeIsNotInTheCloud":                  {setTimes{180, 60, 1}, heartbeatOf(now-100, roleLeader), 80},
		"NothingInTheCloud":                    {setTimes{180, 60, 1}, nil, 60},
		"NothingInTheCloudWithALongHysteresis": {setTimes{600, 60, 5}, nil, 180},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := tc.times.member("b", 2)
			for age := range 1000 {
				if got := staysLeader(p, tc.own, age, dead("a", 1, roleLeader)); got != (age <= tc.want) {
					t.Fatalf("after %d seconds: leader is %t, want it up to %d seconds", age, got, tc.want)
				}
			}
		})
	}
}

// A leader that wasn't away stays it with all times with which one of the two
// limits, the hysteresis and freshnessTTLSeconds, is long enough.
func TestLeaderThatWasNotAwayStaysLeader(t *testing.T) {
	for _, freshnessTTL := range []int{30, 60, 120, 180, 240, 600} {
		for _, writeThrottle := range []int{10, 30, 60, 120, 300} {
			for _, hysteresisPeriods := range []int{1, 2, 3, 5, 10, 30} {
				times := setTimes{freshnessTTL, writeThrottle, hysteresisPeriods}
				p := times.member("b", 2)
				enough := max(freshnessTTL, writeThrottle*hysteresisPeriods)
				for age := 0; age <= min(writeThrottle+usualDelay, enough); age++ {
					if !staysLeader(p, heartbeatOf(now, roleLeader), age, dead("a", 1, roleLeader)) {
						t.Errorf("%+v: it steps down after %d seconds", times, age)
						break
					}
				}
			}
		}
	}
}

// The one with the lowest number stays it at least as long as it can take until
// its next run, whatever the times of the set are and whether its heartbeat
// reaches the cloud or not.
func TestHowLongTheFirstStaysLeader(t *testing.T) {
	cases := map[string]struct {
		times setTimes
		own   map[string]string // its heartbeat in the cloud
		want  int               // the age in seconds up to which it stays leader
	}{
		"Defaults":          {setTimes{180, 60, 3}, nil, 180},
		"ShortHysteresis":   {setTimes{180, 60, 1}, nil, 180},
		"LongHysteresis":    {setTimes{180, 60, 5}, nil, 300},
		"LongTTL":           {setTimes{600, 60, 1}, heartbeatOf(now, roleLeader), 600},
		"LongWriteThrottle": {setTimes{900, 600, 1}, nil, 720},
		"Shortest":          {setTimes{30, 10, 1}, nil, 130},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := tc.times.member("a", 1)
			for age := range 1000 {
				if got := staysLeader(p, tc.own, age, dead("b", 2, roleStandby)); got != (age <= tc.want) {
					t.Fatalf("after %d seconds: leader is %t, want it up to %d seconds", age, got, tc.want)
				}
			}
		})
	}
}

// A set gets its leader, however short its times are, and also where Crossplane
// runs the function more seldom than by default.
func TestFirstLeadsAfterTheWait(t *testing.T) {
	for _, tc := range []struct {
		times          setTimes
		interval, want int // in seconds
	}{
		{setTimes{180, 60, 3}, 60, 240},
		{setTimes{180, 60, 3}, 300, 300},
		{setTimes{30, 10, 1}, 66, 264},
		{setTimes{6060, 60, 3}, 60, 1320}, // its peers are read every 10 minutes
	} {
		t.Run(fmt.Sprintf("%+v", tc), func(t *testing.T) {
			p := tc.times.member("a", 1)
			var prior priorStatus
			for after := 0; after <= tc.want; after += tc.interval {
				clock := at(now + after)
				d := decide(p, gslbSignal{healthy: true, active: true}, peer{}, []peer{unreadable("b", 2)}, prior, clock)
				if (d.role == roleLeader) != (after >= tc.want) {
					t.Fatalf("after %d seconds: %s (%s), want it to lead after %d", after, d.role, d.reason, tc.want)
				}
				prior = priorStatus{role: d.role, selfHeartbeatEpoch: now + after, promotionCandidateSince: d.candidateSince, takeoverAnnouncedSince: d.announcedSince}
			}
		})
	}
}

// A hysteresis without a break lasts as long as the times say, and ends with the
// first run after that, however seldom Crossplane runs the function.
func TestTakesOverAfterTheHysteresis(t *testing.T) {
	for _, tc := range []struct {
		times          setTimes
		interval, want int // in seconds
	}{
		{setTimes{180, 60, 3}, 1, 180},
		{setTimes{180, 60, 3}, 66, 198},
		{setTimes{180, 60, 3}, 300, 300},
		{setTimes{30, 10, 1}, 1, 10}, // the smallest times that the XRD accepts
		{setTimes{30, 10, 1}, 66, 66},
		{setTimes{30, 10, 1}, 120, 120},
		{setTimes{900, 600, 2}, 66, 1254}, // its heartbeat gets older than 10 minutes
	} {
		t.Run(fmt.Sprintf("%+v", tc), func(t *testing.T) {
			p := tc.times.member("b", 2)
			var prior priorStatus
			var tags map[string]string // its heartbeat in the cloud
			for after := 0; after <= tc.want; after += tc.interval {
				clock := at(now + after)
				d := decide(p, gslbSignal{healthy: true, active: true}, peerOf(p.identity, tags, p.heartbeat, clock),
					[]peer{dead("a", 1, roleLeader)}, prior, clock)
				if (d.role == roleLeader) != (after >= tc.want) {
					t.Fatalf("after %d seconds: %s (%s), want it to lead after %d", after, d.role, d.reason, tc.want)
				}
				epoch := heartbeatEpoch(tags, p.heartbeat, d.role, clock)
				tags = heartbeatOf(epoch, d.role)
				prior = priorStatus{role: d.role, selfHeartbeatEpoch: epoch, promotionCandidateSince: d.candidateSince}
			}
		})
	}
}

// Both waits, the hysteresis and the announcement, count up to the same time since the
// member's last run, and start anew after it.
func TestHowLongAWaitCounts(t *testing.T) {
	cases := map[string]struct {
		times setTimes
		want  int // the age in seconds up to which it counts
	}{
		"Defaults":       {setTimes{180, 60, 3}, 360},
		"LongHysteresis": {setTimes{180, 60, 5}, 480},
		"LongTTL":        {setTimes{600, 60, 1}, 660},
		"Shortest":       {setTimes{30, 10, 1}, 130},
	}
	for name, tc := range cases {
		for _, set := range []struct {
			me    *parameters
			other peer
		}{
			{tc.times.member("a", 1), dead("b", 2, roleStandby)},
			{tc.times.member("b", 2), dead("a", 1, roleLeader)},
		} {
			t.Run(name+"/"+set.me.identity.id, func(t *testing.T) {
				prior := priorStatus{role: roleStandby, selfHeartbeatEpoch: now,
					promotionCandidateSince: now - 5000, takeoverAnnouncedSince: now - 5000}
				for age := range 1000 {
					d := decide(set.me, gslbSignal{healthy: true, active: true}, peer{}, []peer{set.other}, prior, at(now+age))
					if leads := d.role == roleLeader; leads != (age <= tc.want) {
						t.Fatalf("after %d seconds: leader is %t, want it up to %d seconds", age, leads, tc.want)
					}
					if since := d.candidateSince; d.role == roleStandby && since != now+age {
						t.Fatalf("after %d seconds: it waits since %d, want it to start anew", age, since-now)
					}
					// Only the one with the lowest number announces anything here.
					if since := d.announcedSince; d.role == roleStandby && set.me.identity.priority == 1 && since != now+age {
						t.Fatalf("after %d seconds: it announces since %d, want it to start anew", age, since-now)
					}
				}
			})
		}
	}
}

// A member that comes back never leads beside one that has taken over, although
// it still has what it read before it was away, and although the heartbeat of a
// living leader can look dead for a moment.
func TestReturningMemberFindsTheLeader(t *testing.T) {
	t.Run("FormerLeader", func(t *testing.T) {
		returningMemberFindsTheLeader(t, "a", 1, member{id: "c", priority: 3}, heartbeatOf(now-3600, roleStandby),
			priorStatus{role: roleLeader, selfHeartbeatEpoch: now - 3600})
	})
	// It was about to take over from the other one, which is back.
	t.Run("Candidate", func(t *testing.T) {
		returningMemberFindsTheLeader(t, "b", 2, member{id: "a", priority: 1}, heartbeatOf(now-3900, roleLeader),
			priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 3600, promotionCandidateSince: now - 3660})
	})
}

// returningMemberFindsTheLeader brings back a member that has before, the tags of
// the leader's heartbeat as it read them last, and returning, its own status.
func returningMemberFindsTheLeader(t *testing.T, id string, priority int, leader member, before map[string]string, returning priorStatus) {
	const (
		runs  = 66  // the longest time between two runs of the function
		reads = 90  // between two reads of a peer's heartbeat
		beats = 126 // between two heartbeats of a leader
		delay = 10  // until one is in the cloud
	)
	p := setTimes{180, 60, 3}.member(id, priority)
	for firstRead := 0; firstRead <= reads; firstRead += 2 {
		for firstBeat := 0; firstBeat < beats; firstBeat += 3 {
			for firstRun := 0; firstRun < runs; firstRun += 3 {
				prior := returning
				for clock := firstRun; clock < 1200; clock += runs {
					tags := before
					if clock >= firstRead {
						inCloud := clock - (clock-firstRead)%reads - delay
						tags = heartbeatOf(now+inCloud-(inCloud+2*beats-firstBeat)%beats, roleLeader)
					}
					peers := []peer{peerOf(leader, tags, p.heartbeat, at(now+clock))}
					d := decide(p, gslbSignal{healthy: true, active: true}, peer{}, peers, prior, at(now+clock))
					if d.role == roleLeader {
						t.Fatalf("it leads after %d seconds (first read after %d, run after %d, heartbeat after %d)",
							clock, firstRead, firstRun, firstBeat)
					}
					prior = priorStatus{role: d.role, selfHeartbeatEpoch: now + clock, promotionCandidateSince: d.candidateSince, takeoverAnnouncedSince: d.announcedSince}
				}
			}
		}
	}
}

// A member that was away is no leader any more from the second on in which
// another one can have taken its place: one that waits out the hysteresis first,
// or the one with the lowest number, which waits for less.
func TestReturningLeaderIsLaterThanNoOther(t *testing.T) {
	for _, tc := range []struct {
		setTimes
		direct bool
	}{
		{setTimes{30, 10, 1}, false}, // the smallest that the XRD accepts
		{setTimes{180, 60, 1}, false},
		{setTimes{180, 30, 2}, false},
		{setTimes{180, 60, 3}, false},
		{setTimes{240, 60, 1}, false},
		{setTimes{120, 60, 3}, false},
		// The hysteresis is longer than freshnessTTLSeconds.
		{setTimes{180, 60, 5}, false},
		{setTimes{120, 60, 5}, false},
		{setTimes{600, 60, 30}, false},
		// The one with the lowest number announces its return for a shorter time.
		{setTimes{30, 10, 1}, true},
		{setTimes{180, 60, 3}, true},
		{setTimes{180, 60, 5}, true},
		{setTimes{600, 60, 30}, true},
	} {
		t.Run(fmt.Sprintf("%+v direct %t", tc.setTimes, tc.direct), func(t *testing.T) {
			a, b, c := tc.member("a", 1), tc.member("b", 2), tc.member("c", 3)
			a.heartbeat.direct, b.heartbeat.direct, c.heartbeat.direct = tc.direct, tc.direct, tc.direct
			for _, other := range []*parameters{a, c} {
				var prior priorStatus
				for away := range 3000 {
					// The other one runs every second and sees the last heartbeat of b.
					peers := []peer{peerOf(b.identity, heartbeatOf(now, roleLeader), b.heartbeat, at(now+away))}
					if other == c {
						peers = append(peers, dead("a", 1, roleLeader))
					}
					d := decide(other, gslbSignal{healthy: true, active: true}, peer{}, peers, prior, at(now+away))
					prior = priorStatus{role: d.role, selfHeartbeatEpoch: now + away, promotionCandidateSince: d.candidateSince, takeoverAnnouncedSince: d.announcedSince}
					if d.role != roleLeader {
						continue
					}
					// b still knows nothing of that.
					if staysLeader(b, heartbeatOf(now, roleLeader), away, dead("a", 1, roleLeader)) {
						t.Errorf("%s leads %d seconds after the last heartbeat of b, which still comes back as leader", other.identity.id, away)
					}
					break
				}
				if prior.role != roleLeader {
					t.Errorf("%s never leads", other.identity.id)
				}
			}
		})
	}
}

// staysLeader says whether a member still leads that led in its last run, age
// seconds ago, and has these tags on its heartbeat in the cloud.
func staysLeader(p *parameters, tags map[string]string, age int, peers ...peer) bool {
	own := peerOf(p.identity, tags, p.heartbeat, at(now+age))
	prior := priorStatus{role: roleLeader, selfHeartbeatEpoch: now}
	return decide(p, gslbSignal{healthy: true, active: true}, own, peers, prior, at(now+age)).role == roleLeader
}

func heartbeatOf(epoch int, role string) map[string]string {
	return map[string]string{"time": strconv.Itoa(epoch), tagRole: role}
}

// setTimes are the times of a set, the same for each member.
type setTimes struct{ freshnessTTL, writeThrottle, hysteresisPeriods int }

func (s setTimes) member(id string, priority int) *parameters {
	return &parameters{
		identity:          member{id: id, priority: priority},
		heartbeat:         heartbeatParameters{livenessKey: "time", freshnessTTL: s.freshnessTTL, writeThrottle: s.writeThrottle},
		hysteresisPeriods: s.hysteresisPeriods,
	}
}

// Two members that see each other are never both leader, and after enough time
// one of them is and stays it: also through a failover and back.
func TestFailoverAndBack(t *testing.T) {
	for _, times := range []setTimes{{180, 60, 3}, {180, 60, 1}, {180, 30, 2}, {180, 10, 1}, {240, 60, 1}, {180, 60, 5}} {
		t.Run(fmt.Sprintf("%+v", times), func(t *testing.T) { failoverAndBack(t, times) })
	}
}

func failoverAndBack(t *testing.T, times setTimes) {
	// Crossplane runs the function once a minute, give or take a tenth.
	const interval = 66
	set := []*parameters{times.member("a", 1), times.member("b", 2)}
	tags := make([]map[string]string, 2)
	prior := make([]priorStatus, 2)
	run := func(i int, clock time.Time) {
		h := set[i].heartbeat
		own := peerOf(set[i].identity, tags[i], h, clock)
		peers := []peer{peerOf(set[1-i].identity, tags[1-i], h, clock)}
		d := decide(set[i], gslbSignal{healthy: true, active: true}, own, peers, prior[i], clock)
		epoch := heartbeatEpoch(tags[i], h, d.heartbeatRole(), clock)
		tags[i] = heartbeatOf(epoch, d.heartbeatRole())
		prior[i] = priorStatus{role: d.role, selfHeartbeatEpoch: epoch, promotionCandidateSince: d.candidateSince, takeoverAnnouncedSince: d.announcedSince, lastHandoffTime: d.handoffTime}
	}
	// a runs until run 10 and again from run 30 on, b all the time.
	var leaders []string
	for n := range 40 {
		clock := at(now + interval*n)
		aRuns := n < 10 || n >= 30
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
				t.Fatalf("run %d: two leaders", n)
			}
			leader = "b"
		}
		if len(leaders) == 0 || leaders[len(leaders)-1] != leader {
			leaders = append(leaders, leader)
		}
	}
	// Nobody in between: while a announces at first that it leads, while b waits for
	// a's heartbeat to expire and for the hysteresis, and while it hands over.
	if diff := cmp.Diff([]string{"", "a", "", "b", "", "a"}, leaders); diff != "" {
		t.Errorf("leaders, one after the other (-want +got):\n%s", diff)
	}
}
