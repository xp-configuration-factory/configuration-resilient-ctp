package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// decision is the outcome of the election for this member.
type decision struct {
	role   string // leader or standby
	reason string // for people
	// candidateSince is since when this member waits to take over, in epoch
	// seconds, or 0.
	candidateSince int
	// announcedSince is since when its heartbeat announces that it takes over, in
	// epoch seconds, or 0.
	announcedSince int
	handoffTime    string // when the role last changed, empty when it never has
}

// managementPolicy is the role in the words of a managed resource.
func (d decision) managementPolicy() []string {
	if d.role == roleLeader {
		return []string{"*"}
	}
	return []string{"Observe"}
}

// heartbeatRole is what the heartbeat of this member says. A takeover is announced
// by the role that the member is about to have, which every version of this
// function takes for a leader's.
func (d decision) heartbeatRole() string {
	if d.announcedSince != 0 {
		return roleLeader
	}
	return d.role
}

// decide says whether this member leads. It does if k8gb calls its geo healthy
// and active, and no other member is in its way. What is in doubt makes it a
// standby: two leaders are worse than none. own is this member as the others see
// it, by the heartbeat in its cloud.
//
// Four waits keep the number of leaders at one while the leadership moves:
//   - The handoff: a member that comes back doesn't take the leadership while one
//     with a lower priority says that it leads. That one sees it alive and steps
//     down first.
//   - The hysteresis: a member that takes over from one with a higher priority
//     waits until that has been out of the way for a while. Once it leads, it
//     doesn't wait again unless it was away.
//   - The announcement: a member says in its heartbeat that it takes over before it
//     leads. Of two that take over at the same time, at least one sees the other
//     then. The one without one above it does so unless it leads already, and any
//     other one if it isn't the next one, but takes over because those before it
//     don't.
//
// All but the handoff start anew when the member was away before they were over.
//
// A network partition can still make two leaders if a heartbeat takes longer to
// be seen than the hysteresis lasts.
func decide(p *parameters, signal gslbSignal, own peer, peers []peer, prior priorStatus, now time.Time) decision {
	var higher, lower []peer
	for _, other := range peers {
		switch {
		case other.priority < p.identity.priority:
			higher = append(higher, other)
		case other.priority > p.identity.priority:
			lower = append(lower, other)
		}
	}

	d := decision{role: roleStandby, handoffTime: prior.lastHandoffTime}
	var reasons []string
	if !signal.healthy || !signal.active {
		reasons = append(reasons, fmt.Sprintf("GSLB not eligible (healthy=%s, active=%s)",
			pythonBool(signal.healthy), pythonBool(signal.active)))
	}
	failedOver := signal.found && signal.active && p.gslb.strategy == strategyFailover
	reasons = append(reasons, blockedBy(higher, failedOver)...)

	if len(reasons) == 0 {
		w := waitToLead(p, own, higher, lower, failedOver, prior, now)
		if w.reason != "" {
			reasons = append(reasons, w.reason)
		}
		d.candidateSince, d.announcedSince = w.candidateSince, w.announcedSince
	}
	if len(reasons) == 0 {
		d.role = roleLeader
		reasons = append(reasons, "GSLB healthy+active and no higher-priority peer blocking")
	}
	if signal.missing != "" {
		reasons = append(reasons, signal.missing)
	}
	d.reason = strings.Join(reasons, "; ")

	if prior.role != "" && prior.role != d.role {
		d.handoffTime = now.UTC().Format("2006-01-02T15:04:05Z")
	}
	return d
}

// blockedBy says which members with a higher priority are in the way.
//
// failedOver is true when k8gb sends the traffic to this geo under failover. Then
// the preferred geo doesn't serve: its member has stepped down because its app is
// unhealthy, or its region is dead, which a direct read sees as a heartbeat that
// can't be read. k8gb sends the traffic to all other healthy geos then, so this
// says nothing about the members in between: waitToLead lets them go first. Under
// the other strategies every healthy geo is active at any time, and without a Gslb
// nothing says so.
func blockedBy(higher []peer, failedOver bool) []string {
	var leading, alive, unreadable []string
	for _, p := range higher {
		switch {
		case p.fresh && p.role == roleLeader:
			// Always, also under failedOver: when only the health checks between the
			// geos are cut off, each k8gb calls its own geo active, and this heartbeat
			// is what prevents a second leader.
			leading = append(leading, p.id)
		case failedOver:
		case !p.readable:
			unreadable = append(unreadable, p.id)
		case p.fresh:
			alive = append(alive, p.id)
		}
	}

	var reasons []string
	if len(leading) > 0 {
		reasons = append(reasons, "higher-priority leader(s) still active: "+pythonList(leading))
	}
	if len(alive) > 0 {
		reasons = append(reasons, "higher-priority peer(s) alive: "+pythonList(alive))
	}
	if len(unreadable) > 0 {
		reasons = append(reasons, "higher-priority peer(s) unreadable, holding standby (fail-safe): "+pythonList(unreadable))
	}
	return reasons
}

// A wait is what a member that nothing blocks still waits for, if anything.
type wait struct {
	reason                         string // empty when it leads
	candidateSince, announcedSince int    // see decision
}

