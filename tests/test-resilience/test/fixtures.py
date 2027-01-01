"""What the test cases are made of: members, composite resources, observed
objects and the CompositionTest itself.

The function reads the real clock, so no case may depend on it. Times that make
one independent of it:
  - ``LONG_AGO`` is dead with the default ``freshnessTTLSeconds`` and alive with
    ``ALWAYS_FRESH``;
  - ``FAR_FUTURE`` is always recent, whatever the limit.
"""

import copy

from models.io.k8s.apimachinery.pkg.apis.meta import v1 as k8s
from models.io.upbound.dev.meta.compositiontest import v1alpha1 as ct

COMPOSITION = "apis/resilientcontrolplane/composition.yaml"
XRD = "apis/resilientcontrolplane/definition.yaml"

# The namespace of the composite resource in the cases that use ``case``.
NAMESPACE = "resilience"

LONG_AGO = 1700000000
FAR_FUTURE = 9999999999
ALWAYS_FRESH = {"freshnessTTLSeconds": 999999999}

LIVENESS_KEY = "last-reconciliation-timestamp-utc"
# Kind of the heartbeat per cloud, and the field that holds its tags.
HEARTBEATS = {
    "aws": ("ssm.aws.m.upbound.io/v1beta1", "Parameter", "tags"),
    "azure": ("azure.m.upbound.io/v1beta1", "ResourceGroup", "tags"),
    "gcp": ("storage.gcp.m.upbound.io/v1beta1", "Bucket", "labels"),
}

MEMBER_A = {"id": "cp-a", "provider": "aws", "region": "us-east-1",
            "geoTag": "us", "priority": 1}
MEMBER_B = {"id": "cp-b", "provider": "aws", "region": "us-west-2",
            "geoTag": "us", "priority": 2}
MEMBER_AZ = {"id": "cp-az", "provider": "azure", "region": "eastus",
             "geoTag": "eu", "priority": 2}
MEMBER_AZ_PRI1 = {"id": "cp-az", "provider": "azure", "region": "eastus",
                  "geoTag": "eu", "priority": 1}
MEMBER_GCP = {"id": "cp-gcp", "provider": "gcp", "region": "asia-southeast1",
              "geoTag": "ap", "priority": 3}


def xr(name, identity, members, *, gslb=None, k8gb=None, heartbeat=None,
       failback=None, status=None):
    spec = {"identity": identity, "members": members,
            "gslb": gslb or {"hostname": "app.cloud.example.com",
                             "strategy": "failover"}}
    if k8gb:
        spec["k8gb"] = k8gb
    if heartbeat:
        spec["heartbeat"] = heartbeat
    if failback:
        spec["failback"] = failback
    obj = {"apiVersion": "resilient.platform.upbound.io/v1alpha1",
           "kind": "ResilientControlPlane",
           "metadata": {"name": name, "namespace": "default"},
           "spec": spec}
    if status:
        obj["status"] = status
    return obj


def peer_hb(cp_id, region, epoch, role):
    """An observed peer heartbeat Parameter (Observe MR)."""
    return {
        "apiVersion": "ssm.aws.m.upbound.io/v1beta1", "kind": "Parameter",
        "metadata": {
            "name": f"recon-heartbeat-{cp_id}", "namespace": "default",
            "annotations": {
                "crossplane.io/composition-resource-name": f"heartbeat-peer-{cp_id}"},
        },
        "spec": {"managementPolicies": ["Observe"],
                 "forProvider": {"region": region}},
        "status": {"atProvider": {"tags": {
            "last-reconciliation-timestamp-utc": str(epoch),
            "resilient-role": role,
            "resilient-cp-id": cp_id}}},
    }


def assert_role(role):
    return {
        "apiVersion": "ssm.aws.m.upbound.io/v1beta1", "kind": "Parameter",
        "metadata": {"annotations": {
            "crossplane.io/composition-resource-name": "heartbeat-self"}},
        "spec": {
            "forProvider": {"tags": {"resilient-role": role}},
            # v2 namespaced MRs require providerConfigRef.kind.
            "providerConfigRef": {"kind": "ProviderConfig"},
        },
    }


