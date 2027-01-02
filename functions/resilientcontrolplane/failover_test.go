package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// A simulation runs the election of a set second by second, with what is between
// its members: the time until a heartbeat is in the cloud and until the provider
// of another member reads it, and until k8gb has noticed that a geo is down. The
// first member is the preferred one.
type simulation struct {
	times    setTimes
	direct   bool   // heartbeat.read: directApi
	strategy string // gslb.strategy
	geos     []geo
}

// A geo is a member with its application. The times are seconds of the
// simulation.
type geo struct {
	ill    []span // the application is unhealthy
	down   []span // the control plane doesn't run, and the application neither
	hidden []span // the cloud with its heartbeat can't be read
}

type span struct{ from, to int }

const forever = math.MaxInt32

func within(spans []span, t int) bool {
	return slices.ContainsFunc(spans, func(s span) bool { return s.from <= t && t < s.to })
}

func (g geo) healthy(t int) bool { return !within(g.ill, t) && !within(g.down, t) }

// A change is a member that starts or stops to lead.
type change struct {
	at, member int
	leads      bool
}

// run returns every change of a leader in the first seconds of the simulation.
// It is an error if two members lead at the same time.
func (s simulation) run(r *rand.Rand, seconds int) ([]change, error) {
	type write struct {
		visible int
		tags    map[string]string
	}
	type state struct {
		parameters *parameters
		prior      priorStatus
		nextRun    int
		cloud      []write // its heartbeat, the newest last
		lag        int     // how late its k8gb notices another geo
		seen       []map[string]string
		nextRead   []int
	}
	between := func(from, to int) int { return from + r.IntN(to-from+1) }

	set := make([]*state, len(s.geos))
	for i := range set {
		p := s.times.member(string(rune('a'+i)), i+1)
		p.gslb.strategy, p.heartbeat.direct = s.strategy, s.direct
		set[i] = &state{
			parameters: p, nextRun: between(0, 66), lag: between(0, 60),
			seen: make([]map[string]string, len(s.geos)), nextRead: make([]int, len(s.geos)),
		}
	}
	inCloud := func(j, t int) map[string]string {
		if within(s.geos[j].hidden, t) {
			return nil
		}
		for _, w := range slices.Backward(set[j].cloud) {
			if w.visible <= t {
				return w.tags
			}
		}
		return nil
	}

	var changes []change
	leader := -1
	for t := range seconds {
		for i, me := range set {
			if within(s.geos[i].down, t) {
				continue
			}
			poll := int(me.parameters.heartbeat.pollInterval().Seconds())
			for j := range set {
				if t >= me.nextRead[j] {
					// The provider keeps what it has when it can't read.
					if tags := inCloud(j, t); tags != nil {
						me.seen[j] = tags
					}
					me.nextRead[j] = t + between(poll-30, poll+30)
				}
			}
			if t < me.nextRun {
				continue
			}
			me.nextRun = t + between(54, 66)

			clock, h := at(now+t), me.parameters.heartbeat
			var peers []peer
			for j, other := range set {
				if j == i {
					continue
				}
				tags := me.seen[j]
				if s.direct {
					tags = inCloud(j, t)
				}
				peers = append(peers, peerOf(other.parameters.identity, tags, h, clock))
			}
			// Under failover k8gb answers with the preferred geo while that is
			// healthy, and with all healthy ones otherwise.
			healthy := s.geos[i].healthy(t)
			active := healthy && (s.strategy != strategyFailover || i == 0 || !s.geos[0].healthy(t-me.lag))
			signal := gslbSignal{found: true, healthy: healthy, active: active}

			var own map[string]string
			if len(me.cloud) > 0 {
				own = me.cloud[len(me.cloud)-1].tags
			}
			d := decide(me.parameters, signal, peerOf(me.parameters.identity, own, h, clock), peers, me.prior, clock)
			epoch := heartbeatEpoch(own, h, d.heartbeatRole(), clock)
			if tags := heartbeatOf(epoch, d.heartbeatRole()); own["time"] != tags["time"] || own[tagRole] != tags[tagRole] {
				me.cloud = append(me.cloud, write{visible: t + between(1, 10), tags: tags})
			}
			if led := me.prior.role == roleLeader; led != (d.role == roleLeader) {
				changes = append(changes, change{t, i, !led})
			}
			me.prior = priorStatus{
				role: d.role, selfHeartbeatEpoch: epoch, lastHandoffTime: d.handoffTime,
				promotionCandidateSince: d.candidateSince, takeoverAnnouncedSince: d.announcedSince,
			}

			if d.role != roleLeader {
				if leader == i {
					leader = -1
				}
				continue
			}
			if leader >= 0 && leader != i && !within(s.geos[leader].down, t) {
				return changes, fmt.Errorf("after %d seconds %s leads beside %s: %v", t, me.parameters.identity.id,
					set[leader].parameters.identity.id, changes)
			}
			leader = i
		}
	}
	return changes, nil
}

