"""Who leads, and the whole status that says so. ``status.role`` and
``status.managementPolicy`` are what other compositions follow, ``status.reason``
is what users read."""

from .expect import (
    LEADS, NEW_EPOCH_STRING, NEW_TIME, matching, own_heartbeat, peer,
    peer_heartbeat, rendered, status,
)
from .fixtures import (
    ALWAYS_FRESH, FAR_FUTURE, LONG_AGO, SERVING, case, composite,
    fetched_gslbs, gslb_status, member, observed_heartbeat, observed_own_gslb,
)

FIRST = member("cp-a", "aws", 1, region="us-east-1")
SECOND = member("cp-b", "azure", 2, region="eastus", geo="eu")
THIRD = member("cp-c", "gcp", 3, region="us-east4", geo="ap")
FOURTH = member("cp-d", "aws", 4, region="ap-south-1", geo="in")
FIFTH = member("cp-e", "aws", 5, region="sa-east-1", geo="sa")

HANDOFF = "2020-02-03T04:05:06Z"
UNREADABLE = ("higher-priority peer(s) unreadable, holding standby (fail-safe): "
              "['cp-a']")
STARTS_HYSTERESIS = "promotion candidate; starting hysteresis"


def _election(name, me, members, role, reason, *, peers=(), prior=None,
              observed=None, context=None, gslb=None, heartbeat=None,
              failback=None, **expected):
    the_xr = composite(me, members, gslb={"manage": False, **(gslb or {})},
                       heartbeat=heartbeat, failback=failback)
    return case(name, the_xr, [
        *rendered(the_xr, status=status(role, reason, peers=peers, **expected)),
        own_heartbeat(me, role)],
        prior=prior, observed=observed, context=context)


_direct = [FIRST, SECOND, THIRD, FOURTH]
_direct_xr = composite(FOURTH, _direct, heartbeat={
    "read": "directApi", "readTimeoutSeconds": 1})

