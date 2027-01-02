# resilientcontrolplane

The composition function of `ResilientControlPlane`, the step `resilience` of `apis/resilientcontrolplane/composition.yaml`. It elects
a leader among the control planes of a set, and composes the heartbeats by which they see each other, k8gb and the `Gslb`.

## Where things are

| File | What it does |
|---|---|
| `fn.go` | reads the request, composes, writes the response; the only file that handles the response |
| `input.go`, `params.go` | everything a run needs, read once: the spec with its defaults, and what the observed resources say |
| `lookups.go` | what the function asks Crossplane for: the CRDs of the `Gslb`s, the `Gslb`s of the user, and the successor of the XR's own one |
| `peers.go` | the keys and values of a heartbeat, and what one says about its member |
| `election.go` | who leads, and why |
| `direct.go`, `directaws.go`, `directazure.go`, `directgcp.go` | `heartbeat.read: directApi`: reading the heartbeats of the peers from their clouds |
| `compose.go` | the components, and how they are run |
| `heartbeat.go`, `k8gb.go`, `gslb.go` | the components |
| `charts.go` | the versions of the Helm charts |
| `status.go` | the XR's status |

## Changing it

- The control planes of a set are upgraded one after the other, so an older and a newer version of this function read each other's
  heartbeats. The name of a heartbeat in the cloud, its keys and its values have to stay.
- A composition resource name has to stay as well. Another one deletes the live resource and creates a new one.
- A Helm release that is left out is uninstalled, and the CRD of the `Gslb`s goes with k8gb. What keeps the releases is in
  `installsK8gb`.
- Crossplane calls the function again until what it asks for stays the same, and uses only the last response. To ask for a kind that
  the control plane doesn't have fails the whole pipeline, so the `Gslb`s are asked for only once their CRD is there.
- To ask for a kind that Crossplane may not read stops the XR as well. So the `Gslb`s of `k8gb.io` are asked for only if none of
  `k8gb.absa.oss` decides: `examples/rbac-k8gb.yaml` once granted only those.
- The XR's own `Gslb` is composed in `k8gb.absa.oss` for good, also after k8gb has migrated it to `k8gb.io`. Only its verdict then
  comes from the successor, which k8gb has created and nobody composes.
- A heartbeat that can't be read never means that its member is dead. One without a time in epoch seconds counts as one that can't be
  read. With `directApi` the log of the function says why it can't be read.
- A direct read is one request with one right in each cloud. `examples/directapi-heartbeat.yaml` lists them, and users give the
  function no others.
- The defaults in `params.go` are also in the XRD. A test compares them.

## Testing

`up project build` in the root of the project writes the Go models that the function imports. Then:

```bash
go test ./...            # here
up test run "tests/*"    # in the root: the rendered composition
```
