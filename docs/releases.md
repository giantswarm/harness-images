# Releases and the kagent pin

## Image tags

Every harness has its own release line. A merge to `main` that changes
`harnesses/<name>/` tags `<name>/vX.Y.Z`, with the version bump taken from the
conventional commit subject, and CircleCI publishes
`gsoci.azurecr.io/giantswarm/harness-images/<name>:X.Y.Z` for amd64 and arm64.
A pull request builds an amd64 dev image of each harness it changes.

A change to `harnesses/` outside every harness directory counts as shared and
releases every image.

## The kagent pin

A harness module requires `github.com/kagent-dev/kagent/go` and replaces it
with Giant Swarm's fork at one commit:

```
replace (
	github.com/kagent-dev/kagent/go => github.com/giantswarm/kagent-upstream/go <pseudo-version>
	go.ate.dev/substrate => github.com/giantswarm/substrate <pseudo-version>
)
```

The Substrate line must be the same one as in the fork's own `go/go.mod`. Go
ignores the `replace` lines of a dependency, so the harness module has to
repeat it.

To move a harness to a new kagent:

1. Point both `replace` lines at the fork's new commit and its Substrate pin.
2. Run `go mod tidy`, then `go build ./... && go test ./...` in the harness
   directory, and fix what kagent changed.
3. Release the image and bump the digest the agent-platform chart pins, in the
   same rollout as the kagent version.

Only run an image with the kagent version it was built against.
