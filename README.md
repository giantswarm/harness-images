# harness-images

Container images for kagent bring-your-own (BYO) harnesses. A harness is the
runtime kagent starts for an agent session. kagent ships its own (the Go ADK,
Claude Code and Codex); a BYO harness is any image that serves kagent's
private A2A contract, and this repository builds Giant Swarm's.

| Harness | Image | What it runs |
| --- | --- | --- |
| [omp](harnesses/omp) | `gsoci.azurecr.io/giantswarm/harness-images/omp` | [oh-my-pi](https://github.com/can1357/oh-my-pi), one `omp --mode rpc` process per turn |

## How it fits together

- Each harness is one directory under `harnesses/` with its own Go module and
  Dockerfile, and one image.
- The harnesses import kagent's harness runtime packages from Giant Swarm's
  kagent fork, [giantswarm/kagent-upstream](https://github.com/giantswarm/kagent-upstream).
  An image only works with the kagent version it was built against.
- A `Harness` with `byo: {}` points at the image by digest, and kagent's
  controller hands each session its configuration. The agent-platform chart
  does not render the `Harness` yet.

## Documentation

- [Using a harness image](docs/using.md): the `Harness` resource and what kagent
  gives the image.
- [Releases and the kagent pin](docs/releases.md): image tags, versions and
  moving to a new kagent.
- [Development](docs/development.md): building, testing and adding a harness.
