package main

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// The heartbeats are all that the control planes of a set know of each other.
// They are upgraded one after the other, so a heartbeat is read by older and by
// newer versions of this function: the keys and the values have to stay.
//
// A key has only lower-case letters, digits and hyphens. AWS, Azure and GCP all
// take it then.
const (
	tagRole = "resilient-role" // leader or standby
	tagID   = "resilient-cp-id"
	// The time has its key from spec.heartbeat.livenessKey. Its value is in epoch
	// seconds, as the label of a GCP bucket can't have a colon.
)

const (
	roleLeader  = "leader"
	roleStandby = "standby"
)

// unknownAge is the age of a heartbeat without a time.
const unknownAge = 1_000_000_000

// A peer is another member as its heartbeat shows it.
type peer struct {
	member

	// readable says whether there was a heartbeat with a time. One that isn't
	// readable says nothing about its member, least of all that it is dead.
	readable bool
	fresh    bool // its member is alive
	age      int  // in seconds
	role     string
}

// peerOf judges a member by the tags of its heartbeat, which are empty when it
// couldn't be read.
func peerOf(m member, tags map[string]string, h heartbeatParameters, now time.Time) peer {
	timestamp, readable := tags[h.livenessKey]
	p := peer{member: m, readable: readable, age: unknownAge, role: tags[tagRole]}
	// A time that is no number counts as dead, not as one that can't be read.
	if epoch := parseEpoch(timestamp); epoch != 0 {
		p.age = int(now.Unix()) - epoch
		p.fresh = epoch > 0 && p.age <= h.freshnessTTL
	}
	return p
}

// heartbeatEpoch is the time for this member's own heartbeat, given its tags as
// observed. It keeps the last one for writeThrottleSeconds, so that not every run
// changes the resource, unless the role changes: peers have to see that at once.
func heartbeatEpoch(own map[string]string, h heartbeatParameters, role string, now time.Time) int {
	epoch := int(now.Unix())
	last := parseEpoch(own[h.livenessKey])
	if last != 0 && epoch-last < h.writeThrottle && own[tagRole] == role {
		return last
	}
	return epoch
}

// parseEpoch reads a time in epoch seconds, and is 0 for what isn't a number. A
// heartbeat has it in decimal digits. In the XR's status it is a number, which
// reaches the function as a double and can look like 1.79297078e+09.
func parseEpoch(s string) int {
	s = strings.TrimSpace(s)
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	const limit = 1 << 53 // what a double has exactly, and far from any time
	return int(min(max(f, -limit), limit))
}
