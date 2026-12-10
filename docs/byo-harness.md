# BYO Harness

An image of this repository runs as a kagent bring-your-own (BYO) Harness: a
`Harness` with `byo: {}`, the image pinned by digest and the command to
start. kagent refuses a BYO `Harness` without `workload.image` or
`workload.command`.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: omp
  namespace: kagent
spec:
  byo: {}
  workload:
    image: gsoci.azurecr.io/giantswarm/harness-images/omp@sha256:<digest>
    command: ["/usr/local/bin/kagent-omp"]
  substrate:
    workerPoolRef:
      name: kagent-default
    snapshotPolicy:
      location: s3://<bucket>/kagent/
```

`kagent-default` is the Substrate worker pool the agent-platform chart
creates (`kagent.substrateWorkerPool.name`). The chart does not render the omp
`Harness` yet; until it does, apply it yourself on a lab running the kagent
version the image was built against.

## What kagent gives the image

- The bootstrap bundle, which the `KAGENT_BOOTSTRAP_JSON` variable locates:
  the compiled agent configuration (`kagent.config.v1.ADKConfig`, the same
  document kagent gives every BYO harness) and the agent card.
  `bootstrap.FromEnvironment` from kagent's `go/adk/pkg/bootstrap` reads it.
- Environment variables the controller compiles, with credentials as
  placeholders that the egress gateway replaces on the way out. The image never
  holds a real API key or token.
- A `/data` volume that survives a session's suspend and resume. Everything the
  harness needs to resume a conversation lives there.

The image serves kagent's private A2A contract on port 80. kagent calls the
contract private because it can change in any release, which is why each image
is built against one kagent version (see [releases](releases.md)).

Each harness documents what it supports and refuses in its own README, for
example [omp](../harnesses/omp/README.md).
