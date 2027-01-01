package main

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/utils/ptr"

	"github.com/crossplane/function-sdk-go/errors"
	"github.com/crossplane/function-sdk-go/resource"

	resilientv1alpha1 "dev.upbound.io/models/io/upbound/platform/resilient/v1alpha1"
)

// parameters are the XR's spec, defaulted. The defaults are the XRD's. The API
// server sets those of a nested field only where its parent is given, so the
// function needs them as well.
type parameters struct {
	identity member
	// members are all control planes of the set in the order of the spec, this
	// one included.
	members []member

	gslb              gslbParameters
	k8gb              k8gbParameters
	heartbeat         heartbeatParameters
	hysteresisPeriods int
}

// A member is a control plane of the set.
type member struct {
	id       string
	provider string // the cloud that has its heartbeat
	region   string
	geoTag   string
	priority int // the lowest goes first
	// providerConfigName is the ProviderConfig for its heartbeat.
	providerConfigName string
}

type gslbParameters struct {
	manage             bool
	hostname           string
	strategy           string
	ingressClassName   string
	backendServiceName string
	demoApp            bool
}

const strategyFailover = "failover"

type k8gbParameters struct {
	install                     string
	version                     string
	dnsProvider                 string
	extdnsCredentialsSecretName string
	dnsZones                    []dnsZone
	edgeDNSServers              []string
	logLevel                    string
	helmProviderConfigName      string
}

type dnsZone struct {
	parentZone       string
	loadBalancedZone string
	negTTL           *int // nil leaves it to the chart
}

type heartbeatParameters struct {
	direct        bool // whether the function reads the peers' itself
	livenessKey   string
	freshnessTTL  int // in seconds, as is writeThrottle
	writeThrottle int
	readTimeout   time.Duration
}

// otherMembers are the members but for this control plane itself.
func (p *parameters) otherMembers() []member {
	var peers []member
	for _, m := range p.members {
		if m.id != p.identity.id {
			peers = append(peers, m)
		}
	}
	return peers
}

func readParameters(oxr *resource.Composite) (*parameters, error) {
	// Only the spec: the status is read apart (status.go), and nothing in it that
	// the model doesn't accept may stop the function.
	var xr struct {
		Spec resilientv1alpha1.ResilientControlPlaneSpec `json:"spec"`
	}
	if err := convertViaJSON(&xr, oxr.Resource); err != nil {
		return nil, errors.Wrap(err, "cannot convert composite resource")
	}
	spec := xr.Spec
	failback := ptr.Deref(spec.Failback, resilientv1alpha1.ResilientControlPlaneSpecFailback{})
	providerConfigName := ptr.Deref(spec.ProviderConfigName, "default")

	p := &parameters{
		gslb:              gslbParametersOf(ptr.Deref(spec.Gslb, resilientv1alpha1.ResilientControlPlaneSpecGslb{})),
		k8gb:              k8gbParametersOf(ptr.Deref(spec.K8Gb, resilientv1alpha1.ResilientControlPlaneSpecK8Gb{})),
		heartbeat:         heartbeatParametersOf(ptr.Deref(spec.Heartbeat, resilientv1alpha1.ResilientControlPlaneSpecHeartbeat{})),
		hysteresisPeriods: ptr.Deref(failback.HysteresisPeriods, 3),
	}

	// The API server lets no XR without these through. A local render does.
	var missing []string
	memberOf := func(path string, id, provider, region, geoTag *string, priority *int, providerConfig string) member {
		for _, f := range []struct {
			name  string
			isSet bool
		}{
			{"id", id != nil}, {"provider", provider != nil}, {"region", region != nil}, {"priority", priority != nil},
		} {
			if !f.isSet {
				missing = append(missing, path+"."+f.name)
			}
		}
		return member{
			id:                 ptr.Deref(id, ""),
			provider:           ptr.Deref(provider, ""),
			region:             ptr.Deref(region, ""),
			geoTag:             ptr.Deref(geoTag, ""),
			priority:           ptr.Deref(priority, 0),
			providerConfigName: providerConfig,
		}
	}
	i := ptr.Deref(spec.Identity, resilientv1alpha1.ResilientControlPlaneSpecIdentity{})
	p.identity = memberOf("spec.identity", i.ID, (*string)(i.Provider), i.Region, i.GeoTag, i.Priority, providerConfigName)
	for n, m := range ptr.Deref(spec.Members, nil) {
		p.members = append(p.members, memberOf(fmt.Sprintf("spec.members[%d]", n),
			m.ID, (*string)(m.Provider), m.Region, m.GeoTag, m.Priority, ptr.Deref(m.ProviderConfigName, providerConfigName)))
	}
	if len(missing) > 0 {
		return nil, errors.Errorf("required but not set: %s", strings.Join(missing, ", "))
	}
	return p, nil
}

func gslbParametersOf(g resilientv1alpha1.ResilientControlPlaneSpecGslb) gslbParameters {
	return gslbParameters{
		manage:             ptr.Deref(g.Manage, true),
		hostname:           ptr.Deref(g.Hostname, ""),
		strategy:           string(ptr.Deref(g.Strategy, strategyFailover)),
		ingressClassName:   ptr.Deref(g.IngressClassName, "nginx"),
		backendServiceName: ptr.Deref(g.BackendServiceName, "app"),
		demoApp:            ptr.Deref(g.DemoApp, false),
	}
}

func k8gbParametersOf(k resilientv1alpha1.ResilientControlPlaneSpecK8Gb) k8gbParameters {
	p := k8gbParameters{
		install:                     string(ptr.Deref(k.Install, installAuto)),
		version:                     ptr.Deref(k.Version, k8gbVersion),
		dnsProvider:                 string(ptr.Deref(k.DNSProvider, "")),
		extdnsCredentialsSecretName: ptr.Deref(k.ExtdnsCredentialsSecretName, ""),
		edgeDNSServers:              ptr.Deref(k.EdgeDNSServers, []string{"1.1.1.1"}),
		logLevel:                    string(ptr.Deref(k.LogLevel, "info")),
		helmProviderConfigName:      ptr.Deref(k.HelmProviderConfigName, "default"),
	}
	if k.DNSZones == nil {
		p.dnsZones = []dnsZone{{parentZone: "example.com", loadBalancedZone: "cloud.example.com", negTTL: ptr.To(30)}}
	}
	for _, z := range ptr.Deref(k.DNSZones, nil) {
		p.dnsZones = append(p.dnsZones, dnsZone{
			parentZone:       ptr.Deref(z.ParentZone, ""),
			loadBalancedZone: ptr.Deref(z.LoadBalancedZone, ""),
			negTTL:           z.NegTTL,
		})
	}
	return p
}

func heartbeatParametersOf(h resilientv1alpha1.ResilientControlPlaneSpecHeartbeat) heartbeatParameters {
	return heartbeatParameters{
		direct:        ptr.Deref(h.Read, "mr") == resilientv1alpha1.ResilientControlPlaneSpecHeartbeatReaddirectAPI,
		livenessKey:   ptr.Deref(h.LivenessKey, "last-reconciliation-timestamp-utc"),
		freshnessTTL:  ptr.Deref(h.FreshnessTTLSeconds, 180),
		writeThrottle: ptr.Deref(h.WriteThrottleSeconds, 60),
		// Enough for the first read in another cloud, which also gets a token there.
		// Later ones take less than a second.
		readTimeout: time.Duration(ptr.Deref(h.ReadTimeoutSeconds, 10)) * time.Second,
	}
}