// waitToLead says what a member waits for that blockedBy finds nobody in the way
// of. failedOver is the same as there.
func waitToLead(p *parameters, own peer, higher, lower []peer, failedOver bool, prior priorStatus, now time.Time) wait {
	var leading []string
	for _, other := range lower {
		if other.fresh && other.role == roleLeader {
			leading = append(leading, other.id)
		}
	}
	epoch := int(now.Unix())
	window := max(1, p.hysteresisPeriods) * max(1, p.heartbeat.writeThrottle)
	candidateSince, announcedSince := waitsSince(p, prior, epoch, window)
	if len(leading) > 0 {
		w := wait{reason: "waiting for lower-priority leader(s) " + pythonList(leading) + " to release (two-phase handoff)"}
		if len(higher) == 0 {
			w.announcedSince = cmp.Or(announcedSince, epoch)
		}
		return w
	}
	if leadsStill(p, own, higher, prior, now, window) {
		return wait{}
	}
	if len(higher) == 0 {
		return waitToReturn(p, lower, prior, epoch, candidateSince, announcedSince)
	}
	if candidateSince == 0 {
		return wait{reason: "promotion candidate; starting hysteresis", candidateSince: epoch}
	}
	var first []string
	if failedOver { // otherwise all those before this one are dead
		first = goFirst(p, higher)
	}
	turn := window + len(first)*p.heartbeat.turn()
	elapsed := epoch - candidateSince
	switch {
	case elapsed >= turn && len(first) == 0:
		return wait{}
	case elapsed >= turn:
		return announce(p, first, epoch, candidateSince, announcedSince)
	case len(first) > 0:
		return wait{reason: fmt.Sprintf("hysteresis %ds/%ds, as %s can take over first", elapsed, turn, pythonList(first)), candidateSince: candidateSince}
	default:
		return wait{reason: fmt.Sprintf("hysteresis %ds/%ds", elapsed, turn), candidateSince: candidateSince}
	}
}

// goFirst are the members with a higher priority that can take over before this
// one from the one with the highest under failover: all but those that are dead.
// They aren't in the way, so they are standbys or can't be read, and nothing says
// whether k8gb calls their geos healthy.
func goFirst(p *parameters, higher []peer) []string {
	highest := slices.MinFunc(higher, func(a, b peer) int { return a.priority - b.priority })
	// The heartbeat of a living member can look dead until it is read again.
	limit := p.heartbeat.freshnessTTL + p.heartbeat.untilRead()
	var ids []string
	for _, other := range higher {
		if other.id != highest.id && (!other.readable || other.age <= limit) {
			ids = append(ids, other.id)
		}
	}
	return ids
}

// announce lets a member take over that others could have gone before, after its
// heartbeat has said leader for long enough. Any other one has seen that within
// untilSeen, and doesn't take over from then on. If it did before, this member sees
// it within untilSeen after that, and becomes a standby. If its heartbeat can't be
// read, it has stepped down by then: it doesn't lead beside a leader. The last two
// parameters are what waitsSince says.
func announce(p *parameters, first []string, epoch, candidateSince, announcedSince int) wait {
	w := wait{candidateSince: candidateSince, announcedSince: cmp.Or(announcedSince, epoch)}
	elapsed, announcement := epoch-w.announcedSince, p.heartbeat.untilSeen()+max(p.heartbeat.untilSeen(), usualDelay)
	if elapsed >= announcement {
		return wait{}
	}
	w.reason = fmt.Sprintf("%s didn't take over; announcing that this member does: %ds/%ds", pythonList(first), elapsed, announcement)
	return w
}

// turn is how much longer a member waits for each one that goes first, so that it
// sees that one lead before its own wait ends. The other one can see up to
// untilSeen later that it may take over, and run a little later than this one, both
// when its wait starts and when it ends. Its heartbeat then needs untilSeen again.
//
// With the default times this is 2 x 120 + 120 = 360 seconds, and with directApi
// 2 x 30 + 120 = 180. It needn't be right for every delay: the announcement is what
// prevents two leaders.
func (h heartbeatParameters) turn() int { return 2*h.untilSeen() + usualDelay }

// untilSeen is the time in seconds in which every other member has seen a change of
// this member's heartbeat, if it runs then.
func (h heartbeatParameters) untilSeen() int { return timeToWrite + h.untilRead() }

// timeToWrite is the time in seconds in which a change of a heartbeat is in the
// cloud. It usually takes about 10.
const timeToWrite = 30

// untilRead is the time in seconds in which every heartbeat is read once. A direct
// read is as recent as the run.
func (h heartbeatParameters) untilRead() int {
	if h.direct {
		return 0
	}
	return int(h.longestPoll().Seconds())
}

// usualDelay is how much older than writeThrottleSeconds, in seconds, the last
// heartbeat of a member can be that wasn't away. Crossplane runs the function
// about once a minute, and one run may fail.
const usualDelay = 120

