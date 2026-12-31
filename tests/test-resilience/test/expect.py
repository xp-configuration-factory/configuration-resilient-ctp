"""Expectations that pin an object whole.

An assertion passes over the keys it doesn't name, so a map with one key too many
would stay green. ``whole`` adds the exact list of keys to every map.
"""

from .fixtures import HEARTBEATS, LIVENESS_KEY, NAMESPACE

# Where a case can't know a value, because it depends on the clock, the
# expectation has one of these in its place: a function that takes the key and
# returns the assertion on its value.


def _expression(template):
    return lambda key: (template.replace("KEY", f'"{key}"'), True)


# Epoch seconds from the clock of the run, as a number or as a string of digits.
# The bounds tell them from every time that a case puts in.
NEW_EPOCH = _expression(
    "type(KEY) == 'number' && KEY > `1790000000` && KEY < `9999999999`")
NEW_EPOCH_STRING = _expression(
    "type(KEY) == 'string' && regex_match('^[0-9]{10}$', KEY)"
    " && to_number(KEY) > `1790000000` && to_number(KEY) < `9999999999`")
# A date and time from the clock of the run: not in a year that a case puts in.
NEW_TIME = _expression(
    "regex_match('^20[2-9][0-9]-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$', KEY)"
    " && !starts_with(KEY, '2020-')")
# The age of a heartbeat from LONG_AGO, and of one from FAR_FUTURE.
AGE_OLD = _expression("KEY > `90000000`")
AGE_FUTURE = _expression("KEY < `-1000000`")


def matching(pattern):
    """A text with a part that depends on the clock."""
    return _expression(f"regex_match('{pattern}', KEY)")


def whole(value, *, ignore=()):
    if isinstance(value, list):
        return [whole(v) for v in value]
    if not isinstance(value, dict):
        return value
    listed = "keys(@)"
    for key in ignore:
        listed = f"{listed}[?@ != '{key}']"
    result = {f"(sort({listed}))": sorted(value)}
    for key, v in value.items():
        if callable(v):
            key, v = v(key)
            result[f"({key})"] = v
        else:
            result[key] = whole(v)
    return result


def _object(api_version, kind, name, spec, annotations=None):
    return {"apiVersion": api_version, "kind": kind,
            "metadata": {"name": name, "namespace": NAMESPACE, "annotations": {
                "crossplane.io/composition-resource-name": name,
                **(annotations or {})}},
            "spec": whole(spec)}


def _heartbeat(name, owner, provider_config, policies, tags):
    api_version, kind, field = HEARTBEATS[owner["provider"]]
    for_provider = {
        "aws": {"region": owner["region"], "type": "String",
                "insecureValue": "resilient-ctp-heartbeat"},
        "azure": {"location": owner["region"]},
        "gcp": {"location": owner["region"], "uniformBucketLevelAccess": True,
                "forceDestroy": False},
    }[owner["provider"]]
    return _object(
        api_version, kind, name,
        {"managementPolicies": policies,
         "forProvider": {**for_provider, field: tags},
         "providerConfigRef": {"name": provider_config,
                               "kind": "ProviderConfig"}},
        {"crossplane.io/external-name": f"recon-heartbeat-{owner['id']}"})


def own_heartbeat(me, role, *, provider_config="default",
                  epoch=NEW_EPOCH_STRING, liveness_key=LIVENESS_KEY):
    return _heartbeat("heartbeat-self", me, provider_config, ["*"], {
        liveness_key: epoch, "resilient-role": role,
        "resilient-cp-id": me["id"]})


def peer_heartbeat(peer, *, provider_config="default"):
    return _heartbeat(f"heartbeat-peer-{peer['id']}", peer, provider_config,
                      ["Observe"], {})


def release(name, chart, values, *, provider_config="default"):
    return _object(
        "helm.m.crossplane.io/v1beta1", "Release", name,
        {"forProvider": {"chart": chart, "namespace": "k8gb", "values": values,
                         "wait": False},
         "providerConfigRef": {"name": provider_config,
                               "kind": "ProviderConfig"}})


def gslb(strategy, *, hostname="app.cloud.example.com", ingress_class="nginx",
         service="app"):
    return _object("k8gb.absa.oss/v1beta1", "Gslb", "gslb-app", {
        "ingress": {
            "ingressClassName": ingress_class,
            "rules": [{"host": hostname, "http": {"paths": [{
                "path": "/", "pathType": "Prefix",
                "backend": {"service": {"name": service,
                                        "port": {"number": 80}}}}]}}]},
        "strategy": strategy})


def demo_app():
    labels = {"app": "gslb-demo"}
    return [
        _object("apps/v1", "Deployment", "gslb-demo-app", {
            "replicas": 1,
            "selector": {"matchLabels": labels},
            "template": {
                "metadata": {"labels": labels},
                "spec": {"containers": [{
                    "name": "nginx", "image": "nginx:stable",
                    "ports": [{"containerPort": 80}]}]}}}),
        _object("v1", "Service", "gslb-demo-svc", {
            "selector": labels, "ports": [{"port": 80, "targetPort": 80}]}),
    ]


def peer(owner, state, *, gslb_healthy=True):
    """An entry of ``status.peers``. ``unreadable`` isn't ``dead``: only a
    heartbeat that was read says that its member is down."""
    return {"id": owner["id"], "gslbHealthy": gslb_healthy, **{
        "alive": {"ageSeconds": AGE_OLD, "fresh": True,
                  "definitivelyDown": False},
        "alive-from-the-future": {"ageSeconds": AGE_FUTURE, "fresh": True,
                                  "definitivelyDown": False},
        "dead": {"ageSeconds": AGE_OLD, "fresh": False,
                 "definitivelyDown": True},
        "unreadable": {"ageSeconds": -1, "fresh": False,
                       "definitivelyDown": False},
    }[state]}


LEADS = "GSLB healthy+active and no higher-priority peer blocking"


def status(role, reason, *, peers=(), healthy=True, active=True, epoch=NEW_EPOCH,
           candidate_since="", handoff=None):
    """The whole status, apart from the conditions, which Crossplane writes."""
    result = {
        "role": role,
        "managementPolicy": {"leader": ["*"], "standby": ["Observe"]}[role],
        "reason": reason,
        "selfHeartbeatEpoch": epoch,
        "promotionCandidateSince": candidate_since,
        "gslb": {"healthy": healthy, "isActiveForGeo": active},
        "peers": list(peers),
    }
    if handoff:
        result["lastHandoffTime"] = handoff
    return whole(result, ignore=["conditions"])


def rendered(the_xr, *, status=None, composed=None):
    """The rendered composite resource, and the objects ``composed`` with
    nothing beside them: ``resourceRefs`` has every composed object, sorted by
    the renderer, and a list is compared whole."""
    expected = {key: the_xr[key] for key in ("apiVersion", "kind", "metadata")}
    if status:
        expected["status"] = status
    if composed is not None:
        refs = [{"apiVersion": o["apiVersion"], "kind": o["kind"],
                 "name": o["metadata"]["name"]} for o in composed]
        refs.sort(key=lambda r: r["apiVersion"] + r["kind"] + r["name"])
        expected["spec"] = {"crossplane": {"resourceRefs": refs}}
    return [expected, *(composed or [])]
