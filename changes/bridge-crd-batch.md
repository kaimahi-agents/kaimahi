### Changed

- On a verified single-node Bridge guest, an offline install of the reviewed 29-CRD Orka chart applies the CRDs through one local kubectl socket, checks that each is established and then installs the Helm release with `--skip-crds`. Other charts, targets and ordinary kind installations keep the existing apply, wait and Helm behavior.
