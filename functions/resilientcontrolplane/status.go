package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/resource"
)

// priorStatus is what the last run has written to the XR's status and this one
// goes on from.
type priorStatus struct {
	role                    string // empty before the first run
	selfHeartbeatEpoch      int
	promotionCandidateSince int // 0 when it wasn't a candidate
	takeoverAnnouncedSince  int // 0 when it hasn't announced a takeover
	lastHandoffTime         string
}

func readPriorStatus(oxr *resource.Composite) (priorStatus, error) {
	text := func(path string) string {
		v, err := oxr.Resource.GetValue(path)
		if err != nil || v == nil {
			return ""
		}
		// A number comes as a float64, for which this is the shortest text that is
		// exactly it.
		return fmt.Sprint(v)
	}
	p := priorStatus{
		role:               text("status.role"),
		selfHeartbeatEpoch: parseEpoch(text("status.selfHeartbeatEpoch")),
		lastHandoffTime:    text("status.lastHandoffTime"),

		takeoverAnnouncedSince: parseEpoch(text("status.takeoverAnnouncedSince")),
	}
	if since := text("status.promotionCandidateSince"); since != "" {
		n, err := strconv.Atoi(strings.TrimSpace(since))
		if err != nil {
			return priorStatus{}, errors.Wrap(err, "cannot read status.promotionCandidateSince")
		}
		p.promotionCandidateSince = n
	}
	return p, nil
}

// statusOf is the XR's status by field path. status.role and
// status.managementPolicy are what other compositions follow.
//
// It has no conditions. Ready is for function-auto-ready to set, and the API
// server refuses a condition without a lastTransitionTime.
func statusOf(in *input) map[string]any {
	peers := []any{}
	for _, p := range in.peers {
		age := p.age
		if age >= unknownAge {
			age = -1
		}
		peers = append(peers, map[string]any{
			"id":         p.id,
			"ageSeconds": age,
			"fresh":      p.fresh,
			// k8gb says nothing about a peer's geo here, so this is the one of this
			// member, for every peer.
			"gslbHealthy": in.signal.healthy,
			// Only a heartbeat that was read says that its member is down.
			"definitivelyDown": p.readable && !p.fresh,
		})
	}

	d := in.decision
	candidateSince := ""
	if d.candidateSince != 0 {
		candidateSince = strconv.Itoa(d.candidateSince)
	}
	status := map[string]any{
		"status.role":                    d.role,
		"status.managementPolicy":        d.managementPolicy(),
		"status.reason":                  d.reason,
		"status.selfHeartbeatEpoch":      in.heartbeatEpoch,
		"status.promotionCandidateSince": candidateSince,
		"status.gslb": map[string]any{
			"healthy":        in.signal.healthy,
			"isActiveForGeo": in.signal.active,
		},
		"status.peers": peers,
	}
	if d.announcedSince != 0 {
		status["status.takeoverAnnouncedSince"] = strconv.Itoa(d.announcedSince)
	}
	if d.handoffTime != "" {
		status["status.lastHandoffTime"] = d.handoffTime
	}
	return status
}