// waitsSince is since when this member has been waiting to lead at epoch, the time
// of this run, and since when its heartbeat has announced that without a break.
// Each is 0 if that starts now. What is from before the member was away doesn't
// count: what it knows of the others is from then too, and none of them has seen
// its heartbeat meanwhile.
//
// It was away if its last run is longer ago than a member with a higher number
// needs to take over from it. One with a lower number can be back sooner, but a
// shorter limit isn't possible: where Crossplane runs the function more seldom
// than that, the wait would never end.
func waitsSince(p *parameters, prior priorStatus, epoch, hysteresis int) (candidate, announced int) {
	if epoch-prior.selfHeartbeatEpoch > max(p.heartbeat.freshnessTTL, usualDelay)+hysteresis {
		return 0, 0
	}
	return max(prior.promotionCandidateSince, 0), max(prior.takeoverAnnouncedSince, 0)
}

// waitToReturn is what a member without one above it waits for at epoch, the time
// of this run. What it knows of the others can be from before it was away, and one
// of them can be taking over in this very moment, which its heartbeat doesn't show
// yet. So this member announces that it leads from the first run on in which it
// could, also while another one still leads, and that one steps down. Only a member
// that leads and wasn't away doesn't wait. The last two parameters are what
// waitsSince says.
//
// Within untilSeen every other member has seen the announcement, and doesn't take
// over from then on. If one did before, this member sees it within untilSeen after
// that. One that can't be read gets the time to run and to step down instead.
func waitToReturn(p *parameters, lower []peer, prior priorStatus, epoch, candidateSince, announcedSince int) wait {
	if len(lower) == 0 { // there is none to wait for
		return wait{}
	}
	// With short times this is longer than what leadsStill allows. Stepping down
	// again and again in normal operation would make no set of them safer.
	if prior.role == roleLeader && epoch-prior.selfHeartbeatEpoch <= p.heartbeat.writeThrottle+usualDelay {
		return wait{}
	}
	w := wait{candidateSince: cmp.Or(candidateSince, epoch), announcedSince: cmp.Or(announcedSince, epoch)}
	untilAnswered := p.heartbeat.untilSeen()
	if slices.ContainsFunc(lower, func(other peer) bool { return !other.readable }) {
		untilAnswered = max(untilAnswered, usualDelay)
	}
	if elapsed, announcement := epoch-w.announcedSince, p.heartbeat.untilSeen()+untilAnswered; elapsed < announcement {
		w.reason = fmt.Sprintf("announcing to the other members that this member takes over: %ds/%ds", elapsed, announcement)
		return w
	}
	// By now every heartbeat was read within the last round. That of a living
	// leader was fresh then, but may have got too old since.
	var maybeLeading []string
	limit := p.heartbeat.freshnessTTL + p.heartbeat.untilRead()
	for _, other := range lower {
		if other.role == roleLeader && other.age <= limit {
			maybeLeading = append(maybeLeading, other.id)
		}
	}
	if len(maybeLeading) > 0 {
		w.reason = fmt.Sprintf("lower-priority leader(s) %s may still be alive, waiting until their last heartbeat is older than %ds",
			pythonList(maybeLeading), limit)
		return w
	}
	return wait{}
}

// leadsStill says whether this member has led without a break up to now. That its
// status says leader isn't enough: it may have been away since, and another
// member may have taken over. None has in two cases:
//
//   - Its status is no older than the hysteresis, which a member that takes over
//     waits out. Only the one with the highest priority waits for less. So where
//     there is one above this member, its status also has to be no older than it
//     gets in normal operation, however long the hysteresis is.
//   - Its own heartbeat, as last seen in its cloud, says leader and isn't older
//     than freshnessTTLSeconds. Up to then it counts as alive for all others that
//     can read it, whether they wait or not. The status has to be as recent: if
//     it isn't, the run that wrote the heartbeat didn't get to write the status.
//
// With a short hysteresis the second one is what keeps a leader: in normal
// operation the heartbeat gets older than writeThrottleSeconds by the time until
// Crossplane runs the function again, about a minute. With a freshnessTTLSeconds
// that is shorter than that, the first one does.
func leadsStill(p *parameters, own peer, higher []peer, prior priorStatus, now time.Time, hysteresis int) bool {
	if prior.role != roleLeader {
		return false
	}
	limit := hysteresis
	if len(higher) > 0 {
		limit = min(limit, p.heartbeat.writeThrottle+usualDelay)
	}
	age := int(now.Unix()) - prior.selfHeartbeatEpoch
	return age <= limit || own.fresh && own.role == roleLeader && age <= p.heartbeat.freshnessTTL
}

// leadershipChange tells the user that the role of this member has changed.
func leadershipChange(in *input) string {
	from := in.prior.role
	if from == "" {
		from = "none"
	}
	return fmt.Sprintf("leadership change: %s %s -> %s (policy %s): %s", in.identity.id,
		from, in.decision.role, pythonList(in.decision.managementPolicy()), in.decision.reason)
}

// pythonList and pythonBool keep the texts as they were when this function was
// written in Python: ['cp-a', 'cp-b'] and True.
func pythonList(items []string) string {
	return "['" + strings.Join(items, "', '") + "']"
}

func pythonBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}