// The preferred member fails and comes back at random times, also in the very moment
// in which the next one takes over. That one's heartbeat doesn't show it yet, and
// neither does its k8gb know that the preferred geo is back.
func TestFailbackWhileAnotherTakesOver(t *testing.T) {
	const seconds, samples = 12000, 400
	// It is there for long enough each time to become leader: a member that is away
	// again before that isn't what this is about.
	outages := func(r *rand.Rand) []span {
		var spans []span
		for from := 900 + r.IntN(600); from < seconds-1500; {
			to := from + 30 + r.IntN(770)
			spans = append(spans, span{from, to})
			from = to + 700 + r.IntN(900)
		}
		return spans
	}
	cases := map[string]struct {
		strategy string
		geos     func(outages []span) []geo
	}{
		"Unhealthy": {strategyFailover, func(o []span) []geo { return []geo{{ill: o}, {}} }},
		"Down":      {strategyFailover, func(o []span) []geo { return []geo{{down: o}, {}} }},
		// The heartbeats alone decide.
		"DownWithRoundRobin": {"roundRobin", func(o []span) []geo { return []geo{{down: o}, {}} }},
		// Nothing tells the preferred member that the other one leads.
		"DownWhileTheOtherCannotBeRead": {strategyFailover, func(o []span) []geo {
			return []geo{{down: o}, {hidden: []span{{0, forever}}}}
		}},
	}
	for name, tc := range cases {
		for _, direct := range []bool{false, true} {
			for _, times := range []setTimes{{180, 60, 3}, {300, 60, 3}} {
				t.Run(fmt.Sprintf("%s/direct=%t/%+v", name, direct, times), func(t *testing.T) {
					t.Parallel()
					r := rand.New(rand.NewPCG(3, 4)) // the same in every run of the test
					failed, longest := 0, 0
					for range samples {
						spans := outages(r)
						changes, err := simulation{times, direct, tc.strategy, tc.geos(spans)}.run(r, seconds)
						if err != nil {
							t.Log(err)
							failed++
							continue
						}
						// After the last outage the preferred one leads again, and stays it.
						last := changes[len(changes)-1]
						if last.member != 0 || !last.leads {
							t.Fatalf("the preferred member doesn't lead in the end: %v", changes)
						}
						longest = max(longest, last.at-spans[len(spans)-1].to)
					}
					if failed > 0 {
						t.Fatalf("two leaders in %d of %d cases", failed, samples)
					}
					t.Logf("the preferred member leads at most %d seconds after it is back", longest)
				})
			}
		}
	}
}

