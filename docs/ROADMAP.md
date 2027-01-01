# configuration-resilient-ctp — Roadmap

What is there, and what isn't yet. Companion to [`SPEC.md`](./SPEC.md).

## What is there

- [x] The API `ResilientControlPlane`, namespaced, for Crossplane v2
- [x] The election: priorities, heartbeats and the health that k8gb reports; failover with a
  hysteresis, automatic failback with a handoff (SPEC §6, §7)
- [x] Heartbeats in AWS (SSM parameter), Azure (resource group) and GCP (Cloud Storage bucket), with
  the providers for them (SPEC §5)
- [x] Heartbeats read through the provider, or by the function itself (`heartbeat.read: directApi`,
  SPEC §11)
- [x] The installation of k8gb with `k8gb.install`, and a `Gslb` of the package or one of your own
  (SPEC §4.1)
- [x] The k8gb strategies `failover`, `roundRobin` and `geoip`, all with one leader (SPEC §6.1)
- [x] A function with which any composition follows the leader: `function-management-policies` (SPEC
  §9.0), used by `configuration-aws-s3`
- [x] Composition tests for the election and for every composed object, unit tests of the function,
  and an end-to-end test for the heartbeats in AWS
- [x] A failover and a failback on two EKS clusters in July 2026, with the first versions of the
  package (SPEC §14)

## What isn't there yet

**Evidence**

- [ ] The failover on real clusters once more with the function and the times of today, with the
  times measured (SPEC §14)
- [ ] An automated test of a failover. The one in `e2e/` is started by hand
- [ ] An automated test with k8gb, and one with heartbeats in Azure and GCP
- [ ] Three control planes in three clouds and on three continents, with traffic to all of them

**Features**

- [ ] **Alibaba Cloud.** The API has the value `alibaba`, the function refuses it. A heartbeat could
  be an empty OSS bucket.
- [ ] **Patching the resources of other compositions** (`policyControl`, SPEC §9.2), for packages
  that can't be changed
- [ ] **A switch for the automatic failback** (`failback.automatic`), which has no effect today
- [ ] **Three or more members under `failover`:** two of them can take over at about the same time
  (SPEC §6)
- [ ] **External names that the cloud chooses.** Today all control planes have to know the name of a
  shared resource beforehand ([`DESIGN-NOTES.md`](./DESIGN-NOTES.md) §3)
- [ ] **Heartbeats in DNS**, for sets in several clouds without credentials for all of them
  ([`DNS_HEARTBEAT_BACKEND.md`](./DNS_HEARTBEAT_BACKEND.md), a design)
- [ ] **Members found automatically**, from the `ControlPlane` resources that created them, in place
  of the list in `spec.members`
- [ ] **k8gb only from the `ctp` configurations.** They can install it now, in another version. Once
  every control plane gets it from there, this package no longer needs to, and `k8gb.install` could
  be `never` by default
