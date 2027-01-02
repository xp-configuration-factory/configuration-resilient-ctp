# configuration-resilient-ctp — Technical Specification

How the package works, and where its limits are. What you need to run it is in the
[README](../README.md). What each field of the API does is in its description
([`definition.yaml`](../apis/resilientcontrolplane/definition.yaml), or `kubectl explain
resilientcontrolplane.spec`).

---

## 1. Purpose

`configuration-resilient-ctp` is a Crossplane v2 configuration that is installed on **every control
plane of a set**. All of them hold the same composite resources. The package makes **one** of them
the *leader*, the one that **manages** the shared cloud resources, while the others only observe
them (`managementPolicies: ["Observe"]`). When control planes fail and come back, the leadership
moves without anybody stepping in.

The package doesn't create control planes, and doesn't touch the resources of other compositions. It

1. **writes** this control plane's heartbeat,
2. **reads** the heartbeats of the others, and what the local k8gb says about this geo,
3. **decides** whether this control plane leads, and **publishes** that in its status, and
4. **installs k8gb**, if it is wanted and not there yet (§4.1).

Other compositions follow the decision with `function-management-policies` (§9). On the leader each
resource then has the `managementPolicies` that the author of its composition chose, for example
`["*"]` or `["Create", "Update", "Observe"]`. The package never widens them.

## 2. Background — the pattern being generalized

`configuration-k8gb-bluegreen` runs the same composite resource on every cluster. The standbys only
observe, the active cluster manages, and **all clusters refer to the same cloud resource by a
deterministic `crossplane.io/external-name`**. Which cluster is active follows from the status of
the local k8gb `Gslb`. Nothing is replicated between the clusters: each has its own copy, and only
the policy differs.

This package keeps that model and generalizes it in three ways:

- the workload's composition no longer has to contain the logic that decides;
- the decision rests on **two signals**, k8gb and heartbeats that the control planes write for each
  other, so it also works without k8gb;
- it works across **AWS, Azure and GCP**.

## 3. Scope & non-goals

**In scope:** the heartbeats, the election with failover and failback, the published decision, and
the optional installation of k8gb.

**Not in scope**

- Creating control planes. `configuration-aws-ctp`, `configuration-azure-ctp` and
  `configuration-gcp-ctp` do that.
- Copying composite resources from one control plane to another. Each has to get them in the same
  way, for example by GitOps.
- Replicating the data of a workload.

## 4. Deployment model

Each control plane of the set has

- this package and one `ResilientControlPlane` (§8);
- the packages of the workload, for example `configuration-aws-s3` (§10), and their composite
  resources, the same ones everywhere;
- optionally k8gb. This package can install it (§4.1). A control plane made by one of the three
  `ctp` configurations can already have one (`spec.parameters.k8gb.enabled: "yes"`).

### 4.1 Optional k8gb install (`spec.k8gb.install`)

| Value | Behavior |
|---|---|
| `auto` (default) | Installs k8gb **only if there is none yet**. The function asks Crossplane for the CRDs `gslbs.k8gb.absa.oss` and `gslbs.k8gb.io`, of which every k8gb brings at least one. What the package has installed it keeps, so that provider-helm never uninstalls it. |
| `never` | Installs nothing. Changed to this later, it uninstalls the k8gb that the package has installed, together with the CRD of the `Gslb`s. |
| `always` | Installs k8gb without looking, even beside another one. |

The installation is two Helm releases in the namespace `k8gb`, made by `provider-helm`:
ingress-nginx, and the k8gb operator with CoreDNS and external-dns. ingress-nginx and CoreDNS get a
Service of the type `LoadBalancer` each. k8gb takes the addresses of the cluster from that of
CoreDNS. The other fields of `spec.k8gb` set the values of the chart; the geo tags come from
`spec.identity` and `spec.members`.

**external-dns always runs**, also without a `spec.k8gb.dnsProvider`. It then has the defaults of
its chart, the provider `aws` and the domain `example.com`, and the k8gb chart refuses to install
with another parent zone. So set `dnsProvider` whenever you set `dnsZones`. Only for `aws` can the
package hand over credentials (`extdnsCredentialsSecretName`).

**The `Gslb`** (`spec.gslb`):