def peer_hb_azure(cp_id, location, epoch, role):
    """An observed peer heartbeat Resource Group (Azure Observe MR)."""
    return {
        "apiVersion": "azure.m.upbound.io/v1beta1", "kind": "ResourceGroup",
        "metadata": {
            "name": f"recon-heartbeat-{cp_id}", "namespace": "default",
            "annotations": {
                "crossplane.io/composition-resource-name": f"heartbeat-peer-{cp_id}"},
        },
        "spec": {"managementPolicies": ["Observe"],
                 "forProvider": {"location": location}},
        "status": {"atProvider": {"tags": {
            "last-reconciliation-timestamp-utc": str(epoch),
            "resilient-role": role,
            "resilient-cp-id": cp_id}}},
    }


def assert_role_azure(role):
    """Assert the Azure control plane's own heartbeat Resource Group role."""
    return {
        "apiVersion": "azure.m.upbound.io/v1beta1", "kind": "ResourceGroup",
        "metadata": {"annotations": {
            "crossplane.io/composition-resource-name": "heartbeat-self"}},
        "spec": {
            "forProvider": {"tags": {"resilient-role": role}},
            "providerConfigRef": {"kind": "ProviderConfig"},
        },
    }


def assert_role_gcp(role):
    """Assert the GCP control plane's own heartbeat GCS Bucket role (labels)."""
    return {
        "apiVersion": "storage.gcp.m.upbound.io/v1beta1", "kind": "Bucket",
        "metadata": {"annotations": {
            "crossplane.io/composition-resource-name": "heartbeat-self"}},
        "spec": {
            "forProvider": {"labels": {"resilient-role": role}},
            "providerConfigRef": {"kind": "ProviderConfig"},
        },
    }


def gslb_resource(service_health, *, hostname=None, healthy_ips=None,
                  exposed_ips=None):
    """A k8gb Gslb status. Pass hostname+healthy_ips+exposed_ips to make this
    cluster GSLB-*active* (its exposed ingress IPs appear in the healthy DNS
    records); omit them to model a healthy-but-not-serving (passive) geo."""
    status = {"serviceHealth": service_health}
    if hostname and healthy_ips is not None:
        status["healthyRecords"] = {hostname: healthy_ips}
    if exposed_ips is not None:
        status["loadBalancer"] = {"exposedIps": exposed_ips}
    return {
        "apiVersion": "k8gb.absa.oss/v1beta1", "kind": "Gslb",
        "metadata": {"name": "app", "namespace": "default"},
        "status": status,
    }


def observed_gslb(service_health, *, hostname="app.failover.example.test",
                  healthy_ips=None, exposed_ips=None):
    """The composition's OWN Gslb as an observed composed resource (keyed by
    composition-resource-name gslb-app), so tests exercise reading serviceHealth
    back from observed composed resources (not just the extra-resources fetch)."""
    r = gslb_resource(service_health, hostname=hostname, healthy_ips=healthy_ips,
                      exposed_ips=exposed_ips)
    r["metadata"]["name"] = "gslb-app"
    r["metadata"]["annotations"] = {
        "crossplane.io/composition-resource-name": "gslb-app"}
    return r


def k8gb_operator_ready():
    """An observed provider-helm Release for the k8gb operator reporting Ready,
    used to prove the composition creates the Gslb only once k8gb is installed."""
    return {
        "apiVersion": "helm.m.crossplane.io/v1beta1", "kind": "Release",
        "metadata": {"name": "k8gb-operator", "namespace": "default",
                     "annotations": {
                         "crossplane.io/composition-resource-name": "k8gb-operator"}},
        "status": {"conditions": [{"type": "Ready", "status": "True"}]},
    }


# Context key the composition reads fetched Gslb resources from.
EXTRA_RES_KEY = "apiextensions.crossplane.io/extra-resources"


def gslb_context(service_health, **kw):
    """Wrap a Gslb into the context shape function-extra-resources produces."""
    return {EXTRA_RES_KEY: {"gslbs": [gslb_resource(service_health, **kw)]}}


def test(name, the_xr, asserts, *, observed=None, extra=None, context=None):
    spec = ct.Spec(
        compositionPath=COMPOSITION, xrdPath=XRD, timeoutSeconds=60,
        validate=True, xr=the_xr, assertResources=asserts,
    )
    if observed:
        spec.observedResources = observed
    if extra:
        spec.extraResources = extra
    if context:
        spec.context = context
    return ct.CompositionTest(metadata=k8s.ObjectMeta(name=name), spec=spec)


