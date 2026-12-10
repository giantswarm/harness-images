module github.com/giantswarm/harness-images/harnesses/omp

go 1.27.4

require github.com/kagent-dev/kagent/go v0.0.0-00010101000000-000000000000

replace (
	github.com/kagent-dev/kagent/go => github.com/giantswarm/kagent-upstream/go v0.0.0-20261210101750-f5d9176ba067
	go.ate.dev/substrate => github.com/giantswarm/substrate v0.0.0-20261208172554-0c8ae9ba4c42
)