| | The package has installed k8gb | The k8gb is someone else's |
|---|---|---|
| `gslb.manage: true` (default) | It creates the `Gslb` once its k8gb is ready. | It creates none. The election goes by priority and heartbeats, and `status.reason` says why. |
| `gslb.manage: false` | It reads the one that you have created for `gslb.hostname` in the namespace of the `ResilientControlPlane`. | The same. |

Your own `Gslb` can be of the API group `k8gb.absa.oss` or `k8gb.io`, which k8gb has had since
v0.19.0. If there is one of each for the hostname, that of `k8gb.absa.oss` counts, unless it has one
of the labels with which k8gb migrates it to `k8gb.io`: k8gb no longer updates its status then.

The `Gslb` that the package creates is of the group `k8gb.absa.oss`. From v0.19.0 on, k8gb posts an
event on it that asks for its migration. The package doesn't need one. If you label it all the same:

- The package's `Gslb` stays. Don't delete it: Crossplane would create it again, and without the
  label k8gb would act on both.
- k8gb creates one of `k8gb.io` with the same name. It decides once k8gb has reported on it; until
  then the last verdict on the old one counts.
- k8gb no longer reads the old one, so changes of `spec.gslb` don't reach it any more. Make them in
  the new `Gslb` and its `Ingress` too. The package doesn't delete these two with the
  `ResilientControlPlane`.

Crossplane needs rights for `Gslb`s that it doesn't have by default, to create them as well as to
read yours: [`examples/rbac-k8gb.yaml`](../examples/rbac-k8gb.yaml). The rights with which
provider-helm installs the charts are in
[`examples/providerconfig-helm.yaml`](../examples/providerconfig-helm.yaml).

## 5. The two signals

| Signal | Source | Answers | Strength / weakness |
|---|---|---|---|
| **k8gb** | the `Gslb` for `spec.gslb.hostname` on this control plane | "Is my geo healthy, and does it get traffic?" | It sees the application, and the k8gb instances of all geos agree over DNS. With `roundRobin` and `geoip` every healthy geo gets traffic, so it can't choose a leader alone. |
| **Heartbeats** | one small cloud resource **per member**, in the member's own cloud | "Which members are alive, and which one leads?" | Each has one writer, so there is no contention. One that can't be read says nothing: its member may be alive. |

Without a `Gslb` the heartbeats and the priorities decide alone.

### 5.1 The heartbeat

| Cloud | Resource | Where the heartbeat is |
|---|---|---|
| AWS | SSM parameter of the tier Standard | tags |
| Azure | resource group | tags |
| GCP | Cloud Storage bucket, empty | labels |

`alibaba` is a value of the API but isn't implemented: with it the function fails, and nothing is
composed.

- **The name is `recon-heartbeat-<id>`**, with the `id` of the member. The others find it by the
  list of the members alone.
- **It has three tags:** the time in seconds since the epoch under `heartbeat.livenessKey`
  (`last-reconciliation-timestamp-utc` by default), the role under `resilient-role`, and the id
  under `resilient-cp-id`. A label in GCP can't have a colon, so the time isn't written as a date.
- **The role is `leader` or `standby`.** A member that is about to lead can say `leader` a few
  minutes before it does (§7). `status.role` says who leads.
- **Not every run writes it.** The time stays until it is older than `writeThrottleSeconds`. A
  change of the role is written at once.
- **A heartbeat without a time that can be read** counts as one that can't be read.

### 5.2 Peer coordinates

Where the heartbeat of a peer is follows from `spec.members`: `id`, `provider` and `region`. Nothing
compares the lists of two control planes, so give all of them the same one.

## 6. Leadership decision

Crossplane runs the function about once a minute, and usually also when one of the composed
resources has changed. It decides anew each time (`decide` in
[`functions/resilientcontrolplane/election.go`](../functions/resilientcontrolplane/election.go)). A
control plane leads if **all three** hold:

1. **Its geo is eligible.** If there is a `Gslb`, k8gb calls every hostname in it healthy here, and
   its DNS answers for `spec.gslb.hostname` include this geo. Without a `Gslb` this always holds.
2. **No other member is in its way**, by what that member's heartbeat says:

   | Heartbeat of the other member | It has a lower priority number, so it comes first | It has a higher number |
   |---|---|---|
   | older than `freshnessTTLSeconds`: it is dead | not in the way | not in the way |
   | alive as `leader` | **in the way, always** | **in the way**, until it has stepped down |
   | alive as `standby` | **in the way**, except under `failover` (below) | not in the way |
   | can't be read | **in the way**, except under `failover` (below) | not in the way |

