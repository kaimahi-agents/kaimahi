### Added

- Bridge can prepare a single-node k3s guest while DNS rolls out. The internal `bridge-node` step verifies the owned host, the pinned offline bundle and API readiness without writing to the cluster, and reports that read-only progress. Bridge verifies DNS separately. Ordinary kind installations keep their current steps.
