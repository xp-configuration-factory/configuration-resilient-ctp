# configuration-resilient-ctp

A Crossplane v2 configuration that elects **one leader among several control
planes that hold the same resources**. The leader manages the shared cloud
resources, the others only observe them. When the leader fails, another control
plane takes over, and when the first one comes back, it leads again. Nobody has to
step in.

Every control plane of the set has this package and one `ResilientControlPlane`
(`resilient.platform.upbound.io/v1alpha1`). They see each other by heartbeats in
their clouds (AWS, Azure or GCP), and can also go by the health that
[k8gb](https://www.k8gb.io) reports for an application.

**The package only decides who leads.** The result is in `status.role`: `leader` or
`standby`. Your own compositions follow it with one more function in their
pipeline, see
[How a composition follows the leader](#how-a-composition-follows-the-leader).

## What it needs

On every control plane of the set:

- **Crossplane v2.0.3 or later.**
- **A `ProviderConfig` for the cloud of each member**, this one included, in the
  namespace of the `ResilientControlPlane`. Each is named `default`, or as set in
  `spec.providerConfigName` and `spec.members[].providerConfigName`. A
  `ClusterProviderConfig` can't be used.
- **Credentials in them that may write this member's heartbeat and read those of
  the others.** The heartbeat of a member is called `recon-heartbeat-<id>`. It is
  an SSM parameter with tags in AWS, a resource group with tags in Azure, and a
  Cloud Storage bucket with labels in GCP.
- **Only one `ResilientControlPlane` per namespace.** The objects that it composes
  have fixed names. A second one never becomes Synced, and its status can say
  `leader` all the same.

By default the package also installs k8gb if there is none yet
(`spec.k8gb.install: auto`). **If you don't want k8gb, set it to `never`**: the
heartbeats and the priorities alone decide then. With k8gb, each control plane
needs in addition:

- **provider-helm with the rights to install it, and its `ProviderConfig`**:
  [`examples/providerconfig-helm.yaml`](examples/providerconfig-helm.yaml). With
  these rights provider-helm can give itself any other, so let only people you trust
  create Helm releases.
- **The right of Crossplane to manage `Gslb`s**:
  [`examples/rbac-k8gb.yaml`](examples/rbac-k8gb.yaml). It is also needed when you
  create the `Gslb` yourself (`spec.gslb.manage: false`).
- **Load balancers** for two Services, those of k8gb's DNS server and of
  ingress-nginx.
- **A DNS zone in which external-dns can delegate a zone to k8gb**, and credentials
  for it, see [With k8gb](#with-k8gb).

A package can't give itself such rights, so an administrator applies the two files on
each control plane. What to adapt in them, and in which order to apply them, is in
their headers.

## What it installs

- **The providers of all three clouds**, whichever your members use:
  `provider-aws-ssm`, `provider-family-azure` and `provider-gcp-storage`, and with
  them the family providers of AWS and GCP.
- **`provider-helm`**, with which it installs k8gb.
- **`function-auto-ready`**, and the function of this package, which is written in
  Go.
- **A `ManagedResourceActivationPolicy`** for the four types of managed resources
  that it composes.

## Usage

The releases are in the
[Upbound Marketplace](https://marketplace.upbound.io/configurations/upbound/configuration-resilient-ctp).
Install the same one on every control plane of the set:

```yaml
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: configuration-resilient-ctp
spec:
  package: xpkg.upbound.io/upbound/configuration-resilient-ctp:<version>
```

Then create a `ResilientControlPlane` on each. This one is for the first member of
a set of two in AWS, without k8gb:

```yaml
apiVersion: resilient.platform.upbound.io/v1alpha1
kind: ResilientControlPlane
metadata:
  name: ctp-us-east-1
  namespace: default
spec:
  # Which member this control plane is: the values of its entry in members.
  identity:
    id: ctp-us-east-1
    provider: aws
    region: us-east-1
    geoTag: us-east
    priority: 1
  # All members, this one included. The same list on every control plane. The
  # lowest priority number is the preferred leader.
  members:
    - id: ctp-us-east-1
      provider: aws
      region: us-east-1
      geoTag: us-east
      priority: 1
    - id: ctp-us-west-2
      provider: aws
      region: us-west-2
      geoTag: us-west
      priority: 2
  # The hostname is required. Without a Gslb it has no effect.
  gslb:
    hostname: app.cloud.example.com
  k8gb:
    install: never
```

On the other control plane, `identity` has the values of `ctp-us-west-2`. The
heartbeat is named after the `id`, so choose ids that no other set uses in the same
AWS account and region or Azure subscription, and for GCP one that is free among
all buckets of Cloud Storage.

`kubectl get resilientcontrolplanes -o wide` shows who leads, and why. A new set
gets its first leader after about 4 to 6 minutes.

More examples:

| File | What it shows |
|---|---|
| [`resilientcontrolplane-simple.yaml`](examples/resilientcontrolplane-simple.yaml) | two members in AWS, with k8gb |
| [`resilientcontrolplane-gslb.yaml`](examples/resilientcontrolplane-gslb.yaml) | AWS and Azure, with k8gb and a demo application |
| [`resilientcontrolplane-multi-cloud.yaml`](examples/resilientcontrolplane-multi-cloud.yaml) | AWS, Azure and GCP, with traffic to all three |
| [`directapi-heartbeat.yaml`](examples/directapi-heartbeat.yaml) | read access for `spec.heartbeat.read: directApi` |

Every field has a description:
`kubectl explain resilientcontrolplane.spec.heartbeat` shows those of the
heartbeat.

## How a composition follows the leader

Add `function-management-policies`
(`xpkg.upbound.io/upbound/function-management-policies`) to the pipeline of your
composition, after the functions that compose resources:

```yaml
- step: management-policies
  functionRef:
    name: upbound-function-management-policies
```

It reads `status.role` of the `ResilientControlPlane` in the namespace of the
composite resource:

- **On the leader** every managed resource keeps the `managementPolicies` that your
  composition gives it.
- **On a standby**, and while no role is known, they are replaced with
  `["Observe"]`.

Two things are up to your composition:

- **Set `spec.managementPolicies` on every managed resource that has to follow**,
  also where it is the default, `["*"]`. The function leaves a resource without the
  field as it is, unless its input selects resources by their labels.
- **Give each of them the same `crossplane.io/external-name` on every control
  plane**, so that all of them refer to the same resource in the cloud.

[`configuration-aws-s3`](https://github.com/upbound/configuration-aws-s3) is an
example: one S3 bucket that the whole set shares.

## Who leads

The member with the lowest priority number that can. A member can lead when

- no other member is in its way: one that is alive and comes first, or that leads
  already;
- k8gb reports its geo healthy and sends traffic to it, if there is a `Gslb` for
  `spec.gslb.hostname`;
- it has waited for a while, so that no two members lead at the same time.

A member whose heartbeat is older than `spec.heartbeat.freshnessTTLSeconds` counts
as dead. One whose heartbeat can't be read doesn't.
[`docs/SPEC.md`](docs/SPEC.md#6-leadership-decision) has the whole rule, and the
cases in which two members can still lead for a short time.

There is one leader with every `spec.gslb.strategy`. With `roundRobin` and `geoip`
several geos serve the traffic of an application at the same time, but still only
one control plane manages the shared resources.

## How long a failover takes

With the default times, without a `Gslb`:

| What happens | How long it takes |
|---|---|
| The leader dies, and its last heartbeat expires | 1 to 3 minutes |
| The next member notices it | up to 1 minute |
| It waits, in case the leader comes back | 3 minutes |
| It leads | up to 1 minute |
| **From the death of the leader to the next one** | **4 to 8 minutes, mostly about 6** |
| The old leader comes back, and leads again | 4 to 6 minutes, with [`directApi`](#heartbeat-read-mode-mr-or-directapi) 1 to 3 |

**With a `Gslb`, `spec.gslb.strategy: failover` and three or more members, it can take
longer.** The members take turns then. While the second one is alive and doesn't take
over, for example because its application is unhealthy too, the third one leads 14 to
19 minutes after the death of the leader, with `directApi` 10 to 14.
[`docs/SPEC.md`](docs/SPEC.md#7-failover--failback) has the parts of these times.

The figures are calculated from the default times and from how often Crossplane runs
the function, about once a minute. They weren't measured on real clusters. They end
when `status.role` changes. Your compositions follow when they are reconciled the
next time.

**In the meantime nobody leads**: during the whole failover, and for 2 to 5 minutes
of the way back, with `directApi` for at most about 3. Nothing is deleted then, but
nobody changes or repairs the shared resources either.

Two times in `spec.heartbeat` decide about it. Use the same ones on every control
plane of the set:

| Field | Default | A shorter time | A longer time |
|---|---|---|---|
| `freshnessTTLSeconds` | 180 | A dead leader is noticed sooner. But a living one can look dead, and then two can lead. | A failover takes as much longer. From 240 on, a living member never looks dead as long as the providers reach the clouds. |
| `writeThrottleSeconds` | 60 | The wait before a takeover is shorter: it is this time × `spec.failback.hysteresisPeriods` (3). Each member changes its heartbeat in the cloud more often. | The wait is longer, and `freshnessTTLSeconds` has to grow with it. |

With the default times each member writes its heartbeat every 1 to 2 minutes, and
its provider reads that of each other member about once a minute. The poll interval
of the provider needs no change: the function sets one of its own on the resources
that observe the others.

### Heartbeat read mode: `mr` or `directApi`

`spec.heartbeat.read` says how a member reads the heartbeats of the others:

- **`mr`** (default): through the provider, as it read them last.
- **`directApi`**: the function reads them from the cloud each time it runs. So a
  member sees sooner that a leader has stepped down, for example because its
  application is unhealthy, or that the preferred leader is back. That one leads
  again after 1 to 3 minutes instead of 4 to 6. A heartbeat that is no longer
  renewed expires no sooner, so a failover to the second member takes as long as
  with `mr`.

For `directApi` the Pod of the function needs credentials of its own, with read
access to the heartbeats of the others. Nothing else is needed: the clients for the
three clouds are part of the function. Without the credentials it can't read the
heartbeats, which can hold this member at standby.

[`examples/directapi-heartbeat.yaml`](examples/directapi-heartbeat.yaml) gives the
Pod the credentials, and lists the rights that it needs in each cloud. The file
names the digest of the function, which **has to be changed with every upgrade** of
the package. It says how to look it up.

## With k8gb

k8gb answers DNS queries for a hostname with the addresses of the healthy geos. If
there is a `Gslb` for `spec.gslb.hostname`, the leadership follows the health of
the application behind it: when that is down in the geo of the leader, the leader
steps down.

- **If there is no k8gb yet**, the package installs it, and creates the `Gslb` once
  it is ready.
- **If there is one already**, the package leaves it alone and creates no `Gslb` on
  it. Create one yourself in the namespace of the `ResilientControlPlane`, and set
  `spec.gslb.manage` to `false`.
- **Set `spec.k8gb.dnsProvider` whenever you set `spec.k8gb.dnsZones`.** Without it,
  external-dns still runs, with the defaults of its chart: the provider `aws` and
  the domain `example.com`. The k8gb chart refuses any other parent zone then.
- **Only for `aws` can the package hand over credentials to external-dns**
  (`spec.k8gb.extdnsCredentialsSecretName`). For `azure`, `google` and `cloudflare`
  it passes on the name of the provider and nothing else, so external-dns has to
  get its credentials in another way.
- **Setting `spec.k8gb.install` to `never` later uninstalls** the k8gb that the
  package has installed, and removes the `Gslb`s with it.

## Testing

The composition tests in [`tests/test-resilience/`](tests/test-resilience/) need
Docker, but no control plane and no cloud account:

```bash
up project build
up test run tests/test-*
```

The unit tests of the function use the Go models that `up project build` writes:

```bash
cd functions/resilientcontrolplane
go test ./...
```

The end-to-end test in
[`tests/e2etest-resilientcontrolplane/`](tests/e2etest-resilientcontrolplane/)
needs an Upbound login (`up login`). It **creates two SSM parameters in the AWS
account of the role in its `main.go`**, and deletes them again. To run it in your
own account, change the role:

```bash
up test run tests/* --e2e
```

[`e2e/`](e2e/README.md) is a runbook for a failover between two EKS clusters, with a
script that checks each step. You start it by hand, on clusters of your own. It
applies a file `e2e/manifests/packages.yaml` that isn't in the repository: write one
that installs this package and `configuration-aws-s3`.

| | What it shows | What it doesn't show |
|---|---|---|
| Composition tests and unit tests | who leads in which situation, and what is composed | that a provider and a cloud accept it, and how long anything takes |
| End-to-end test | that two members write their heartbeats to AWS, and each finds the other's there | who leads, a failover, k8gb, heartbeats in Azure and GCP |
| `e2e/` | a failover between two clusters in AWS, and the way back | k8gb, heartbeats in Azure and GCP |

So no test runs k8gb. What was tried on real clusters is in
[`docs/SPEC.md`](docs/SPEC.md#14-what-was-tried-on-real-clusters).

## More documentation

- [`docs/SPEC.md`](docs/SPEC.md): how it works in detail, and its limits
- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md): a set and a failover in diagrams
- [`docs/DESIGN-NOTES.md`](docs/DESIGN-NOTES.md): why it is built this way
- [`docs/ROADMAP.md`](docs/ROADMAP.md): what is there, and what isn't yet
- [`functions/resilientcontrolplane/`](functions/resilientcontrolplane/README.md):
  the function, for those who change it