3. **It has waited long enough** (§7), unless it leads already.

**The exception under `failover`:** there is a `Gslb`, `spec.gslb.strategy` is `failover`, and k8gb
sends the traffic to this member's geo. Then a member that comes first is in the way only while it
is alive as `leader`. k8gb prefers the geo of the first member, so if the traffic comes here, that
one doesn't serve: its application is unhealthy and it has stepped down, or its region is down. With
`heartbeat.read: directApi` a region that is down looks like a heartbeat that can't be read. Without
this exception no other member could take over in these two cases. With `roundRobin` and `geoip`
traffic says nothing about the others, so there is no exception.

With three or more members, k8gb then sends the traffic to **all** other healthy geos, so the
exception holds for several members at once. They take turns (§7).

A higher number that can't be read never holds a member back. Otherwise the preferred leader
couldn't lead when a standby is gone.

`status.reason` says in words which of the three it was, and a change of the role is also an event.

**Where two can lead for a time all the same**

- **A leader that is cut off from the clouds.** Its heartbeat expires and another member takes over,
  but it can't read that, and its status goes on saying `leader`. When the connection is back, both
  lead until they have read each other's heartbeats.
- **A control plane that was away for a few minutes while it waited to lead.** It can lead in its
  first run after that, on what it had read before. Once it was away for longer, it waits anew (§7).
- **A preferred member whose own heartbeat the others can't read, under `failover`.** They can't see
  that it is back (§7) and know it only from k8gb. If one of them takes over in the moment in which
  the first one's geo recovers, both lead until k8gb has noticed that.
- **Times that are too short**, see `freshnessTTLSeconds` and `hysteresisPeriods` in the API.

### 6.1 What the strategy changes

**There is one leader with every strategy.** The strategy says how k8gb spreads the *traffic* of the
application, never how many control planes manage the shared resources. "Active-active" means that
several geos serve traffic. See [`DESIGN-NOTES.md`](./DESIGN-NOTES.md) §6.

- **`failover`:** k8gb sends the traffic to the primary geo while it is healthy. In the `Gslb` that
  the package creates, that is the geo of the member with the lowest priority number, so k8gb and
  the election prefer the same member. In one of your own, choose the same. The exception above
  applies.
- **`roundRobin`, `geoip`:** every healthy geo gets traffic. The first condition is then only a
  check of this geo's own health, and the priorities and the heartbeats alone choose the leader.

## 7. Failover & failback

**Failover.** The leader dies and its heartbeat expires, or its geo is unhealthy and it steps down,
which its heartbeat says at once. The next member becomes a candidate and waits for
`failback.hysteresisPeriods` × `heartbeat.writeThrottleSeconds`, 180 seconds by default. If the
first one comes back in that time, the wait ends, and starts from the beginning the next time. It
also starts from the beginning if the waiting control plane was away meanwhile, so that its own
heartbeat is older than `freshnessTTLSeconds` (at least 120) plus this wait, 360 seconds by default.
The same limit holds for the longer wait of a third member, below.

**With `gslb.strategy: failover` and three or more members** the second member takes over as above.
Its heartbeat says only `standby` until then, and not whether its own geo is healthy. So the third
one can't know whether it has to step in, and does two things before it leads:

1. **It lets the second one go first.** It waits longer, by 2 × (time to read + 30) + 120 seconds.
   The time to read is the poll interval of the heartbeats plus 30 seconds, 90 by default, and 0
   with `directApi`. The other 30 seconds are for writing a heartbeat to the cloud. That is enough
   for the second one to see the failure later and to run later, and for its `leader` to be seen
   here.
2. **It announces its takeover.** Its heartbeat says `leader`, while its `status.role` is still
   `standby`. That lasts for the time to read + 30 seconds, until every other member has seen it and
   no longer takes over, and then for as long again, but at least 120 seconds: a member that took
   over just before is seen here by then, and one whose heartbeat can't be read has stepped down.
   The second one can become healthy at any moment, so the first step alone wouldn't be enough.

| With the default times, in seconds | `mr` | `directApi` |
|---|---|---|
| Hysteresis, as for the second member | 180 | 180 |
| Lets the second one go first | 2 × (90 + 30) + 120 = 360 | 2 × (0 + 30) + 120 = 180 |
| Announces its takeover | (90 + 30) + 120 = 240 | (0 + 30) + 120 = 150 |
| **Together** | **780** | **510** |

