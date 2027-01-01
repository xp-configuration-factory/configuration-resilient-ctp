"""The two Helm releases of the k8gb install. A release that drops out of the
render is uninstalled, and k8gb takes the CRD of the Gslbs with it. So the cases
pin when both are there as strictly as what is in them."""

from .expect import (
    gslb, own_heartbeat, peer_heartbeat, release, rendered,
)
from .fixtures import (
    SERVING, case, composite, fetched_gslbs, member, observed_own_gslb,
    observed_release,
)

NLB = {"service.beta.kubernetes.io/aws-load-balancer-type": "nlb"}
DEFAULT_ZONES = [{"parentZone": "example.com",
                  "loadBalancedZone": "cloud.example.com",
                  "dnsZoneNegTTL": 30}]


def nginx_release(*, annotations, **kw):
    return release("k8gb-nginx-ingress", {
        "name": "ingress-nginx",
        "repository": "https://kubernetes.github.io/ingress-nginx",
        "version": "4.0.15",
    }, {"controller": {
        "admissionWebhooks": {"enabled": False, "patch": {"enabled": False}},
        "kind": "Deployment", "replicaCount": 1,
        "service": {"type": "LoadBalancer", "annotations": annotations},
    }}, **kw)


def k8gb_release(geo, other_geos, *, annotations, version="v0.15.0",
                 zones=DEFAULT_ZONES, edge_dns=("1.1.1.1",), log_level="info",
                 extdns=None, **kw):
    return release("k8gb-operator", {
        "name": "k8gb", "repository": "https://www.k8gb.io", "version": version,
    }, {
        "k8gb": {
            "deployCrds": True, "deployRbac": True,
            "clusterGeoTag": geo, "extGslbClustersGeoTags": other_geos,
            "dnsZones": zones, "edgeDNSServers": list(edge_dns),
            "log": {"format": "simple", "level": log_level},
            "reconcileRequeueSeconds": 30, "nsRecordTTL": 30,
            "metricsAddress": "0.0.0.0:8080"},
        "extdns": {
            "enabled": True, "interval": "20s",
            "labelFilter": "k8gb.absa.oss/dnstype=extdns", "logLevel": "debug",
            "policy": "sync", "txtOwnerId": f"k8gb-{geo}",
            "txtPrefix": f"k8gb-{geo}-", **(extdns or {})},
        "coredns": {"serviceType": "LoadBalancer",
                    "service": {"annotations": annotations}},
    }, **kw)


def _secret_env(name, key, **more):
    return {"name": name, "valueFrom": {"secretKeyRef": {
        "name": "route53", "key": key, **more}}}


def _install(name, me, peers, releases, *, k8gb, more=(), manage=False,
             observed=None, context=None):
    """A leader, its heartbeats, the releases and ``more``, and nothing else."""
    the_xr = composite(me, [*peers, me], gslb={"manage": manage}, k8gb=k8gb)
    return case(name, the_xr, rendered(the_xr, composed=[
        own_heartbeat(me, "leader"), *[peer_heartbeat(p) for p in peers],
        *releases, *more]), observed=observed, context=context)


ME = member("cp-a", "aws", 1, region="eu-north-1")
AZURE = member("cp-az", "azure", 1, region="eastus")
GCP = member("cp-gcp", "gcp", 1, region="us-east4", geo="na")

# The zones of a composite resource, and the same ones as the chart's values: the
# chart has another name for negTTL, and ignores an unknown key of a zone.
ZONES = [
    {"parentZone": "example.org", "loadBalancedZone": "app.example.org",
     "negTTL": 45},
    # negTTL has a default
    {"parentZone": "example.net", "loadBalancedZone": "app.example.net"},
]
CHART_ZONES = [
    {"parentZone": "example.org", "loadBalancedZone": "app.example.org",
     "dnsZoneNegTTL": 45},
    {"parentZone": "example.net", "loadBalancedZone": "app.example.net",
     "dnsZoneNegTTL": 30},
]
BOTH = [nginx_release(annotations=NLB), k8gb_release("us", "", annotations=NLB)]

