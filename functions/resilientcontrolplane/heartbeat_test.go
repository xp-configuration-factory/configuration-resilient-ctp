package main

import (
	"fmt"
	"testing"
	"time"

	fnv1 "github.com/crossplane/function-sdk-go/proto/v1"
)

func TestPollInterval(t *testing.T) {
	cases := map[string]struct {
		freshnessTTL, writeThrottle int
		want                        time.Duration
	}{
		"Defaults":                {180, 60, time.Minute},
		"Shortest":                {30, 10, time.Minute},
		"ThrottleAboveTTL":        {30, 999999999, time.Minute},
		"StillTheShortest":        {660, 60, time.Minute},
		"ATenthOfWhatIsLeft":      {1860, 60, 3 * time.Minute},
		"LessIsLeftByTheThrottle": {1860, 660, 2 * time.Minute},
		"AsSeldomAsByDefault":     {6060, 60, 10 * time.Minute},
		"NeverMoreSeldom":         {999999999, 10, 10 * time.Minute},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := heartbeatParameters{freshnessTTL: tc.freshnessTTL, writeThrottle: tc.writeThrottle}
			if got := h.pollInterval(); got != tc.want {
				t.Errorf("want %v, got %v", tc.want, got)
			}
		})
	}
}

// A provider adds up to 5% of its own poll interval to the one of a resource, or
// takes it away. A resource with nothing left is never read again.
func TestPollIntervalOutlastsTheJitter(t *testing.T) {
	const jitter = 20 // the part of the provider's own interval
	// From the smallest values that the XRD accepts.
	for _, writeThrottle := range []int{10, 60, 600, 3600} {
		for _, freshnessTTL := range []int{30, 60, 180, 240, 660, 900, 1800, 3600, 7200, 86400} {
			h := heartbeatParameters{freshnessTTL: freshnessTTL, writeThrottle: writeThrottle}
			// The default of the providers, and the longest with which the heartbeats of
			// this set can be fresh, up to three hours.
			own := max(600, min(freshnessTTL-writeThrottle, 3*3600))
			left := h.pollInterval() - time.Duration(own)*time.Second/jitter
			if left < 30*time.Second {
				t.Errorf("freshnessTTLSeconds %d, writeThrottleSeconds %d: %v of %v are left at a provider that polls every %ds",
					freshnessTTL, writeThrottle, left, h.pollInterval(), own)
			}
		}
	}
}

// Only what this member reads through the provider is read more often: not its
// own heartbeat, and no peer's with directApi, where the function reads them.
func TestWhatIsPolledMoreOften(t *testing.T) {
	for read, want := range map[string]any{"mr": "1m0s", "directApi": nil} {
		t.Run(read, func(t *testing.T) {
			spec := set()
			spec["k8gb"] = obj{"install": "never"}
			spec["heartbeat"] = obj{"read": read}
			rsp := run(t, noCloud{}, &fnv1.RunFunctionRequest{Observed: &fnv1.State{Composite: xr(t, spec, nil)}})
			got := map[string]any{}
			for name, r := range rsp.GetDesired().GetResources() {
				got[name] = r.GetResource().AsMap()["metadata"].(obj)["annotations"].(obj)["crossplane.io/poll-interval"]
			}
			wanted := map[string]any{"heartbeat-self": nil, "heartbeat-peer-b": want, "heartbeat-peer-c": want}
			if fmt.Sprint(got) != fmt.Sprint(wanted) {
				t.Errorf("poll intervals: want %v, got %v", wanted, got)
			}
		})
	}
}
