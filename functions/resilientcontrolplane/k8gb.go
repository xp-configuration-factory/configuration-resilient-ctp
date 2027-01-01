package main

import (
	"maps"
	"slices"
	"strings"

	"k8s.io/utils/ptr"

	"github.com/crossplane/function-sdk-go/resource"

	helmv1beta1 "dev.upbound.io/models/io/crossplane/m/helm/v1beta1"
)

const (
	keyIngressNginx resource.Name = "k8gb-nginx-ingress"
	keyK8gbOperator resource.Name = "k8gb-operator"
)

// The values of spec.k8gb.install. With never there is nothing to do.
const (
	installAuto   = "auto"
	installAlways = "always"
)

// k8gbNamespace is where both charts are installed.
const k8gbNamespace = "k8gb"

// k8gbInstall is k8gb and the ingress controller that it needs, as Helm releases.
type k8gbInstall struct{ noValidate }

func (k8gbInstall) Build(in *input) (built, error) {
	if !installsK8gb(in) {
		return built{}, nil
	}
	resources, err := toComposedResources(in, map[resource.Name]any{
		keyIngressNginx: release(in, chart(ingressNginxChart, ingressNginxRepository, ingressNginxVersion), ingressNginxValues(in)),
		keyK8gbOperator: release(in, chart(k8gbChart, k8gbRepository, in.k8gb.version), k8gbValues(in)),
	})
	return built{resources: resources}, err
}

// installsK8gb leaves a k8gb alone with auto that someone else has installed,
// which a Gslb gives away.
//
// What this XR has installed has to stay, or provider-helm uninstalls k8gb, and
// the CRD of the Gslbs goes with it. The XR then can't be reconciled any more, as
// it has a Gslb itself. So its own Gslb is no sign of someone else's k8gb, and one
// of the resources that come with the install is enough to keep all of it: any of
// them can be missing from what is observed for a moment.
func installsK8gb(in *input) bool {
	switch in.k8gb.install {
	case installAlways:
		return true
	case installAuto:
		return in.k8gbInstalled || !in.signal.found
	default:
		return false
	}
}

func chart(name, repository, version string) *helmv1beta1.ReleaseSpecForProviderChart {
	return &helmv1beta1.ReleaseSpecForProviderChart{Name: &name, Repository: &repository, Version: &version}
}

func release(in *input, chart *helmv1beta1.ReleaseSpecForProviderChart, values map[string]any) *helmv1beta1.Release {
	return &helmv1beta1.Release{
		APIVersion: ptr.To(helmv1beta1.ReleaseAPIVersionhelmMCrossplaneIoV1Beta1),
		Kind:       ptr.To(helmv1beta1.ReleaseKindRelease),
		Spec: &helmv1beta1.ReleaseSpec{
			ProviderConfigRef: &helmv1beta1.ReleaseSpecProviderConfigRef{
				Kind: ptr.To("ProviderConfig"),
				Name: ptr.To(in.k8gb.helmProviderConfigName),
			},
			ForProvider: &helmv1beta1.ReleaseSpecForProvider{
				Chart:     chart,
				Namespace: ptr.To(k8gbNamespace),
				Values:    &values,
				// The load balancer of k8gb's CoreDNS often takes longer than Helm
				// waits. The release would then be failed for good although k8gb runs,
				// and the Gslb, which waits for it to be ready, would never come.
				Wait: ptr.To(false),
			},
		},
	}
}

// ingressNginxValues make the controller a Deployment behind a load balancer,
// which gives the ingress of the Gslb an address. A DaemonSet with host ports
// can't be scheduled where the ports 80 and 443 of a node are taken.
func ingressNginxValues(in *input) map[string]any {
	return map[string]any{
		"controller": map[string]any{
			"admissionWebhooks": map[string]any{
				"enabled": false,
				"patch":   map[string]any{"enabled": false},
			},
			"kind":         "Deployment",
			"replicaCount": 1,
			"service": map[string]any{
				"type":        "LoadBalancer",
				"annotations": loadBalancerAnnotations(in),
			},
		},
	}
}

