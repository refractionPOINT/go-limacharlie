The portable Workflows contract comes from legion_workflows commit
`2b94c435839cfd407df484b0f35f8cc0a8b21627`, directory `contract/`.
Copy the four JSON assets and four Go files together. Rename the Go package
to workflow, update the package comment and remove the engine-only go:generate
directive. Apply gofmt. Run `sha256sum contract.go contract_test.go entity_test.go models.go *.json > SHA256SUMS` here, then `go generate`
and `go test ./workflow` from the SDK module. The SDK has no engine dependency.
Use Decode or Validate at trust boundaries. Ordinary encoding/json alone
does not check for duplicate keys, required fields or case aliases.