tests = [
    # --- The role changes, or it doesn't -------------------------------------

    # The first reconcile: there was no role before, so nothing was handed over.
    _election("first-reconcile-leader", FIRST, [FIRST], "leader", LEADS),

    _election("leader-stays-leader", FIRST, [FIRST], "leader", LEADS,
              prior={"role": "leader", "lastHandoffTime": HANDOFF},
              handoff=HANDOFF),

    _election("standby-stays-standby", SECOND, [FIRST, SECOND], "standby",
              "higher-priority leader(s) still active: ['cp-a']",
              heartbeat=ALWAYS_FRESH,
              prior={"role": "standby", "lastHandoffTime": HANDOFF},
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              peers=[peer(FIRST, "alive")], handoff=HANDOFF),

    # A leader whose geo k8gb calls unhealthy steps down.
    _election("unhealthy-leader-steps-down", FIRST, [FIRST, SECOND], "standby",
              "GSLB not eligible (healthy=False, active=True)",
              prior={"role": "leader", "lastHandoffTime": HANDOFF},
              context=fetched_gslbs(gslb_status({
                  "app.cloud.example.com": "Healthy",
                  "api.cloud.example.com": "Unhealthy"})),
              healthy=False, handoff=NEW_TIME,
              peers=[peer(SECOND, "unreadable", gslb_healthy=False)]),

    # The higher-priority peer is dead and the hysteresis is over.
    _election("standby-takes-over", SECOND, [FIRST, SECOND], "leader", LEADS,
              prior={"role": "standby", "promotionCandidateSince": "1",
                     "lastHandoffTime": HANDOFF},
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              peers=[peer(FIRST, "dead")], handoff=NEW_TIME),

    # It keeps the leadership while the peer is dead. Its own last heartbeat is
    # recent, so it has led without a break and needs no second hysteresis.
    _election("interim-leader-stays-leader", SECOND, [FIRST, SECOND], "leader",
              LEADS,
              prior={"role": "leader", "selfHeartbeatEpoch": FAR_FUTURE,
                     "promotionCandidateSince": "", "lastHandoffTime": HANDOFF},
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              peers=[peer(FIRST, "dead")], handoff=HANDOFF),

    # With an old heartbeat it was gone for a while. Another member may have
    # taken over in the meantime, so it goes through the hysteresis again.
    _election("returning-interim-leader-starts-hysteresis", SECOND,
              [FIRST, SECOND], "standby", STARTS_HYSTERESIS,
              prior={"role": "leader", "selfHeartbeatEpoch": LONG_AGO,
                     "promotionCandidateSince": "", "lastHandoffTime": HANDOFF},
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              candidate_since=NEW_EPOCH_STRING, peers=[peer(FIRST, "dead")],
              handoff=NEW_TIME),

    # --- k8gb's verdict on this geo ------------------------------------------

    _election("own-gslb-unhealthy", FIRST, [FIRST], "standby",
              "GSLB not eligible (healthy=False, active=False)",
              observed=[observed_own_gslb(
                  {"app.cloud.example.com": "Unhealthy"}, serving=False)],
              healthy=False, active=False),

    # k8gb hasn't checked anything yet: that isn't healthy.
    _election("gslb-without-a-verdict", FIRST, [FIRST], "standby",
              "GSLB not eligible (healthy=False, active=True)",
              context=fetched_gslbs(gslb_status({})), healthy=False),

    # Of several Gslbs the one that has the hostname counts.
    _election("gslb-of-the-hostname-counts", FIRST, [FIRST], "leader", LEADS,
              context=fetched_gslbs(
                  gslb_status({"other.example.com": "Unhealthy"}, serving=False,
                              hostname="other.example.com"),
                  SERVING)),

    # --- A higher-priority peer that can't be read ---------------------------

    # Not to see it isn't to know that it is dead.
    _election("unreadable-higher-peer-holds", SECOND, [FIRST, SECOND],
              "standby", UNREADABLE, peers=[peer(FIRST, "unreadable")]),

    # With failover k8gb sends the traffic to one geo only. If that is this one,
    # the peer doesn't serve, and it no longer holds this member.
    _election("unreadable-higher-peer-yields-to-the-active-geo", SECOND,
              [FIRST, SECOND], "leader", LEADS,
              prior={"role": "standby", "promotionCandidateSince": "1"},
              context=fetched_gslbs(SERVING), handoff=NEW_TIME,
              peers=[peer(FIRST, "unreadable")]),

    # With the other strategies every healthy geo is active: that says nothing
    # about the peer.
    _election("unreadable-higher-peer-holds-with-round-robin", SECOND,
              [FIRST, SECOND], "standby", UNREADABLE,
              gslb={"strategy": "roundRobin"},
              prior={"role": "standby", "promotionCandidateSince": "1"},
              context=fetched_gslbs(SERVING), peers=[peer(FIRST, "unreadable")]),
    _election("unreadable-higher-peer-holds-with-geoip", SECOND,
              [FIRST, SECOND], "standby", UNREADABLE,
              gslb={"strategy": "geoip"},
              prior={"role": "standby", "promotionCandidateSince": "1"},
              context=fetched_gslbs(SERVING), peers=[peer(FIRST, "unreadable")]),

    # Where k8gb sends the traffic elsewhere, both reasons are given.
    _election("unreadable-higher-peer-holds-the-passive-geo", SECOND,
              [FIRST, SECOND], "standby",
              "GSLB not eligible (healthy=True, active=False); " + UNREADABLE,
              context=fetched_gslbs(gslb_status(
                  {"app.cloud.example.com": "Healthy"}, serving=False)),
              active=False, peers=[peer(FIRST, "unreadable")]),

    # --- The hysteresis before a takeover ------------------------------------

    _election("hysteresis-starts", SECOND, [FIRST, SECOND], "standby",
              STARTS_HYSTERESIS,
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              candidate_since=NEW_EPOCH_STRING, peers=[peer(FIRST, "dead")]),

    # It lasts hysteresisPeriods x writeThrottleSeconds, and keeps its start.
    _election("hysteresis-goes-on", SECOND, [FIRST, SECOND], "standby",
              matching("^hysteresis [0-9]+s/1000000000s$"),
              heartbeat={"writeThrottleSeconds": 500000000},
              failback={"hysteresisPeriods": 2},
              prior={"role": "standby", "promotionCandidateSince": str(LONG_AGO)},
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              candidate_since=str(LONG_AGO), peers=[peer(FIRST, "dead")]),

    # Without the two fields it is 3 x 60 seconds.
    _election("hysteresis-goes-on-with-the-default-times", SECOND,
              [FIRST, SECOND], "standby", matching("^hysteresis -[0-9]+s/180s$"),
              prior={"role": "standby",
                     "promotionCandidateSince": str(FAR_FUTURE)},
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader")],
              candidate_since=str(FAR_FUTURE), peers=[peer(FIRST, "dead")]),

    # The peer is back: the hysteresis is over, and the next one starts anew.
    _election("hysteresis-ends-when-the-peer-is-back", SECOND, [FIRST, SECOND],
              "standby", "higher-priority peer(s) alive: ['cp-a']",
              prior={"role": "standby", "promotionCandidateSince": str(LONG_AGO)},
              observed=[observed_heartbeat(FIRST, FAR_FUTURE, "standby")],
              peers=[peer(FIRST, "alive-from-the-future")]),

    # --- Several peers -------------------------------------------------------

    # A higher-priority member that comes back waits for the interim leaders.
    _election("returning-member-waits-for-lower-leaders", FIRST,
              [THIRD, FIRST, SECOND], "standby",
              "waiting for lower-priority leader(s) ['cp-c', 'cp-b'] to release "
              "(two-phase handoff)",
              heartbeat=ALWAYS_FRESH, prior={"role": "standby"},
              observed=[observed_heartbeat(SECOND, LONG_AGO, "leader"),
                        observed_heartbeat(THIRD, LONG_AGO, "leader")],
              peers=[peer(THIRD, "alive"), peer(SECOND, "alive")]),

    # It doesn't wait for a dead leader, a standby or one that can't be read.
    _election("returning-member-waits-for-nobody-else", FIRST,
              [FIRST, SECOND, THIRD, FOURTH], "leader", LEADS,
              prior={"role": "standby"},
              observed=[observed_heartbeat(SECOND, LONG_AGO, "leader"),
                        observed_heartbeat(THIRD, FAR_FUTURE, "standby")],
              handoff=NEW_TIME,
              peers=[peer(SECOND, "dead"),
                     peer(THIRD, "alive-from-the-future"),
                     peer(FOURTH, "unreadable")]),

    # Every peer that holds this member is named, in the order of the members.
    _election("two-higher-leaders-in-one-reason", THIRD, [SECOND, FIRST, THIRD],
              "standby",
              "higher-priority leader(s) still active: ['cp-b', 'cp-a']",
              heartbeat=ALWAYS_FRESH,
              observed=[observed_heartbeat(FIRST, LONG_AGO, "leader"),
                        observed_heartbeat(SECOND, LONG_AGO, "leader")],
              peers=[peer(SECOND, "alive"), peer(FIRST, "alive")]),
    _election("every-kind-of-block-in-one-reason", FIFTH,
              [FIRST, SECOND, THIRD, FOURTH, FIFTH], "standby",
              "higher-priority leader(s) still active: ['cp-c']; "
              "higher-priority peer(s) alive: ['cp-b', 'cp-d']; " + UNREADABLE,
              heartbeat=ALWAYS_FRESH,
              observed=[observed_heartbeat(SECOND, LONG_AGO, "standby"),
                        observed_heartbeat(THIRD, LONG_AGO, "leader"),
                        observed_heartbeat(FOURTH, LONG_AGO, "standby")],
              peers=[peer(FIRST, "unreadable"), peer(SECOND, "alive"),
                     peer(THIRD, "alive"), peer(FOURTH, "alive")]),

    # --- directApi -----------------------------------------------------------

    # Without credentials no peer can be read, in no cloud. The observed
    # heartbeats, all of them dead, aren't used in their place: they would make
    # this member a candidate. They are composed all the same.
    case("direct-read-without-credentials", _direct_xr, rendered(
        _direct_xr,
        status=status(
            "standby",
            "higher-priority peer(s) unreadable, holding standby (fail-safe): "
            "['cp-a', 'cp-b', 'cp-c']",
            peers=[peer(m, "unreadable") for m in (FIRST, SECOND, THIRD)]),
        composed=[own_heartbeat(FOURTH, "standby"), peer_heartbeat(FIRST),
                  peer_heartbeat(SECOND), peer_heartbeat(THIRD)]),
        observed=[observed_heartbeat(m, LONG_AGO, "leader")
                  for m in (FIRST, SECOND, THIRD)]),
]