// With three members and more, k8gb sends the traffic to all other healthy geos
// when the preferred one is down. One member takes over all the same, and only
// one, whatever happens to the second one in the meantime.
func TestFailoverWithMoreThanTwoMembers(t *testing.T) {
	const fails, end, samples = 600, 5000, 150
	dead := geo{down: []span{{fails, forever}}}
	stepsDown := geo{ill: []span{{fails, forever}}}
	regionDown := geo{down: []span{{fails, forever}}, hidden: []span{{fails, forever}}}
	ill := geo{ill: []span{{0, forever}}}
	// Until the third member has taken over, when the second one doesn't.
	meanwhile := func(r *rand.Rand) int { return fails + r.IntN(1500) }

	cases := map[string]struct {
		geos func(r *rand.Rand) []geo
		// want is the only member that ever takes over, and by when. It may be any
		// of them if it is 0.
		want, by int
	}{
		// The second member is the next one, as soon as in a set of two.
		"SecondTakesOverFromDeadLeader": {
			geos: func(*rand.Rand) []geo { return []geo{dead, {}, {}} }, want: 1, by: fails + 660,
		},
		"SecondTakesOverFromUnhealthyLeader": {
			geos: func(*rand.Rand) []geo { return []geo{stepsDown, {}, {}} }, want: 1, by: fails + 660,
		},
		"SecondTakesOverFromDeadRegion": {
			geos: func(*rand.Rand) []geo { return []geo{regionDown, {}, {}, {}} }, want: 1, by: fails + 660,
		},
		// The second one is alive, and its heartbeat says no more than standby.
		"ThirdTakesOverWhileSecondIsUnhealthy": {
			geos: func(*rand.Rand) []geo { return []geo{dead, ill, {}} }, want: 2, by: fails + 1500,
		},
		"FourthTakesOverWhileTwoAreUnhealthy": {
			geos: func(*rand.Rand) []geo { return []geo{stepsDown, ill, ill, {}} }, want: 3, by: fails + 1900,
		},
		"ThirdTakesOverWhileTwoRegionsAreDown": {
			geos: func(*rand.Rand) []geo { return []geo{regionDown, regionDown, {}} }, want: 2, by: fails + 1500,
		},
		// It can recover at the very moment in which the third one takes over.
		"SecondRecovers": {geos: func(r *rand.Rand) []geo {
			return []geo{dead, {ill: []span{{0, meanwhile(r)}}}, {}}
		}},
		"SecondAndThirdRecover": {geos: func(r *rand.Rand) []geo {
			return []geo{stepsDown, {ill: []span{{0, meanwhile(r)}}}, {ill: []span{{0, meanwhile(r)}}}, {}}
		}},
		// It leads, and then sees the third one, which can't see it.
		"SecondCannotBeRead": {geos: func(*rand.Rand) []geo {
			return []geo{dead, {hidden: []span{{0, forever}}}, {}}
		}},
		"SecondFails": {geos: func(r *rand.Rand) []geo {
			return []geo{dead, {down: []span{{meanwhile(r), forever}}}, {}}
		}},
		"SecondComesAndGoes": {geos: func(r *rand.Rand) []geo {
			var spans []span
			for from := r.IntN(300); from < 3000; from += 400 + r.IntN(600) {
				spans = append(spans, span{from, from + 30 + r.IntN(370)})
			}
			return []geo{stepsDown, {ill: spans}, {}}
		}},
	}
	for name, tc := range cases {
		for _, direct := range []bool{false, true} {
			for _, times := range []setTimes{{180, 60, 3}, {240, 60, 1}, {300, 60, 3}} {
				t.Run(fmt.Sprintf("%s/direct=%t/%+v", name, direct, times), func(t *testing.T) {
					t.Parallel()
					r := rand.New(rand.NewPCG(1, 2)) // the same in every run of the test
					failed, last := 0, 0
					for range samples {
						changes, err := simulation{times, direct, strategyFailover, tc.geos(r)}.run(r, end)
						if err != nil {
							t.Log(err)
							failed++
							continue
						}
						// What came before the preferred member was gone is not of interest here.
						changes = slices.DeleteFunc(changes, func(c change) bool { return c.member == 0 })
						switch {
						case len(changes) == 0 || !changes[len(changes)-1].leads:
							t.Fatalf("nobody leads in the end: %v", changes)
						case tc.want != 0 && (len(changes) != 1 || changes[0].member != tc.want || changes[0].at > tc.by):
							t.Fatalf("want member %d to take over within %d seconds, and no other change: %v", tc.want, tc.by, changes)
						}
						last = max(last, changes[len(changes)-1].at)
					}
					if failed > 0 {
						t.Fatalf("two leaders in %d of %d cases", failed, samples)
					}
					t.Logf("the last change came at most %d seconds after the failure", last-fails)
				})
			}
		}
	}
}