A fourth member lets two go first, and so on. A member that is dead isn't waited for, and the first
one isn't either. With two members, with another strategy and without a `Gslb` nobody has to take
turns.

**Failback** is automatic. The member with the lowest number comes back:

1. It announces that it leads, whether another one leads or not: its heartbeat says `leader`, while
   its `status.role` is still `standby`.
2. An interim leader reads that, steps down and writes that into its own heartbeat.
3. The first one reads that. It also waits until the announcement is old enough, in case another
   member is taking over in this very moment. That one's heartbeat doesn't show it yet, and its k8gb
   may not have noticed that the preferred geo is healthy again.
4. It leads.

The announcement lasts for 2 × (time to read + 30) seconds, with the time to read from above. After
the first half every other member has seen it and no longer takes over. One that did before is seen
here by the end of the second half. If one of the others can't be read, the second half is at least
120 seconds, in which that one has run and stepped down.

| With the default times, in seconds | `mr` | `directApi` |
|---|---|---|
| Announces that it leads | 2 × (90 + 30) = 240 | 2 × (0 + 30) = 60 |
| The same while one of the others can't be read | 240 | (0 + 30) + 120 = 150 |

Between the steps 2 and 4 nobody leads. That is intended: a time without a leader does less harm
than one with two. A new set gets its first leader after such an announcement too. If the geo of the
first member becomes unhealthy before the end, the announcement ends, and starts anew the next time.
It also starts anew if its control plane was away meanwhile, with the same limit as for a takeover.

A leader doesn't wait again as long as its own heartbeat is recent. If its control plane was away
for longer, it goes through the wait as the others do.

**How long it takes with the default times.** Calculated from the parts below, and checked with a
simulation that runs the function's election, not measured on real clusters:

| Part | Seconds |
|---|---|
| Age of the leader's last heartbeat when it dies: `writeThrottleSeconds`, until the next run of the function, and until the provider has written it | 0–136 |
| Until it expires | 44–180 |
| Until the next run of the function on the standby | 0–66 |
| Hysteresis | 180 |
| Until the next run of the function | 0–66 |
| **Failover: from the death of the leader to the next one** | **about 4 to 8 minutes, mostly 6** |
| **The same for the third member, while the second one is alive and doesn't take over** | **about 14 to 19 minutes**, with `directApi` 10 to 14 |
| **Failback: from the first run of the returning member until it leads** | **about 4 to 6 minutes**, of which nobody leads for 2 to 5 |
| **A new set: until the first leader** | **about 4 to 6 minutes** |

`heartbeat.read: directApi` shortens the last two to about 1 to 3 minutes, and the time in which
nobody leads during a failback to at most about 3. It doesn't shorten this failover: the age of a
heartbeat counts from the time written in it, whoever reads it.

## 8. API — `ResilientControlPlane`

```yaml
apiVersion: resilient.platform.upbound.io/v1alpha1
kind: ResilientControlPlane            # namespaced, one per namespace
metadata:
  name: my-set-member
  namespace: default
spec:
  providerConfigName: default          # for the heartbeats, in this namespace
  identity:                            # which member this control plane is
    id: ctp-us-east-1
    provider: aws                      # aws | azure | gcp
    region: us-east-1
    geoTag: us-east                    # a different one for each member
    priority: 1                        # the lowest number is the preferred leader
  members:                             # all of them, the same list everywhere
    - { id: ctp-us-east-1, provider: aws, region: us-east-1, geoTag: us-east, priority: 1 }
    - { id: ctp-us-west-2, provider: aws, region: us-west-2, geoTag: us-west, priority: 2 }
  gslb:
    hostname: app.cloud.example.com
    strategy: failover                 # failover | roundRobin | geoip
    manage: true                       # false: read a Gslb of your own
    ingressClassName: nginx
    backendServiceName: app
  k8gb:                                # §4.1
    install: auto                      # auto | never | always
    version: v0.15.0
    dnsProvider: aws
    dnsZones:
      - { parentZone: example.com, loadBalancedZone: cloud.example.com, negTTL: 30 }
    edgeDNSServers: ["1.1.1.1"]
    logLevel: info
    helmProviderConfigName: default
  heartbeat:
    read: mr                           # mr | directApi, §11
    livenessKey: last-reconciliation-timestamp-utc
    freshnessTTLSeconds: 180
    writeThrottleSeconds: 60
  failback:
    hysteresisPeriods: 3
```

