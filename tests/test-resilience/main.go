// Package main generates the composition tests for ResilientControlPlane.
//
// The cases in roles.go look at the decision alone: most of them expect only
// the role in the tag of the member's own heartbeat, which goes with
// status.managementPolicy (a leader has ["*"], a standby ["Observe"]). All the
// others pin the objects and the status that they are about whole, and most of
// them that nothing else is composed.
//
// The function reads the real clock, so no case may depend on it: fixtures.go
// has the times and the limits that make a case independent of it.
package main

import (
	"fmt"
	"os"
	"slices"

	"sigs.k8s.io/yaml"

	metav1alpha1 "dev.upbound.io/models/io/upbound/dev/meta/v1alpha1"
)

func main() {
	var tests []metav1alpha1.CompositionTest
	for _, c := range slices.Concat(roleCases(), heartbeatCases(), electionCases(), k8gbCases(), gslbCases()) {
		tests = append(tests, c.build())
	}
	out, err := yaml.Marshal(map[string]any{"items": tests})
	if err != nil {
		fmt.Fprintf(os.Stderr, "encoding YAML: %v\n", err)
		os.Exit(1)
	}
	fmt.Print(string(out))
}
