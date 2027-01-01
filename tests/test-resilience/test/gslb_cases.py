"""The Gslb that the composition makes itself, and the demo app behind it."""

from .expect import (
    LEADS, NEW_TIME, demo_app, gslb, own_heartbeat, peer, peer_heartbeat,
    rendered, status,
)
from .fixtures import (
    case, composite, member, observed_own_gslb, observed_release,
)

ME = member("cp-b", "aws", 2, geo="us", region="us-east-1")
HIGHEST = member("cp-a", "azure", 1, geo="eu", region="westeurope")
LOWEST = member("cp-c", "gcp", 3, geo="ap", region="asia-east1")
READY = observed_release("k8gb-operator", ready=True)


def _gslb(name, spec, objects, *, members=(ME,), operator=READY):
    """The member's heartbeats and ``objects``, and nothing else. It is a leader
    alone and a standby behind a higher-priority peer: the Gslb is made in both
    cases. k8gb is there, and this composite resource doesn't install it."""
    the_xr = composite(ME, list(members), gslb=spec)
    role = "standby" if HIGHEST in members else "leader"
    return case(name, the_xr, rendered(the_xr, composed=[
        own_heartbeat(ME, role),
        *[peer_heartbeat(m) for m in members if m is not ME], *objects]),
        observed=[operator])


def _failover(name, strategy):
    """Both effects of failover: the Gslb has a primary geo, and the member whose
    geo is the active one leads although a higher-priority peer can't be read.
    The composite resource has the strategy, whether it was given or not."""
    the_xr = composite(ME, [HIGHEST, ME], gslb={"strategy": strategy})
    the_composite, *composed = rendered(
        the_xr,
        status=status("leader", LEADS, handoff=NEW_TIME,
                      peers=[peer(HIGHEST, "unreadable")]),
        composed=[own_heartbeat(ME, "leader"), peer_heartbeat(HIGHEST),
                  gslb({"type": "failover", "primaryGeoTag": "eu"})])
    the_composite["spec"]["gslb"] = {"strategy": "failover"}
    return case(name, the_xr, [the_composite, *composed],
                prior={"role": "standby", "promotionCandidateSince": "1"},
                observed=[READY, observed_own_gslb(
                    {"app.cloud.example.com": "Healthy"})])


tests = [
    # With failover the member with the lowest priority number is the primary
    # geo, wherever it is in the list: DNS and the election prefer the same one.
    _gslb("gslb-failover",
          {"hostname": "shop.example.org", "ingressClassName": "traefik",
           "backendServiceName": "shop"},
          [gslb({"type": "failover", "primaryGeoTag": "eu"},
                hostname="shop.example.org", ingress_class="traefik",
                service="shop")],
          members=[LOWEST, ME, HIGHEST]),

    # A composite resource without a strategy is one with failover.
    _failover("gslb-strategy-failover", "failover"),
    _failover("gslb-strategy-left-out", None),

    # The other strategies have no primary geo.
    _gslb("gslb-round-robin", {"strategy": "roundRobin"},
          [gslb({"type": "roundRobin"})]),
    _gslb("gslb-geoip", {"strategy": "geoip"}, [gslb({"type": "geoip"})]),

    # The demo app takes the place of the Service of one's own.
    _gslb("gslb-demo-app", {"demoApp": True, "backendServiceName": "shop"},
          [gslb({"type": "failover", "primaryGeoTag": "us"},
                service="gslb-demo-svc"), *demo_app()]),

    # The demo app belongs to the Gslb: without one there is none.
    _gslb("gslb-not-managed", {"manage": False, "demoApp": True}, []),

    # Until the operator is ready the CRD of the Gslb may be missing.
    _gslb("gslb-waits-for-the-operator", {"demoApp": True}, [],
          operator=observed_release("k8gb-operator", ready=False)),
]
