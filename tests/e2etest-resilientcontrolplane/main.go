// Package main generates the E2ETest for the ResilientControlPlane composition:
// apply the two members of a set, wait for Ready, delete them. The
// ProviderConfigs authenticate by web identity; the output holds no secret.
//
// In use, each member is on a control plane of its own. Here both are on one, in
// two namespaces, because the objects they compose have fixed names. What one
// knows of the other is its entry in the list of the members. The cloud resources
// are two SSM parameters, recon-heartbeat-<id> of each member.
//
// What a pass shows: each member has written its heartbeat to AWS and has found
// the heartbeat of the other one there, by the list alone. A member is Ready only
// when all that it composes is, and that is these two.
//
// What it doesn't show:
//   - The role. An E2ETest waits for conditions, and who leads isn't one. The
//     composition tests cover the election.
//   - A failover or a failback: both members live until the test ends.
//   - k8gb, which isn't installed: it needs a load balancer and a delegated DNS
//     zone.
//   - The heartbeats in Azure and GCP.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	metav1 "dev.upbound.io/models/io/k8s/meta/v1"
	metav1alpha1 "dev.upbound.io/models/io/upbound/dev/meta/v1alpha1"
	awsv1beta1 "dev.upbound.io/models/io/upbound/m/aws/v1beta1"
	resilientv1alpha1 "dev.upbound.io/models/io/upbound/platform/resilient/v1alpha1"
)

// The ids of the members, which are also the names of their composite resources.
const (
	memberA = "configuration-resilient-ctp-a"
	memberB = "configuration-resilient-ctp-b"
)

// The namespaces of the members. namespaceA is there on every control plane, the
// test creates namespaceB.
const (
	namespaceA = "default"
	namespaceB = "resilient-ctp-b"
)

// Where both members are.
const (
	region = "us-west-2"
	geoTag = "us"
)

// The ranks of the members: a is the preferred leader.
const (
	priorityA = 1
	priorityB = 2
)

func main() {
	test := metav1alpha1.E2ETest{
		APIVersion: ptr.To(metav1alpha1.E2ETestAPIVersionmetaDevUpboundIoV1Alpha1),
		Kind:       ptr.To(metav1alpha1.E2ETestKindE2ETest),
		Metadata:   &metav1.ObjectMeta{Name: ptr.To("resilientcontrolplane")},
		Spec: &metav1alpha1.E2ETestSpec{
			Crossplane: &metav1alpha1.E2ETestSpecCrossplane{
				AutoUpgrade: &metav1alpha1.E2ETestSpecCrossplaneAutoUpgrade{
					Channel: ptr.To(metav1alpha1.E2ETestSpecCrossplaneAutoUpgradeChannelNone),
				},
				State:   ptr.To(metav1alpha1.E2ETestSpecCrossplaneStateRunning),
				Version: ptr.To("2.5.0-up.2"),
			},
			DefaultConditions: &[]string{"Ready"},
			InitResources:     &[]metav1alpha1.E2ETestSpecInitResourcesItem{activationPolicy()},
			Manifests: &[]metav1alpha1.E2ETestSpecManifestsItem{
				toMap(resilientControlPlane(memberA, namespaceA, priorityA)),
				toMap(resilientControlPlane(memberB, namespaceB, priorityB)),
			},
			ExtraResources: &[]metav1alpha1.E2ETestSpecExtraResourcesItem{
				namespace(namespaceB),
				toMap(providerConfig(namespaceA)),
				toMap(providerConfig(namespaceB)),
			},
			SkipDelete:            ptr.To(false),
			SetupTimeoutSeconds:   ptr.To(600),
			TimeoutSeconds:        ptr.To(1800),
			CleanupTimeoutSeconds: ptr.To(600),
		},
	}
	out, err := yaml.Marshal(map[string]any{"items": []any{test}})
	if err != nil {
		fmt.Fprintf(os.Stderr, "encoding YAML: %v\n", err)
		os.Exit(1)
	}
	fmt.Print(string(out))
}

