package main

import (
	"maps"
	"strconv"
	"time"

	"k8s.io/utils/ptr"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/resource"

	metav1 "dev.upbound.io/models/io/k8s/meta/v1"
	ssmv1beta1 "dev.upbound.io/models/io/upbound/m/aws/ssm/v1beta1"
	azurev1beta1 "dev.upbound.io/models/io/upbound/m/azure/v1beta1"
	storagev1beta1 "dev.upbound.io/models/io/upbound/m/gcp/storage/v1beta1"
)

const (
	providerAWS   = "aws"
	providerAzure = "azure"
	providerGCP   = "gcp"
)

// keyOwnHeartbeat is a composition resource name, as are all key constants.
// Crossplane deletes a resource whose name is no longer composed, so a rename can
// delete a live one.
const keyOwnHeartbeat resource.Name = "heartbeat-self"

// peerHeartbeat is the composition resource name of a peer's heartbeat.
func peerHeartbeat(m member) resource.Name {
	return resource.Name("heartbeat-peer-" + m.id)
}

// heartbeatName is what the heartbeat of a member is called in its cloud. It
// follows from the id alone: the peers find it by the list of the members.
func heartbeatName(m member) string {
	return "recon-heartbeat-" + m.id
}

// heartbeats are the heartbeat of every member, in the member's own cloud: the
// cheapest resource there that has tags. This member writes its own and only
// observes the others, so each has one writer.
type heartbeats struct{}

func (heartbeats) Validate(in *input) error {
	for _, m := range append([]member{in.identity}, in.otherMembers()...) {
		switch m.provider {
		case providerAWS, providerAzure, providerGCP:
		default:
			return errors.Errorf("heartbeat resource for provider '%s' not implemented yet (see docs/ROADMAP.md)", m.provider)
		}
	}
	return nil
}

func (heartbeats) Build(in *input) (built, error) {
	models := map[resource.Name]any{
		keyOwnHeartbeat: heartbeat(in.identity, []string{"*"}, map[string]string{
			in.heartbeat.livenessKey: strconv.Itoa(in.heartbeatEpoch),
			tagRole:                  in.decision.heartbeatRole(),
			tagID:                    in.identity.id,
		}, nil),
	}
	var often map[string]string
	if !in.heartbeat.direct { // where the function reads them itself, nothing needs the provider's
		often = map[string]string{annotationPollInterval: in.heartbeat.pollInterval().String()}
	}
	for _, m := range in.otherMembers() {
		// Without tags of its own: they are only read.
		models[peerHeartbeat(m)] = heartbeat(m, []string{"Observe"}, map[string]string{}, often)
	}
	resources, err := toComposedResources(in, models)
	return built{resources: resources}, err
}

// pollInterval is how often the provider reads the heartbeat of a peer, in place
// of its own interval, 10 minutes by default. It is a tenth of what
// writeThrottleSeconds leaves of freshnessTTLSeconds, within two limits:
//
//   - At least a minute. The provider adds a random time to it, up to 5% of its
//     own interval in both directions, so 30 seconds by default. If the sum isn't
//     positive, the provider never reads the heartbeat again.
//   - At most 10 minutes, so that a change of the role is seen no later than with
//     the provider's default.
//
// A tenth is also safe with a provider that polls more seldom than by default: its
// interval fits into what is left, or no peer could look alive, and 5% of that
// is half of a tenth. Only from 200 minutes on is 5% more than the upper limit.
func (h heartbeatParameters) pollInterval() time.Duration {
	left := time.Duration(h.freshnessTTL-h.writeThrottle) * time.Second
	return min(max(left/10, time.Minute), 10*time.Minute).Truncate(time.Second)
}

// pollJitter is the longest time that a provider with the default poll interval
// adds to the one of a resource.
const pollJitter = 30 * time.Second

// longestPoll is the time in which the provider has read every peer's heartbeat
// once.
func (h heartbeatParameters) longestPoll() time.Duration { return h.pollInterval() + pollJitter }

// heartbeat is the resource in the cloud of a member. Its account, subscription
// or project is the one of the ProviderConfig. It gets the annotations beside its
// external name.
func heartbeat(m member, policies []string, tags, annotations map[string]string) any {
	all := map[string]string{annotationExternalName: heartbeatName(m)}
	maps.Copy(all, annotations)
	metadata := &metav1.ObjectMeta{Annotations: &all}
	kind, name := ptr.To("ProviderConfig"), ptr.To(m.providerConfigName)
	switch m.provider {
	case providerAWS:
		return &ssmv1beta1.Parameter{
			APIVersion: ptr.To(ssmv1beta1.ParameterAPIVersionssmAwsMUpboundIoV1Beta1),
			Kind:       ptr.To(ssmv1beta1.ParameterKindParameter),
			Metadata:   metadata,
			Spec: &ssmv1beta1.ParameterSpec{
				ManagementPolicies: policyItems[ssmv1beta1.ParameterSpecManagementPoliciesItem](policies),
				ProviderConfigRef:  &ssmv1beta1.ParameterSpecProviderConfigRef{Kind: kind, Name: name},
				ForProvider: &ssmv1beta1.ParameterSpecForProvider{
					Region: ptr.To(m.region),
					Type:   ptr.To("String"),
					// A parameter needs a value. Nothing reads this one.
					InsecureValue: ptr.To("resilient-ctp-heartbeat"),
					Tags:          &tags,
				},
			},
		}
	case providerAzure:
		return &azurev1beta1.ResourceGroup{
			APIVersion: ptr.To(azurev1beta1.ResourceGroupAPIVersionazureMUpboundIoV1Beta1),
			Kind:       ptr.To(azurev1beta1.ResourceGroupKindResourceGroup),
			Metadata:   metadata,
			Spec: &azurev1beta1.ResourceGroupSpec{
				ManagementPolicies: policyItems[azurev1beta1.ResourceGroupSpecManagementPoliciesItem](policies),
				ProviderConfigRef:  &azurev1beta1.ResourceGroupSpecProviderConfigRef{Kind: kind, Name: name},
				ForProvider:        &azurev1beta1.ResourceGroupSpecForProvider{Location: ptr.To(m.region), Tags: &tags},
			},
		}
	default: // GCP: Validate lets no other through
		return &storagev1beta1.Bucket{
			APIVersion: ptr.To(storagev1beta1.BucketAPIVersionstorageGcpMUpboundIoV1Beta1),
			Kind:       ptr.To(storagev1beta1.BucketKindBucket),
			Metadata:   metadata,
			Spec: &storagev1beta1.BucketSpec{
				ManagementPolicies: policyItems[storagev1beta1.BucketSpecManagementPoliciesItem](policies),
				ProviderConfigRef:  &storagev1beta1.BucketSpecProviderConfigRef{Kind: kind, Name: name},
				ForProvider: &storagev1beta1.BucketSpecForProvider{
					Location:                 ptr.To(m.region),
					Labels:                   &tags,
					UniformBucketLevelAccess: ptr.To(true),
					ForceDestroy:             ptr.To(false),
				},
			},
		}
	}
}

// policyItems converts management policies to a model's enum type.
func policyItems[T ~string](policies []string) *[]T {
	out := make([]T, len(policies))
	for i, p := range policies {
		out[i] = T(p)
	}
	return &out
}
