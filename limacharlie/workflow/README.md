The portable Workflows contract comes from legion_workflows commit
`cba874d913636598df6eea58bc87d25973ee1f53`, directory `contract/`.
Copy the four JSON assets and three Go files together. Rename the Go package
to workflow, update the package comment and remove the engine-only go:generate
directive. Apply gofmt. Run `sha256sum contract.go contract_test.go models.go *.json > SHA256SUMS` here, then `go generate`
and `go test ./workflow` from the SDK module. The SDK has no engine dependency.
Use Decode or Validate at trust boundaries. Ordinary encoding/json alone
does not check for duplicate keys, required fields or case aliases.