// Who goes first, and for how long, seen by the third of three members. Its own
// wait is 3 x 60 seconds.
func TestThirdMemberLetsOthersGoFirst(t *testing.T) {
	serving := gslbSignal{found: true, healthy: true, active: true}
	gone := aged(dead("a", 1, roleLeader), 5000)
	waitedFor := func(seconds int) priorStatus {
		return priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 60, promotionCandidateSince: now - seconds}
	}
	announcedFor := func(seconds int) priorStatus {
		p := waitedFor(2000)
		p.takeoverAnnouncedSince = now - seconds
		return p
	}
	standsBy := func(reason string, waited int) decision {
		return decision{role: roleStandby, reason: reason, candidateSince: now - waited}
	}
	announces := func(reason string, waited, announced int) decision {
		return decision{role: roleStandby, reason: reason, candidateSince: now - waited, announcedSince: now - announced}
	}
	takesOver := decision{role: roleLeader, reason: reasonLeads, handoffTime: "2027-01-15T08:00:00Z"}

	cases := map[string]struct {
		direct bool
		peers  []peer
		prior  priorStatus
		want   decision
	}{
		"SecondIsAlive": {
			peers: []peer{gone, alive("b", 2, roleStandby)}, prior: waitedFor(539),
			want: standsBy("hysteresis 539s/540s, as ['b'] can take over first", 539),
		},
		"SecondIsAliveWithADirectRead": {
			direct: true, peers: []peer{gone, alive("b", 2, roleStandby)}, prior: waitedFor(359),
			want: standsBy("hysteresis 359s/360s, as ['b'] can take over first", 359),
		},
		"SecondCannotBeRead": {
			peers: []peer{unreadable("b", 2), gone}, prior: waitedFor(539),
			want: standsBy("hysteresis 539s/540s, as ['b'] can take over first", 539),
		},
		// The first one never goes first: it is what k8gb has failed over from.
		"FirstIsAlive": {peers: []peer{alive("a", 1, roleStandby), aged(gone, 271)}, prior: waitedFor(180), want: takesOver},
		// A living member can look dead for that long.
		"SecondMayBeAlive": {
			peers: []peer{gone, aged(dead("b", 2, roleStandby), 270)}, prior: waitedFor(180),
			want: standsBy("hysteresis 180s/540s, as ['b'] can take over first", 180),
		},
		"SecondIsDead":      {peers: []peer{gone, aged(dead("b", 2, roleStandby), 271)}, prior: waitedFor(180), want: takesOver},
		"SecondIsDeadEarly": {peers: []peer{gone, aged(dead("b", 2, roleStandby), 271)}, prior: waitedFor(179), want: standsBy("hysteresis 179s/180s", 179)},

		"Announces": {
			peers: []peer{gone, alive("b", 2, roleStandby)}, prior: waitedFor(540),
			want: announces("['b'] didn't take over; announcing that this member does: 0s/240s", 540, 0),
		},
		"AnnouncesWithADirectRead": {
			direct: true, peers: []peer{gone, alive("b", 2, roleStandby)}, prior: waitedFor(360),
			want: announces("['b'] didn't take over; announcing that this member does: 0s/150s", 360, 0),
		},
		"AnnouncementGoesOn": {
			peers: []peer{gone, alive("b", 2, roleStandby)}, prior: announcedFor(239),
			want: announces("['b'] didn't take over; announcing that this member does: 239s/240s", 2000, 239),
		},
		"AnnouncementIsOver":                {peers: []peer{gone, alive("b", 2, roleStandby)}, prior: announcedFor(240), want: takesOver},
		"AnnouncementIsOverWithADirectRead": {direct: true, peers: []peer{gone, alive("b", 2, roleStandby)}, prior: announcedFor(150), want: takesOver},
		// It was away before its turn came, or while it announced its takeover. The
		// others can have recovered or taken over since, so it lets them go first again.
		"TurnIsInterrupted": {
			peers: []peer{gone, alive("b", 2, roleStandby)},
			prior: priorStatus{role: roleStandby, selfHeartbeatEpoch: now - 361, promotionCandidateSince: now - 539},
			want:  decision{role: roleStandby, reason: "promotion candidate; starting hysteresis", candidateSince: now},
		},
		"AnnouncementIsInterrupted": {
			peers: []peer{gone, alive("b", 2, roleStandby)},
			prior: priorStatus{
				role: roleStandby, selfHeartbeatEpoch: now - 361, promotionCandidateSince: now - 2000, takeoverAnnouncedSince: now - 361,
			},
			want: decision{role: roleStandby, reason: "promotion candidate; starting hysteresis", candidateSince: now},
		},
		"SecondLeads": {
			peers: []peer{gone, alive("b", 2, roleLeader)}, prior: announcedFor(239),
			want: decision{role: roleStandby, reason: "higher-priority leader(s) still active: ['b']"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := setTimes{180, 60, 3}.member("c", 3)
			p.gslb.strategy, p.heartbeat.direct = strategyFailover, tc.direct
			got := decide(p, serving, peer{}, tc.peers, tc.prior, at(now))
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(decision{})); diff != "" {
				t.Errorf("decision (-want +got):\n%s", diff)
			}
		})
	}

	// Each one more that goes first makes the wait longer, so that they take turns.
	p := setTimes{180, 60, 3}.member("d", 4)
	p.gslb.strategy = strategyFailover
	got := decide(p, serving, peer{}, []peer{gone, alive("b", 2, roleStandby), unreadable("c", 3)}, waitedFor(899), at(now))
	if want := "hysteresis 899s/900s, as ['b', 'c'] can take over first"; got.reason != want {
		t.Errorf("the fourth member: %q, want %q", got.reason, want)
	}
}

