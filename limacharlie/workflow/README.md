The portable Workflows engine contract is pinned at `f22fd22`.
Copy contract.go, models.go, digests.go, the corresponding contract, entity
and digest tests, schema.json, routes.json, catalog.json and
testdata/vectors.json together. Rename the Go package to workflow, update
the package comment, adjust the vectors embed path and remove the engine
generator directive. Run gofmt and refresh the checksums here with
`sha256sum contract.go contract_test.go digests.go digests_test.go entity_test.go models.go *.json testdata/vectors.json > SHA256SUMS`.
Run `go generate` and `go test ./workflow` from the SDK module.

Use Decode or Validate at trust boundaries. Ordinary encoding/json alone
does not check for duplicate keys, required fields or case aliases.
