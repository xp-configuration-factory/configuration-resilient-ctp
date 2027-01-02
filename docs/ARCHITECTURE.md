# Architecture

A set of two control planes in AWS that share one S3 bucket: the one that was run on
real clusters, see [`SPEC.md`](./SPEC.md) §14. The same topology
[as an interactive drawing](https://excalidraw.com/#json=neYLJYL1foN4_Mw4GwxNG,L4z_l6trtnmq-a78qkEa9g).

## Topology

```mermaid
flowchart TB
  mgmt["Management plane<br/>kind + UXP + configuration-aws-ctp"]
  mgmt -->|provisions| cpa
  mgmt -->|provisions| cpb
  subgraph set["Resilience set (each runs resilient-ctp + aws-s3)"]
    direction LR
    cpa["Control Plane A — EKS us-east-1<br/>priority 1 · LEADER<br/>honors each MR's intended policy<br/>(e.g. [Create,Update,Observe])"]
    cpb["Control Plane B — EKS us-west-2<br/>priority 2 · STANDBY<br/>reduced to ['Observe']"]
    cpa <-->|"heartbeats<br/>(SSM tags, epoch seconds)"| cpb
  end
  cpa -->|"manages (intended policy)"| bkt[("Shared S3 bucket<br/>same external-name")]
  cpb -.->|observes| bkt
```

The management plane is only one way to get the control planes. Once they are there, the
set doesn't need it.

## On one control plane

```mermaid
flowchart LR
  rcp["ResilientControlPlane"] --> fn["function of this package<br/>decides who leads"]
  fn -->|status.role| rcp
  fn --> self["own heartbeat<br/>['*']"]
  fn --> peer["heartbeat of each peer<br/>['Observe']"]
  fn -->|optional| k8gb["k8gb and its Gslb"]
  peer -.->|time and role| fn
  k8gb -.->|health of this geo| fn
  rcp -.->|status.role| fmp["function-management-policies<br/>in the pipeline of the workload"]
  fmp --> mr["managed resources of the workload"]
```

## Leadership decision

A control plane leads when k8gb calls its geo healthy and active (if there is a `Gslb`),
no other member is in its way, and it has waited long enough. In the way is:

- a member with a lower priority number that is alive, or whose heartbeat can't be read.
  Under `gslb.strategy: failover`, while k8gb sends the traffic to this geo, only one that
  is alive as `leader`;
- a member with a higher number that is alive as `leader`, until it has stepped down.

How it waits depends on which member it is:

- **The one with the lowest number** announces that it leads before it does: its heartbeat
  says `leader`, while its `status.role` is still `standby`.
- **Any other** waits for the hysteresis, in case the one before it comes back.
- **From the third on, under `failover`**, members take turns: each also lets those between
  the first and itself go first, unless they are dead, and then announces its takeover in the
  same way.

[`SPEC.md`](./SPEC.md) §6 has the whole rule, and §7 the waits. The package only
decides. What a standby may do with a resource is the job of `function-management-policies`:
on the leader each managed resource keeps the `managementPolicies` of its composition, on a
standby they are `['Observe']`.

## Failover & failback sequence

Without a `Gslb`. The times are those of the defaults, see [`SPEC.md`](./SPEC.md) §7.

```mermaid
sequenceDiagram
  participant A as CP-A (leader, pri 1)
  participant B as CP-B (standby, pri 2)
  participant S3 as Shared S3 bucket
  Note over A,B: Steady state
  A->>S3: manage (intended policy, e.g. [Create,Update,Observe])
  B-->>S3: observe ['Observe']
  Note over A: Outage — the heartbeat is no longer renewed
  B->>B: heartbeat of A older than 180 s: A is dead
  B->>B: wait 180 s (hysteresis)
  B->>S3: lead: manage the same bucket (intended policy)
  Note over A: Back — its heartbeat says leader from the first run on,<br/>its status.role is still standby
  B->>B: heartbeat of A says leader: step down
  B-->>S3: observe ['Observe']
  A->>A: B has stepped down, and A has announced itself for at least 240 s
  A->>S3: lead: manage the same bucket (intended policy)
```