// activationPolicy disables the default ManagedResourceActivationPolicy, to
// enable only the required CRDs via the configuration's own.
func activationPolicy() map[string]any {
	return map[string]any{
		"apiVersion": "apiextensions.crossplane.io/v1alpha1",
		"kind":       "ManagedResourceActivationPolicy",
		"metadata":   map[string]any{"name": "default"},
		"spec":       map[string]any{"activate": []any{""}},
	}
}

// resilientControlPlane is the member with the id.
func resilientControlPlane(id, namespace string, priority int) resilientv1alpha1.ResilientControlPlane {
	return resilientv1alpha1.ResilientControlPlane{
		APIVersion: ptr.To(resilientv1alpha1.ResilientControlPlaneAPIVersionresilientPlatformUpboundIoV1Alpha1),
		Kind:       ptr.To(resilientv1alpha1.ResilientControlPlaneKindResilientControlPlane),
		Metadata: &metav1.ObjectMeta{
			Name:      ptr.To(id),
			Namespace: ptr.To(namespace),
		},
		Spec: &resilientv1alpha1.ResilientControlPlaneSpec{
			Identity: &resilientv1alpha1.ResilientControlPlaneSpecIdentity{
				ID:       ptr.To(id),
				Provider: ptr.To(resilientv1alpha1.ResilientControlPlaneSpecIdentityProvideraws),
				Region:   ptr.To(region),
				GeoTag:   ptr.To(geoTag),
				Priority: ptr.To(priority),
			},
			// The same list for every member.
			Members: &[]resilientv1alpha1.ResilientControlPlaneSpecMembersItem{
				member(memberA, priorityA),
				member(memberB, priorityB),
			},
			Gslb: &resilientv1alpha1.ResilientControlPlaneSpecGslb{
				Hostname: ptr.To("app.example.com"),
			},
			K8Gb: &resilientv1alpha1.ResilientControlPlaneSpecK8Gb{
				Install: ptr.To(resilientv1alpha1.ResilientControlPlaneSpecK8GbInstallnever),
			},
			// Longer than the test can take, so that no member looks dead to the
			// other, however seldom the provider reads its heartbeat.
			Heartbeat: &resilientv1alpha1.ResilientControlPlaneSpecHeartbeat{
				FreshnessTTLSeconds: ptr.To(3600),
			},
		},
	}
}

func member(id string, priority int) resilientv1alpha1.ResilientControlPlaneSpecMembersItem {
	return resilientv1alpha1.ResilientControlPlaneSpecMembersItem{
		ID:       ptr.To(id),
		Provider: ptr.To(resilientv1alpha1.ResilientControlPlaneSpecMembersItemProvideraws),
		Region:   ptr.To(region),
		GeoTag:   ptr.To(geoTag),
		Priority: ptr.To(priority),
	}
}

func namespace(name string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": name},
	}
}

// providerConfig is the one that a member uses by default, for its own heartbeat
// and for that of its peer. It has to be in the member's namespace.
func providerConfig(namespace string) awsv1beta1.ProviderConfig {
	return awsv1beta1.ProviderConfig{
		APIVersion: ptr.To(awsv1beta1.ProviderConfigAPIVersionawsMUpboundIoV1Beta1),
		Kind:       ptr.To(awsv1beta1.ProviderConfigKindProviderConfig),
		Metadata: &metav1.ObjectMeta{
			Name:      ptr.To("default"),
			Namespace: ptr.To(namespace),
		},
		Spec: &awsv1beta1.ProviderConfigSpec{
			Credentials: &awsv1beta1.ProviderConfigSpecCredentials{
				Source: ptr.To(awsv1beta1.ProviderConfigSpecCredentialsSourceUpbound),
				Upbound: &awsv1beta1.ProviderConfigSpecCredentialsUpbound{
					WebIdentity: &awsv1beta1.ProviderConfigSpecCredentialsUpboundWebIdentity{
						RoleARN: ptr.To("arn:aws:iam::609897127049:role/solutions-e2e-provider-aws"),
					},
				},
			},
		},
	}
}

func toMap(model any) map[string]any {
	var out map[string]any
	bs, err := json.Marshal(model)
	if err == nil {
		err = json.Unmarshal(bs, &out)
	}
	if err != nil {
		panic(fmt.Sprintf("converting %T: %v", model, err))
	}
	return out
}