func k8gbValues(in *input) map[string]any {
	zones := []any{}
	for _, z := range in.k8gb.dnsZones {
		zone := map[string]any{"parentZone": z.parentZone, "loadBalancedZone": z.loadBalancedZone}
		if z.negTTL != nil {
			// The chart's own name for it. It ignores an unknown key of a zone.
			zone["dnsZoneNegTTL"] = *z.negTTL
		}
		zones = append(zones, zone)
	}
	return map[string]any{
		"k8gb": map[string]any{
			"deployCrds":              true,
			"deployRbac":              true,
			"clusterGeoTag":           in.identity.geoTag,
			"extGslbClustersGeoTags":  strings.Join(otherGeoTags(in.parameters), ","),
			"dnsZones":                zones,
			"edgeDNSServers":          in.k8gb.edgeDNSServers,
			"log":                     map[string]any{"format": "simple", "level": in.k8gb.logLevel},
			"reconcileRequeueSeconds": 30,
			"nsRecordTTL":             30,
			"metricsAddress":          "0.0.0.0:8080",
		},
		"extdns": externalDNSValues(in),
		// At the top level, beside k8gb: the schema of the chart's values refuses it
		// inside. With a load balancer k8gb takes the addresses of the cluster from
		// the Service of CoreDNS. Otherwise it would need an ingress with the label
		// k8gb.io/ip-source=true to start.
		"coredns": map[string]any{
			"serviceType": "LoadBalancer",
			"service":     map[string]any{"annotations": loadBalancerAnnotations(in)},
		},
	}
}

// otherGeoTags are the sorted geo tags of the other members, each once.
func otherGeoTags(p *parameters) []string {
	tags := map[string]bool{}
	for _, m := range p.members {
		if m.geoTag != "" && m.geoTag != p.identity.geoTag {
			tags[m.geoTag] = true
		}
	}
	return slices.Sorted(maps.Keys(tags))
}

// loadBalancerAnnotations ask for a layer 4 load balancer. Only AWS needs to be
// asked.
func loadBalancerAnnotations(in *input) map[string]any {
	if in.identity.provider != providerAWS {
		return map[string]any{}
	}
	return map[string]any{"service.beta.kubernetes.io/aws-load-balancer-type": "nlb"}
}

// externalDNSValues are for the external-dns that comes with k8gb and delegates
// the load balanced zones to it.
func externalDNSValues(in *input) map[string]any {
	id := "k8gb-" + in.identity.geoTag
	values := map[string]any{
		"enabled":     true,
		"interval":    "20s",
		"labelFilter": "k8gb.absa.oss/dnstype=extdns",
		"logLevel":    "debug",
		"policy":      "sync",
		"txtOwnerId":  id,
		"txtPrefix":   id + "-",
	}
	if in.k8gb.dnsProvider == "" {
		return values
	}
	values["provider"] = map[string]any{"name": in.k8gb.dnsProvider}
	var parentZones []any
	for _, z := range in.k8gb.dnsZones {
		if z.parentZone != "" {
			parentZones = append(parentZones, z.parentZone)
		}
	}
	if len(parentZones) > 0 {
		values["domainFilters"] = parentZones
	}
	if in.k8gb.dnsProvider == "aws" && in.k8gb.extdnsCredentialsSecretName != "" {
		values["env"] = route53Env(in)
	}
	return values
}

// route53Env has the AWS credentials of the user's Secret.
func route53Env(in *input) []any {
	var env []any
	if in.identity.region != "" {
		env = append(env, map[string]any{"name": "AWS_DEFAULT_REGION", "value": in.identity.region})
	}
	fromSecret := func(name, key string) map[string]any {
		ref := map[string]any{"name": in.k8gb.extdnsCredentialsSecretName, "key": key}
		return map[string]any{"name": name, "valueFrom": map[string]any{"secretKeyRef": ref}}
	}
	token := fromSecret("AWS_SESSION_TOKEN", "session_token")
	// Only temporary credentials have one.
	token["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any)["optional"] = true
	return append(env,
		fromSecret("AWS_ACCESS_KEY_ID", "access_key_id"),
		fromSecret("AWS_SECRET_ACCESS_KEY", "secret_access_key"),
		token)
}
