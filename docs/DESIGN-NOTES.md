# Design Notes

Answers to recurring design questions about how `configuration-resilient-ctp`
and `function-management-policies`
(`xpkg.upbound.io/upbound/function-management-policies`) relate, what they
govern, and where the honest boundaries are. Complements
[`SPEC.md`](./SPEC.md).

## 1. Decision and application are deliberately decoupled

The leadership **decision** and the policy **application** are two separate
components, joined by a thin contract:

- **`configuration-resilient-ctp`** only *decides* a role and publishes it on a
  `ResilientControlPlane` — `status.role` (`leader`/`standby`) and
  `status.managementPolicy` (the coarse `["*"]`/`["Observe"]` signal). It writes
  nothing onto the workload resources.
- **`function-management-policies`** *reads* that signal (via a Crossplane
  required-resources requirement — it declares it needs the local
  `ResilientControlPlane` and Crossplane supplies it) and *applies* policy to
  the composed resources.

The only coupling is: *"some resource carries a leader/standby verdict I can
select."* That is intentionally loose. `function-management-policies` is **not**
wedded to this controller — point its `resilientControlPlane` selector at any
CR that carries an active/passive verdict and it behaves identically.

## 2. What gets governed — the selector and non-managed resources

`function-management-policies` governs a composed resource when **either**:

1. `resourceSelector.matchLabels` is set and the resource matches, **or**
2. (default) the resource already declares `spec.managementPolicies`.

`managementPolicies` is a **Managed Resource** field — only MRs have it. In
Crossplane v2 practice that covers almost everything you compose: cloud MRs, but
also `provider-kubernetes` `Object`s and `provider-helm` `Release`s both carry
`managementPolicies`. So the toggle reaches essentially all provider-driven side
effects.

**Non-managed composed resources** — a nested Composite/XR, or a raw object with
no `managementPolicies` — are **left untouched**. We never fabricate a field a
resource doesn't have. This is the opt-in model working as intended: a
composition author opts a resource into resilience by giving it an intended
`managementPolicies` (or a selector label); everything else is ignored.

