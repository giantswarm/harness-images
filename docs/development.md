# Development

## Layout

```
harnesses/
  omp/            one harness: go.mod, Dockerfile, README.md, cmd/, internal/
```

`harnesses/` is the build context of every image, so a Dockerfile copies its
own files as `<name>/...`.

## Build and test a harness

```bash
cd harnesses/omp
go build ./...
go test ./...
docker build -f harnesses/omp/Dockerfile harnesses   # from the repository root
```

Some harnesses have integration tests that need the harness CLI. The omp ones
run when `KAGENT_OMP_BINARY` points at an `omp` binary and are skipped
otherwise. The `Harness integration tests` workflow builds the image and runs
them inside it, against the CLI it ships; the omp README shows the commands.

## Add a harness

1. Create `harnesses/<name>/` with its own `go.mod` and the same two `replace`
   lines as the existing harnesses (see [releases](releases.md)).
2. Start from kagent's harness runtime packages (`go/harness/runtime`,
   `go/harness/runtime/a2a`, `go/harness/runtime/continuation`) and the
   bootstrap bundle, as `harnesses/omp/cmd/main.go` does. kagent's process and
   private file helpers are internal to its module; `harnesses/omp/internal/procutil`
   holds the ones omp needs.
3. Add a Dockerfile that runs as uid 65532 with `HOME=/data`, pins its base
   images by digest and checks the checksum of any binary it downloads.
4. Write a README for the harness: what it runs, what it supports and what it
   refuses.
5. Add the image to the table in the top-level README.