// Only under failover can a member take over beside others that may be alive. With
// another strategy and without a Gslb the third one gets this far only when the
// other two are dead, so it doesn't wait for the second one, also not right after
// its heartbeat has expired.
func TestNobodyGoesFirstWithoutFailover(t *testing.T) {
	serving := gslbSignal{found: true, healthy: true, active: true}
	cases := map[string]struct {
		strategy string
		signal   gslbSignal
	}{
		"RoundRobin":  {"roundRobin", serving},
		"Geoip":       {"geoip", serving},
		"WithoutGslb": {strategyFailover, gslbSignal{healthy: true, active: true}},
	}
	for name, tc := range cases {
		for _, times := range []setTimes{{180, 60, 3}, {180, 60, 1}, {3600, 60, 3}} {
			t.Run(fmt.Sprintf("%s/%+v", name, times), func(t *testing.T) {
				p := times.member("c", 3)
				p.gslb.strategy = tc.strategy
				hysteresis := times.hysteresisPeriods * times.writeThrottle
				var prior priorStatus
				for waited := 0; waited <= hysteresis; waited += 10 {
					expired := times.freshnessTTL + 1 + waited
					peers := []peer{aged(dead("a", 1, roleLeader), expired), aged(dead("b", 2, roleStandby), expired)}
					got := decide(p, tc.signal, peer{}, peers, prior, at(now+waited))

					want := decision{role: roleStandby, candidateSince: now, reason: fmt.Sprintf("hysteresis %ds/%ds", waited, hysteresis)}
					switch waited {
					case 0:
						want.reason = "promotion candidate; starting hysteresis"
					case hysteresis:
						want = decision{role: roleLeader, reason: reasonLeads, handoffTime: at(now + waited).UTC().Format(time.RFC3339)}
					}
					if diff := cmp.Diff(want, got, cmp.AllowUnexported(decision{})); diff != "" {
						t.Fatalf("after %d seconds (-want +got):\n%s", waited, diff)
					}
					prior = priorStatus{role: got.role, selfHeartbeatEpoch: now + waited, promotionCandidateSince: got.candidateSince}
				}
			})
		}
	}
}