Apart from `k8gb.dnsProvider`, the optional fields have their defaults here. What the function
writes, on a leader without a `Gslb`:

```yaml
status:
  role: leader                         # leader | standby
  managementPolicy: ["*"]              # ["*"] | ["Observe"]
  reason: GSLB healthy+active and no higher-priority peer blocking
  gslb: { healthy: true, isActiveForGeo: true }
  peers:
    - { id: ctp-us-west-2, ageSeconds: 42, fresh: true, gslbHealthy: true, definitivelyDown: false }
  selfHeartbeatEpoch: 1800000000
  promotionCandidateSince: ""
  lastHandoffTime: "2027-01-15T08:00:00Z"
```

- **One per namespace.** The composed objects have fixed names (`heartbeat-self`,
  `heartbeat-peer-<id>`, `k8gb-operator` and others), so a second `ResilientControlPlane` in the
  namespace never becomes Synced. The function writes `status.role` for it all the same.
- **The status is written before anything is ready.** `status.role` doesn't say that the heartbeat
  has reached the cloud.
- **Fields without an effect:** the function doesn't read `policyControl` and `failback.automatic`.

## 9. How other compositions follow the decision

### 9.0 `function-management-policies`

Add the function `xpkg.upbound.io/upbound/function-management-policies` to the pipeline of a
composition, after the functions that compose resources. The composition needs no logic of its own:

- It gets the `ResilientControlPlane` in the namespace of the composite resource from Crossplane,
  and reads `status.role`. Its input can name another one.
- **Leader:** it leaves the `managementPolicies` of each resource as the composition has set them.
- **Standby, or no role known:** it replaces them with the passive policy, `["Observe"]` by default.
- It does so for every composed resource that has `spec.managementPolicies`, or for those that its
  input selects by labels. So set the field on each resource that has to follow.
- There is nothing to restore when a standby takes over: the composition sets its policies in every
  run.

The type `ResilientControlPlane` has to be installed: without it the whole pipeline of the
composition fails.

### 9.1 Reading the status yourself

`status.managementPolicy` is the decision in the form of a list of policies, `["*"]` or
`["Observe"]`. A composition can read it from the `ResilientControlPlane` in its namespace and set
the policies itself. It has to fall back to `["Observe"]` when there is none.
`function-management-policies` does all of that, and also keeps policies narrower than `["*"]` on
the leader.

### 9.2 Patching foreign resources (not implemented)

`spec.policyControl` is meant for changing the `managementPolicies` of managed resources that belong
to other composites, which the packages of a third party wouldn't have to know about. A composition
can't change resources that it doesn't compose, so this needs something else to run it, such as an
Operation of Crossplane v2 or a controller, and it has to get along with the field manager of the
owner.

## 10. Example of a workload: `configuration-aws-s3`

