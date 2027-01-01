package main

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestPeerOf(t *testing.T) {
	h := heartbeatParameters{livenessKey: "time", freshnessTTL: 180}
	m := member{id: "a", priority: 1}
	cases := map[string]struct {
		tags map[string]string
		want peer
	}{
		"Alive":           {map[string]string{"time": "1799999990", tagRole: roleLeader}, peer{readable: true, fresh: true, age: 10, role: roleLeader}},
		"AsOldAsItMayBe":  {map[string]string{"time": "1799999820"}, peer{readable: true, fresh: true, age: 180}},
		"TooOld":          {map[string]string{"time": "1799999819", tagRole: roleStandby}, peer{readable: true, age: 181, role: roleStandby}},
		"ClockIsAhead":    {map[string]string{"time": "1800000050"}, peer{readable: true, fresh: true, age: -50}},
		"CannotBeRead":    {nil, peer{age: unknownAge}},
		"WithoutTheTime":  {map[string]string{tagRole: roleLeader}, peer{age: unknownAge, role: roleLeader}},
		"TimeIsNoNumber":  {map[string]string{"time": "yesterday", tagRole: roleLeader}, peer{age: unknownAge, role: roleLeader}},
		"TimeIsNan":       {map[string]string{"time": "nan"}, peer{age: unknownAge}},
		"TimeIsEmpty":     {map[string]string{"time": ""}, peer{age: unknownAge}},
		"TimeIsNegative":  {map[string]string{"time": "-5"}, peer{age: unknownAge}},
		"KeyOfAnotherSet": {map[string]string{"other": "1799999990"}, peer{age: unknownAge}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.want.member = m
			got := peerOf(m, tc.tags, h, at(now))
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(peer{}, member{})); diff != "" {
				t.Errorf("peer (-want +got):\n%s", diff)
			}
		})
	}
}

// A time before 1970 is none, however long a heartbeat lasts.
func TestNegativeTime(t *testing.T) {
	h := heartbeatParameters{livenessKey: "time", freshnessTTL: 2 * now, writeThrottle: 2 * now}
	tags := map[string]string{"time": "-5", tagRole: roleLeader}
	if p := peerOf(member{}, tags, h, at(now)); p.readable || p.fresh {
		t.Errorf("want a peer that can't be read, got %+v", p)
	}
	if got := heartbeatEpoch(tags, h, roleLeader, at(now)); got != now {
		t.Errorf("want this member to write the time %d, got %d", now, got)
	}
}

func TestHeartbeatEpoch(t *testing.T) {
	h := heartbeatParameters{livenessKey: "time", writeThrottle: 60}
	cases := map[string]struct {
		own  map[string]string
		want int
	}{
		"None":        {nil, now},
		"Recent":      {map[string]string{"time": "1799999941", tagRole: roleLeader}, now - 59},
		"Old":         {map[string]string{"time": "1799999940", tagRole: roleLeader}, now},
		"AnotherRole": {map[string]string{"time": "1799999999", tagRole: roleStandby}, now},
		"NoNumber":    {map[string]string{"time": "nan", tagRole: roleLeader}, now},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := heartbeatEpoch(tc.own, h, roleLeader, at(now)); got != tc.want {
				t.Errorf("want %d, got %d", tc.want, got)
			}
		})
	}
}

func TestParseEpoch(t *testing.T) {
	for text, want := range map[string]int{
		"1792970780":           1792970780,
		" 1792970780 ":         1792970780,
		"1792970780.0":         1792970780,
		"1.79297078e+09":       1792970780,
		"12.9":                 12,
		"-5":                   -5,
		"":                     0,
		"abc":                  0,
		"inf":                  0,
		"nan":                  0,
		"1e999":                0,
		"99999999999999999999": 1 << 53, // always in the future, never the past
		"-1e30":                -(1 << 53),
	} {
		if got := parseEpoch(text); got != want {
			t.Errorf("%q: want %d, got %d", text, want, got)
		}
	}
}
