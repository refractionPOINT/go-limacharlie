The portable Workflows engine contract is pinned by the checksums in SHA256SUMS.
Copy contract.go, project.go, models.go, digests.go, webhook.go, the
corresponding contract, projection, entity, digest, comparison, table vector
and wave-2 tests, schema.json,
routes.json, catalog.json, vectors.json and table_vectors.json together (both
vector files under testdata/). Rename the Go package to workflow, update the
package comment, adjust both vector embed paths and remove the engine
generator directive. library.go holds validLibrary from the engine's
explain.go, whose explanations the SDK does not have. Run gofmt and refresh
the checksums here with
`sha256sum comparison_test.go contract.go contract_test.go digests.go digests_test.go entity_test.go library.go models.go project.go project_test.go table_vectors_test.go wave2_test.go webhook.go *.json testdata/vectors.json testdata/table_vectors.json > SHA256SUMS`.
Run `go generate` and `go test ./workflow` from the SDK module.

SDK-local changes on top of the pinned contract. Keep them when updating the
pin:
- `Limits` refuses a limit outside its range when it is decoded or encoded,
  including a Limits built in code (limits.go, called from the Limits JSON
  methods in models.go).
- An answer may have a value that this version does not know in a list of values
  (`ProjectAnswer` and `DecodeAnswer` in codes.go, whose definitions the `init`
  in contract.go adds, and whose names `validateModel` there reads without their
  prefix).
- `TestAdapterEffects` in contract_test.go checks the refusals of the operations.

Use Decode or Validate at trust boundaries, and ProjectAnswer or DecodeAnswer for
an answer of the service: they leave out the fields that this version does not
know, and return their paths, and pass on a value that is in no list of this
version, so a released SDK keeps working with a later service. Ordinary encoding/json alone
does not check for duplicate keys, required fields or case aliases.