tests = [
    # Every field given, for a member in AWS: its load balancers are NLBs. The
    # tags of the other geos are sorted, each once, without the member's own.
    # With `always` a k8gb that is there already doesn't matter.
    _install(
        "k8gb-with-every-field", ME,
        [member("cp-b", "aws", 2, geo="sa", region="sa-east-1"),
         member("cp-c", "aws", 3, geo="ap", region="ap-south-1"),
         member("cp-d", "aws", 4, geo="us", region="us-east-1"),
         member("cp-e", "aws", 5, geo="sa", region="sa-west-1"),
         member("cp-f", "aws", 6, geo="eu", region="eu-west-1")],
        [nginx_release(annotations=NLB, provider_config="helm-eu"),
         k8gb_release(
             "us", "ap,eu,sa", annotations=NLB, provider_config="helm-eu",
             version="v0.14.0", zones=CHART_ZONES,
             edge_dns=["9.9.9.9", "8.8.8.8"],
             log_level="warn", extdns={
                 "provider": {"name": "aws"},
                 "domainFilters": ["example.org", "example.net"],
                 "env": [
                     {"name": "AWS_DEFAULT_REGION", "value": "eu-north-1"},
                     _secret_env("AWS_ACCESS_KEY_ID", "access_key_id"),
                     _secret_env("AWS_SECRET_ACCESS_KEY", "secret_access_key"),
                     _secret_env("AWS_SESSION_TOKEN", "session_token",
                                 optional=True)]})],
        k8gb={"install": "always", "version": "v0.14.0",
              "helmProviderConfigName": "helm-eu", "dnsZones": ZONES,
              "edgeDNSServers": ["9.9.9.9", "8.8.8.8"], "logLevel": "warn",
              "dnsProvider": "aws", "extdnsCredentialsSecretName": "route53"},
        context=fetched_gslbs(SERVING)),

    # Without spec.k8gb it is installed too. No other cloud needs an annotation.
    _install("k8gb-with-no-field-on-azure", AZURE, [],
             [nginx_release(annotations={}),
              k8gb_release("us", "", annotations={})], k8gb=None),

    # Route53 without a Secret: external-dns takes the identity of its Pod.
    _install("k8gb-route53-without-a-secret-on-gcp", GCP, [],
             [nginx_release(annotations={}),
              k8gb_release("na", "", annotations={}, extdns={
                  "provider": {"name": "aws"},
                  "domainFilters": ["example.com"]})],
             k8gb={"dnsProvider": "aws"}),

    # The variables are AWS's: another DNS provider doesn't get them. Without a
    # zone there is nothing to filter by.
    _install("k8gb-other-dns-provider-without-zones", ME, [],
             [nginx_release(annotations=NLB),
              k8gb_release("us", "", annotations=NLB, zones=[], extdns={
                  "provider": {"name": "cloudflare"}})],
             k8gb={"dnsProvider": "cloudflare", "dnsZones": [],
                   "extdnsCredentialsSecretName": "cloudflare"}),

    # `never` renders neither, whatever is observed.
    _install("k8gb-never", ME, [], [], k8gb={"install": "never"},
             observed=[observed_release("k8gb-operator", ready=False),
                       observed_release("k8gb-nginx-ingress", ready=True)]),

    # `auto` leaves a k8gb alone that it didn't install. What it did install
    # stays: one of its objects is enough to know, since another one can be
    # missing from what is observed for a moment.
    _install("k8gb-auto-with-a-k8gb-of-someone-else", ME, [], [],
             k8gb={"install": "auto"}, context=fetched_gslbs(SERVING)),
    _install("k8gb-stays-with-only-the-operator-observed", ME, [], BOTH,
             k8gb={"install": "auto"}, context=fetched_gslbs(SERVING),
             observed=[observed_release("k8gb-operator", ready=False)]),
    _install("k8gb-stays-with-only-the-ingress-observed", ME, [], BOTH,
             k8gb={"install": "auto"}, context=fetched_gslbs(SERVING),
             observed=[observed_release("k8gb-nginx-ingress", ready=True)]),
    # The Gslb stays as well, although the operator isn't known to be ready.
    _install("k8gb-stays-with-only-the-gslb-observed", ME, [], BOTH,
             k8gb={"install": "auto"}, manage=True,
             more=[gslb({"type": "failover", "primaryGeoTag": "us"})],
             observed=[observed_own_gslb({"app.cloud.example.com": "Healthy"})]),
]