def member(cp_id, provider, priority, *, geo="us", region="us-west-2",
           provider_config=None):
    """An entry of ``spec.members``."""
    entry = {"id": cp_id, "provider": provider, "region": region,
             "geoTag": geo, "priority": priority}
    if provider_config:
        entry["providerConfigName"] = provider_config
    return entry


def composite(me, members, *, provider_config=None, gslb=None, **spec):
    """The composite resource of the member ``me``, without the fields a case
    doesn't give. k8gb isn't installed unless a case says so. A field of
    ``gslb`` that is None is left out."""
    identity = {k: v for k, v in me.items() if k != "providerConfigName"}
    full_gslb = {"hostname": "app.cloud.example.com", "strategy": "failover",
                 **(gslb or {})}
    full = {
        "identity": identity, "members": members,
        "gslb": {k: v for k, v in full_gslb.items() if v is not None},
        "k8gb": {"install": "never"},
        **spec,
    }
    if provider_config:
        full["providerConfigName"] = provider_config
    return {"apiVersion": "resilient.platform.upbound.io/v1alpha1",
            "kind": "ResilientControlPlane",
            "metadata": {"name": f"set-{me['id']}", "namespace": NAMESPACE},
            "spec": {k: v for k, v in full.items() if v is not None}}


def _observed(api_version, kind, name, status):
    return {"apiVersion": api_version, "kind": kind,
            "metadata": {"name": name, "namespace": NAMESPACE,
                         "annotations": {
                             "crossplane.io/composition-resource-name": name}},
            "status": status}


def observed_heartbeat(owner, epoch, role, *, own=False,
                       liveness_key=LIVENESS_KEY):
    """The heartbeat of ``owner`` as its provider last read it: the member's own
    one (``own``) or a peer's."""
    api_version, kind, field = HEARTBEATS[owner["provider"]]
    name = "heartbeat-self" if own else f"heartbeat-peer-{owner['id']}"
    return _observed(api_version, kind, name, {"atProvider": {field: {
        liveness_key: str(epoch),
        "resilient-role": role,
        "resilient-cp-id": owner["id"]}}})


def observed_release(name, *, ready):
    return _observed("helm.m.crossplane.io/v1beta1", "Release", name, {
        "conditions": [{"type": "Ready", "status": "True" if ready else "False",
                        "reason": "Available" if ready else "Unavailable",
                        "lastTransitionTime": "2026-01-01T00:00:00Z"}]})


def observed_own_gslb(health, *, serving=True,
                      hostname="app.cloud.example.com"):
    """The Gslb that the composition made itself, with k8gb's verdict."""
    return _observed("k8gb.absa.oss/v1beta1", "Gslb", "gslb-app",
                     gslb_status(health, serving=serving, hostname=hostname))


def gslb_status(health, *, serving=True, hostname="app.cloud.example.com"):
    """k8gb's verdict on this member's geo: the health of its hostnames, and
    whether the DNS answers for ``hostname`` lead here."""
    return {"serviceHealth": health,
            "healthyRecords": {hostname: ["192.0.2.1"] if serving
                               else ["198.51.100.1"]},
            "loadBalancer": {"exposedIps": ["192.0.2.1"]}}


def fetched_gslbs(*statuses):
    """The context with the Gslbs that the pipeline's first step fetched."""
    return {EXTRA_RES_KEY: {"gslbs": [
        {"apiVersion": "k8gb.absa.oss/v1beta1", "kind": "Gslb",
         "metadata": {"name": f"gslb-{i}", "namespace": NAMESPACE},
         "status": s} for i, s in enumerate(statuses)]}}


SERVING = gslb_status({"app.cloud.example.com": "Healthy"})


def case(name, the_xr, asserts, *, prior=None, observed=None, context=None):
    """A CompositionTest whose member had the status ``prior`` before.

    A status in ``xr`` would be merged into the rendered composite resource and
    hide a field that the function no longer writes. So the function gets it from
    a copy of the composite resource in ``extraResources``, which replaces ``xr``
    as its input. The copy has to list the observed resources in its
    ``resourceRefs``, or they aren't observed."""
    extra = None
    if prior is not None:
        before = copy.deepcopy(the_xr)
        before["status"] = prior
        before["spec"]["crossplane"] = {"resourceRefs": [
            {"apiVersion": o["apiVersion"], "kind": o["kind"],
             "name": o["metadata"]["name"]} for o in observed or []]}
        extra = [before]
    return test(name, the_xr, asserts, observed=observed, extra=extra,
                context=context)