[`configuration-aws-s3`](https://github.com/upbound/configuration-aws-s3) has a composite resource
for one S3 bucket. Every control plane of the set has the same one. The name of the bucket is in its
spec and becomes the `crossplane.io/external-name`, so all of them refer to **the same S3 bucket**.
With `function-management-policies` in the pipeline the leader manages it, and the others observe
it.

## 11. Credential / read-access model

Each control plane writes its own heartbeat through the provider of its cloud, with the
`ProviderConfig` `spec.providerConfigName`. There are two ways to read those of the others
(`heartbeat.read`):

- **`mr` (default):** a managed resource for each peer with `managementPolicies: ["Observe"]`. It
  needs a `ProviderConfig` for the peer's cloud, in the namespace of the `ResilientControlPlane`,
  whose credentials may read the resource with its tags. The function sets how often the provider
  reads it, with the annotation `crossplane.io/poll-interval`: a tenth of `freshnessTTLSeconds` −
  `writeThrottleSeconds`, but between 1 and 10 minutes, so about once a minute with the default
  times.
- **`directApi`:** the function reads the tags from the cloud's API each time it runs, one request
  for each peer. The managed resources stay, so their `ProviderConfig`s are still needed.

### 11.1 What `directApi` needs

The **credentials on the Pod of the function**, and nothing else: the clients for the three clouds
are part of it. [`examples/directapi-heartbeat.yaml`](../examples/directapi-heartbeat.yaml) sets
them with a `DeploymentRuntimeConfig`, to which the `Function` of the package refers.

- **The `Function` can be there before the package or after it.** The package manager leaves its
  `runtimeConfigRef` in place.
- **Its digest has to be the one of the installed release**, and has to be changed with every
  upgrade. The header of the file says how to look it up.
- **Prefer an identity that the cloud gives the Pod** (IAM roles for service accounts, EKS Pod
  Identity, Workload Identity in Azure and GKE) over static keys.
- **The Pod has one identity per cloud**, so it can't read members in two AWS accounts or two Azure
  subscriptions.
- **Set `heartbeat.read: directApi` after that, not before.** Without credentials the heartbeats
  can't be read, which can hold this member at standby (§6). The log of the function says why one
  can't be read.

| Cloud | The one request | Permission that it needs |
|---|---|---|
| AWS | `ssm:ListTagsForResource` for the parameter `recon-heartbeat-<id>` | `ssm:ListTagsForResource` |
| Azure | `GET` of the resource group | `Microsoft.Resources/subscriptions/resourceGroups/read` (in the role **Reader**), and the variable `AZURE_SUBSCRIPTION_ID` |
| GCP | `GET` of the bucket's labels | `storage.buckets.get` (in `roles/storage.bucketViewer`) |

## 12. Dependencies and limits

- **The package brings** the providers for the heartbeats of all three clouds (`provider-aws-ssm`,
  `provider-family-azure`, `provider-gcp-storage`), `provider-helm` and `function-auto-ready`, in
  the version ranges of [`upbound.yaml`](../upbound.yaml). All versions of the three cloud providers
  in these ranges know `crossplane.io/poll-interval`.
- **k8gb** is installed in the version `spec.k8gb.version`. The `Gslb` that the package
  creates is of the group `k8gb.absa.oss`, and k8gb can migrate it (§4.1). Your own can also be of
  the newer `k8gb.io`.
- **The times assume** that Crossplane runs the function about once a minute, and that the providers
  have a poll interval (`--poll`) below 20 minutes; the default is 10.
- **The clocks** of the control planes have to agree within a few seconds: the age of a heartbeat is
  the reader's time minus the writer's.
- **The ids** have to be unique among all sets that share an AWS account and region or an Azure
  subscription, and for GCP among all buckets of Cloud Storage.

## 13. Open items

See [`ROADMAP.md`](./ROADMAP.md).

---

## 14. What was tried on real clusters

In July 2026, with the first versions of this package:

- **Two EKS clusters made by `configuration-aws-ctp`**, in us-east-1 (priority 1) and us-west-2
  (priority 2), without k8gb, with one S3 bucket of `configuration-aws-s3` and the policies
  `["Create", "Update", "Observe"]`, and an AWS provider that polled every 30 seconds. The first one
  led and managed the bucket, the second one observed it. After the `ResilientControlPlane` of the
  first had been paused, the second one took over, and the bucket had the same policies there. After
  that had been undone, the first one led again. The bucket was there all the time. `e2e/` has the
  steps.
- **The same with k8gb:** a leader whose application was unhealthy, but whose control plane was
  alive, stepped down, and the other one took over and gave the leadership back.
- **Azure and GCP with k8gb and `directApi`:** a failover and the way back.

The election, the times and the function itself have changed since, and these runs weren't repeated.

### What was learned

1. **A namespaced managed resource needs `spec.providerConfigRef.kind`.** Without it the API server
   refuses the resource. The function sets `ProviderConfig`.
2. **The function writes no `status.conditions`.** The API server refuses a condition without a
   `lastTransitionTime`, which a render doesn't show. `function-auto-ready` says when the composite
   resource is Ready.
3. **A heartbeat is only as fresh as the provider's last look at it.** The providers poll a resource
   every 10 minutes by default, which is longer than a heartbeat lives: a living leader looked dead,
   and two control planes led again and again. That is why the function sets a poll interval of its
   own on the resources that observe the peers. The poll interval of the provider (`--poll`) needs
   no change, and a shorter one makes no difference for them.
4. **Don't delete a Configuration and create it again to change its version.** Its XRD can be left
   with an owner that no longer exists, and the new revision can't take control of it: the
   Configuration stays unhealthy, and the old composition goes on. Change the tag in `spec.package`
   instead. If it has happened, deleting the left-over XRD lets the new revision create it again.
   That also deletes every `ResilientControlPlane` on the control plane.