**Boundary (stated honestly):** if a composition emits a non-MR resource that
itself causes an external write, the `managementPolicies` toggle cannot
neutralize it on a standby — there is no policy surface to flip. That case needs
**composition-level gating** (don't compose the resource on standbys), which is
outside this function's job. The selector is an escape hatch to *include*
resources explicitly; it is not a way to *invent* passivity for resources that
have no policy field.

## 3. external-name synchronization (the hard part)

This is the crux of any active/passive-over-a-shared-resource design, and it is
important to be precise: **`function-management-policies` does not synchronize
external-names.** It toggles policy, nothing else.

For a standby to `Observe` the *same* external object the leader manages, both
sides must resolve to the **same `crossplane.io/external-name`**. We achieve
that the way k8gb-bluegreen does — **the composition sets a deterministic
external-name from the spec.** In Test 1, `spec.parameters.bucketName` maps to a
fixed external-name, so both control planes point at the one shared S3 bucket.

### Where this is a constraint

The deterministic-external-name requirement works cleanly for resources with an
author-chosen identity (buckets, DBs with chosen IDs, DNS records). It does
**not** cover resources whose external-name is **server-generated /
non-deterministic**: if the leader creates the resource and the provider assigns
a random external-name, a standby cannot know it in order to observe the same
object. This is a real, known blocker of the pattern — not something this
function currently solves.

### A promising fix: ledger-based external-name propagation

The resilience layer already maintains a **cross-control-plane channel** — the
heartbeat ledger (a per-CP cloud-resource tag).
That same channel can carry more than a timestamp:

- the **leader publishes** the external-names it has resolved for the shared
  resources into the ledger;
- **standbys adopt** those external-names before observing.

That turns external-name synchronization into another thing the resilience layer
*distributes*, rather than a constraint the composition author must satisfy by
hand. It is not implemented yet; it is the natural next step and would directly
remove the deterministic-external-name requirement for server-generated IDs.

## 4. Summary of honest boundaries

| Concern | Status |
| --- | --- |
| Decision vs application coupling | Decoupled via a selectable status field; works with any decision engine |
| MR side effects on standbys | Handled — reduced to the passive policy |
| Non-MR side effects on standbys | **Out of scope** for the policy toggle; needs composition-level gating |
| Shared resource with author-set external-name | Handled — deterministic external-name in the composition |
| Shared resource with server-generated external-name | **Open** — needs ledger-based external-name propagation (future) |

## 5. One object per control plane, and where prerequisites are irreducible

The product goal is that an app team applies **one** `ResilientControlPlane`
per control plane and nothing else. Everything *installable* is therefore handled
by the package:

- The providers for the heartbeats and `provider-helm` are package dependencies.
- k8gb is installed by the composition (`k8gb.install: auto`) if there is none
  yet, which the function tells by the CRDs `gslbs.k8gb.absa.oss` and
  `gslbs.k8gb.io`. What it has installed it keeps composing, as provider-helm
  would uninstall it otherwise.
- The composition creates the k8gb `Gslb` (`gslb.manage: true`). It is composed
  **directly** as a Crossplane v2 resource — v2 lets a composition manage any
  Kubernetes resource, so no provider-kubernetes `Object` wrapper is needed.
  Creation waits until the k8gb operator's Release is `Ready`, so a `Gslb` is
  never applied before its CRD exists. On a k8gb of someone else the package
  creates none: there you create the `Gslb`, and the function reads it
  (`gslb.manage: false`).

Two classes of prerequisite are genuinely irreducible and cannot live inside that
one object:

1. **External state** — cloud credentials and, with k8gb, a DNS zone that can
   delegate to it. These live outside any cluster.
2. **A one-time RBAC bootstrap**, with k8gb — provider-helm needs broad rights to
   install k8gb's cluster-scoped resources, and Crossplane needs rights on
   `k8gb.absa.oss/gslbs`, and on `k8gb.io/gslbs` to read a `Gslb` of your own or
   the one that replaces the package's after a migration. A Kubernetes package
   **cannot grant itself** these (the API server's privilege-escalation guard
   forbids it). So this bootstrap is applied once per control plane by whoever
   sets up the control planes, shipped as `examples/providerconfig-helm.yaml` and
   `examples/rbac-k8gb.yaml`. The intent is to fold it into the control-plane
   provisioning layer so operators never run it by hand either.

The `Gslb` is a non-managed resource, so — like other non-MR side effects
(§2) — it sits **outside** the managementPolicies toggle. That is correct: the
`Gslb` is the health *signal* that drives leadership, not a protected workload
resource. Only the shared managed resources are governed by the leader/standby
policy.

## 6. Single leader — in every topology, with every strategy

**The goal: a resilience set never has more than one management leader.** Across
every topology (2×AWS, AWS+Azure, tri-cloud) and every k8gb strategy (`failover`,
`roundRobin`, `geoip`), at most one control plane manages the shared resources,
with the `managementPolicies` that their compositions give them; all others are
reduced to `["Observe"]`. Two management leaders reconciling the same managed
resources is the split-brain this entire design exists to prevent. So when it has
to choose, the election prefers a time without a leader to one with two: nobody
leads during a failover, and for a few minutes of a failback.

It can't be guaranteed at any instant: the control planes only see each other's
heartbeats, which are always a little old. [`SPEC.md`](./SPEC.md) §6 lists the
cases in which two can lead for a short time.

**"Active-active" is a DATA-PLANE term, not a leadership term.** It is a common
source of confusion, so state it plainly:

- **Data plane (workload traffic).** k8gb `failover` sends app traffic to one geo
  at a time; `roundRobin`/`geoip` send it to *several geos simultaneously*. That
  simultaneous traffic distribution is what "active-active" means.
- **Control-plane management.** Independent of the above. All CPs in the set
  have the same XRs, but only the single leader manages the resources behind
  them; followers hold `["Observe"]`.

So "active-active" = **1 management leader + 1..N followers, all with the same
XRs, and multiple geos serving app traffic**. It does NOT mean multiple
management leaders.

**How the single leader is enforced.** By priorities, heartbeats and waiting
(`functions/resilientcontrolplane/election.go`):

- A peer with a **higher priority** holds a CP at standby while it is alive, and
  also while its heartbeat can't be read: not to see a peer doesn't mean that it
  is dead. Only a heartbeat that is too old does.
- There is **one exception**, for `gslb.strategy: failover` while k8gb sends the
  traffic to this CP's own geo. Then only a peer that is alive as `leader` holds
  it back. One that is alive as `standby` has stepped down because its app is
  unhealthy. One that can't be read may be in a region that is down; with
  `heartbeat.read: directApi` that is how such a region looks. If either of them
  held this CP back, no failover could complete in exactly the cases it is for.
  The `leader` in a heartbeat still does, as it is the tie-breaker when only the
  health checks between the geos are cut off. With three or more members the
  exception holds for several at once, as k8gb then sends the traffic to all other
  healthy geos. So they **take turns**: from the third on, a member lets those
  between the first and itself go first, unless they are dead, and announces its
  takeover before it leads.
- A peer with a **lower priority** holds a CP back only while it is alive as
  `leader`: it has to step down first. One that can't be read doesn't.
- **Waiting** covers the time until the members have seen each other's heartbeats:
  the hysteresis before a takeover, and an announcement before the preferred member
  leads, on its return as in a new set. A member that announces itself says `leader`
  in its heartbeat, while its `status.role` is still `standby`. The others see that
  and don't take over, and an interim leader steps down. [`SPEC.md`](./SPEC.md) §7
  has the rules and the times.

In `roundRobin`/`geoip` GSLB gives no exclusivity (all healthy geos are
"active"), so there the exception doesn't apply, and leadership rests
**entirely** on priority + heartbeat.

The heartbeats are read through the provider or by the function itself. What that
means for the time a failover takes is in [`SPEC.md`](./SPEC.md) §7 and §11.
