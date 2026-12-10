# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).



## [Unreleased]

### Added

- The omp harness image, `gsoci.azurecr.io/giantswarm/harness-images/omp`: oh-my-pi as a kagent BYO harness that reads its configuration from the bootstrap bundle of kagent v1.0.1. It moved here from the kagent fork with its history.
- Renovate pins the omp CLI, and the `Harness CLI pins` workflow commits the release's checksums to the bump.
- The `Harness integration tests` workflow runs the omp integration tests inside the image.


[Unreleased]: https://github.com/giantswarm/harness-images/tree/main
