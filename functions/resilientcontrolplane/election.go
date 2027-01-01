package main

import (
	"fmt"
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
	handoffTime    string // when the role last changed, empty when it never has
}

// managementPolicy is the role in the words of a managed resource.
func (d decision) managementPolicy() []string {
	if d.role == roleLeader {
		return []string{"*"}
	}
	return []string{"Observe"}
}

// decide says whether this member leads. It does if k8gb calls its geo healthy
// and active, and no other member is in its way. What is in doubt makes it a
// standby: two leaders are worse than none. own is this member as the others see
// it, by the heartbeat in its cloud.
//
// Three waits keep the number of leaders at one while the leadership moves:
//   - The handoff: a member that comes back doesn't take the leadership while one
//     with a lower priority says that it leads. That one sees it alive and steps
//     down first.
//   - The hysteresis: a member that takes over from one with a higher priority
//     waits until that has been out of the way for a while. Once it leads, it
//     doesn't wait again unless it was away.
//   - The reading: a member without one above it waits until it can have read the
//     others again, unless it leads already. What it knows of them can be from
//     before it was away.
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
	reasons = append(reasons, blockedBy(higher, signal.found && signal.active && p.gslb.strategy == strategyFailover)...)

	if len(reasons) == 0 {
		var wait string
		wait, d.candidateSince = waitToLead(p, own, higher, lower, prior, now)
		if wait != "" {
			reasons = append(reasons, wait)
		}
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
// soleActive is true when k8gb sends the traffic to this geo under failover.
// It sends it to one geo only then, so the higher one doesn't serve: it has
// stepped down because its app is unhealthy, or its region is dead, which a
// direct read sees as a heartbeat that can't be read. Under the other strategies
// every healthy geo is active, and without a Gslb nothing says so.
func blockedBy(higher []peer, soleActive bool) []string {
	var leading, alive, unreadable []string
	for _, p := range higher {
		switch {
		case p.fresh && p.role == roleLeader:
			// Always, also under soleActive: when only the health checks between the
			// geos are cut off, each k8gb calls its own geo active, and this heartbeat
			// is what prevents a second leader.
			leading = append(leading, p.id)
		case soleActive:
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

// waitToLead says what a member that nothing blocks still waits for, if
// anything, and since when it is a candidate.
func waitToLead(p *parameters, own peer, higher, lower []peer, prior priorStatus, now time.Time) (reason string, candidateSince int) {
	var leading []string
	for _, other := range lower {
		if other.fresh && other.role == roleLeader {
			leading = append(leading, other.id)
		}
	}
	if len(leading) > 0 {
		return "waiting for lower-priority leader(s) " + pythonList(leading) + " to release (two-phase handoff)", 0
	}

	epoch := int(now.Unix())
	window := max(1, p.hysteresisPeriods) * max(1, p.heartbeat.writeThrottle)
	if leadsStill(p, own, prior, now, window) {
		return "", 0
	}
	if len(higher) == 0 {
		return waitToRead(p, lower, prior, epoch, window)
	}
	if prior.promotionCandidateSince <= 0 {
		return "promotion candidate; starting hysteresis", epoch
	}
	if elapsed := epoch - prior.promotionCandidateSince; elapsed < window {
		return fmt.Sprintf("hysteresis %ds/%ds", elapsed, window), prior.promotionCandidateSince
	}
	return "", 0
}

// usualDelay is how much older than writeThrottleSeconds, in seconds, the last
// heartbeat of a member can be that wasn't away. Crossplane runs the function
// about once a minute, and one run may fail.
const usualDelay = 120

// waitToRead is what a member without one above it waits for at epoch, the time
// of this run: until the provider can have read every other member again. Only a
// member that leads and wasn't away doesn't wait.
func waitToRead(p *parameters, lower []peer, prior priorStatus, epoch, hysteresis int) (reason string, candidateSince int) {
	if len(lower) == 0 || p.heartbeat.direct { // there is none to read, or this run has read them
		return "", 0
	}
	sinceLastRun := epoch - prior.selfHeartbeatEpoch
	// With short times this is longer than what leadsStill allows. Stepping down
	// again and again in normal operation would make no set of them safer.
	if prior.role == roleLeader && sinceLastRun <= p.heartbeat.writeThrottle+usualDelay {
		return "", 0
	}
	since := prior.promotionCandidateSince
	// A wait from before the member was away doesn't count. The limit is the time
	// in which another one can take over, and not a shorter one: where Crossplane
	// runs the function more seldom than that, the wait would never end.
	if since <= 0 || sinceLastRun > max(p.heartbeat.freshnessTTL, usualDelay)+hysteresis {
		since = epoch
	}
	round := int(p.heartbeat.longestPoll().Seconds())
	if elapsed := epoch - since; elapsed < round {
		return fmt.Sprintf("waiting to read the other members' heartbeats again: %ds/%ds", elapsed, round), since
	}
	// By now every heartbeat was read within the last round. That of a living
	// leader was fresh then, but may have got too old since.
	var maybeLeading []string
	limit := p.heartbeat.freshnessTTL + round
	for _, other := range lower {
		if other.role == roleLeader && other.age <= limit {
			maybeLeading = append(maybeLeading, other.id)
		}
	}
	if len(maybeLeading) > 0 {
		return fmt.Sprintf("lower-priority leader(s) %s may still be alive, waiting until their last heartbeat is older than %ds",
			pythonList(maybeLeading), limit), since
	}
	return "", 0
}

// leadsStill says whether this member has led without a break up to now. That its
// status says leader isn't enough: it may have been away since, and another
// member may have taken over. None has in two cases:
//
//   - Its status is no older than the hysteresis, which a member that takes over
//     waits out. Only the one with the highest priority waits for less. This
//     member steps down when it reads that one's heartbeat.
//   - Its own heartbeat, as last seen in its cloud, says leader and isn't older
//     than freshnessTTLSeconds. Up to then it counts as alive for all others that
//     can read it, whether they wait or not. The status has to be as recent: if
//     it isn't, the run that wrote the heartbeat didn't get to write the status.
//
// With a short hysteresis the second one is what keeps a leader: in normal
// operation the heartbeat gets older than writeThrottleSeconds by the time until
// Crossplane runs the function again, about a minute.
func leadsStill(p *parameters, own peer, prior priorStatus, now time.Time, hysteresis int) bool {
	if prior.role != roleLeader {
		return false
	}
	age := int(now.Unix()) - prior.selfHeartbeatEpoch
	return age <= hysteresis || own.fresh && own.role == roleLeader && age <= p.heartbeat.freshnessTTL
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
