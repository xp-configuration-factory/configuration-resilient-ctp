"""The heartbeats: the member's own one, which it writes, and one per peer, which
it only observes. Peers find each other by these names, tags and values alone."""

from .expect import (
    LEADS, own_heartbeat, peer, peer_heartbeat, rendered, status,
)
from .fixtures import (
    ALWAYS_FRESH, FAR_FUTURE, LONG_AGO, case, composite, member,
    observed_heartbeat,
)


def _set_of_three_clouds(name, me, peers):
    """The heartbeats of ``me`` and its peers, whole. The peer with a
    ``providerConfigName`` is read with that one, everything else with the
    set's, the member's own heartbeat included."""
    the_xr = composite(me, [me, *peers], provider_config="heartbeats")
    return case(name, the_xr, rendered(
        the_xr,
        status=status("leader", LEADS,
                      peers=[peer(p, "unreadable") for p in peers]),
        composed=[
            own_heartbeat(me, "leader", provider_config="heartbeats"),
            *[peer_heartbeat(p, provider_config=p.get("providerConfigName",
                                                      "heartbeats"))
              for p in peers]]))


def _throttle(name, me, observed_epoch, observed_role, *, epoch=None,
              heartbeat=None):
    """A leader that finds its own heartbeat. ``epoch``: the time it keeps; a new
    one if it isn't given."""
    the_xr = composite(me, [me], heartbeat=heartbeat)
    kept = {} if epoch is None else {"epoch": epoch}
    kept_tag = {} if epoch is None else {"epoch": str(epoch)}
    return case(name, the_xr, rendered(
        the_xr, status=status("leader", LEADS, **kept),
        composed=[own_heartbeat(me, "leader", **kept_tag)]),
        observed=[observed_heartbeat(me, observed_epoch, observed_role,
                                     own=True)])


AWS = member("aws-1", "aws", 1, region="eu-north-1")
AZURE = member("az-1", "azure", 1, region="westeurope")
GCP = member("gcp-1", "gcp", 1, region="europe-west4")

_custom_key = "beat-epoch"
_me = member("aws-3", "aws", 3)
_with_key = member("az-1", "azure", 1, region="eastus")
_with_default_key = member("gcp-2", "gcp", 2, region="us-east4")
_custom_xr = composite(_me, [_with_key, _with_default_key, _me],
                       heartbeat={**ALWAYS_FRESH, "livenessKey": _custom_key})

tests = [
    # Every cloud as the member itself, and as a peer with a providerConfigName
    # of its own and without one. The member's own entry in the list has one as
    # well: that is for its peers, and it doesn't use it.
    _set_of_three_clouds(
        "heartbeats-of-an-aws-member",
        {**AWS, "providerConfigName": "for-the-peers"},
        [member("aws-2", "aws", 2, region="ap-south-1"),
         member("az-3", "azure", 3, region="eastus", provider_config="azure-3"),
         member("gcp-4", "gcp", 4, region="us-east4")]),
    _set_of_three_clouds(
        "heartbeats-of-an-azure-member", AZURE,
        [member("az-2", "azure", 2, region="northeurope"),
         member("gcp-3", "gcp", 3, region="us-east4", provider_config="gcp-3"),
         member("aws-4", "aws", 4, region="ap-south-1")]),
    _set_of_three_clouds(
        "heartbeats-of-a-gcp-member", GCP,
        [member("gcp-2", "gcp", 2, region="asia-east1"),
         member("aws-3", "aws", 3, region="ap-south-1", provider_config="aws-3"),
         member("az-4", "azure", 4, region="northeurope")]),

    # A livenessKey of one's own is the key that is written, and the only one
    # that is read: the peer that has just the default key can't be read.
    case("heartbeat-with-a-custom-liveness-key", _custom_xr, rendered(
        _custom_xr,
        status=status(
            "standby",
            "higher-priority leader(s) still active: ['az-1']; higher-priority "
            "peer(s) unreadable, holding standby (fail-safe): ['gcp-2']",
            epoch=FAR_FUTURE,
            peers=[peer(_with_key, "alive"),
                   peer(_with_default_key, "unreadable")]),
        composed=[
            own_heartbeat(_me, "standby", epoch=str(FAR_FUTURE),
                          liveness_key=_custom_key),
            peer_heartbeat(_with_key), peer_heartbeat(_with_default_key)]),
        observed=[
            observed_heartbeat(_me, FAR_FUTURE, "standby", own=True,
                               liveness_key=_custom_key),
            observed_heartbeat(_with_key, LONG_AGO, "leader",
                               liveness_key=_custom_key),
            observed_heartbeat(_with_default_key, LONG_AGO, "leader")]),
]

# The write throttle: a recent heartbeat with the same role stays as it is, so
# that a reconcile doesn't change the object. Another role is written at once.
for _member in (AWS, AZURE, GCP):
    _cloud = _member["provider"]
    tests += [
        _throttle(f"{_cloud}-heartbeat-recent-is-kept", _member,
                  FAR_FUTURE, "leader", epoch=FAR_FUTURE),
        _throttle(f"{_cloud}-heartbeat-with-another-role-is-written", _member,
                  FAR_FUTURE, "standby"),
        _throttle(f"{_cloud}-heartbeat-old-is-written", _member,
                  LONG_AGO, "leader"),
        _throttle(f"{_cloud}-heartbeat-within-write-throttle-is-kept", _member,
                  LONG_AGO, "leader", epoch=LONG_AGO,
                  heartbeat={"writeThrottleSeconds": 999999999}),
    ]

# What is no time counts as no heartbeat: a new one is written.
for _text in ("inf", "nan"):
    tests.append(_throttle(f"heartbeat-with-{_text}-for-a-time-is-written", AWS,
                           _text, "leader"))
