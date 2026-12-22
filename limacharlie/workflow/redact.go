package workflow

import "fmt"

// A model may carry signed URLs, operator inputs, projected data or private
// bytes. JSON encoding is explicit. Accidental formatting must not dump it.
func (Slot) Format(s fmt.State, _ rune)               { fmt.Fprint(s, "Slot(redacted)") }
func (Upload) Format(s fmt.State, _ rune)             { fmt.Fprint(s, "Upload(redacted)") }
func (Inspection) Format(s fmt.State, _ rune)         { fmt.Fprint(s, "Inspection(redacted)") }
func (ApprovalDetail) Format(s fmt.State, _ rune)     { fmt.Fprint(s, "ApprovalDetail(redacted)") }
func (Sample) Format(s fmt.State, _ rune)             { fmt.Fprint(s, "Sample(redacted)") }
func (PreviewReadRequest) Format(s fmt.State, _ rune) { fmt.Fprint(s, "PreviewReadRequest(redacted)") }
func (DraftReadRequest) Format(s fmt.State, _ rune)   { fmt.Fprint(s, "DraftReadRequest(redacted)") }
func (ChangeRecordsRequest) Format(s fmt.State, _ rune) {
	fmt.Fprint(s, "ChangeRecordsRequest(redacted)")
}
func (RecordChanges) Format(s fmt.State, _ rune)   { fmt.Fprint(s, "RecordChanges(redacted)") }
func (StepIO) Format(s fmt.State, _ rune)          { fmt.Fprint(s, "StepIO(redacted)") }
func (StepSide) Format(s fmt.State, _ rune)        { fmt.Fprint(s, "StepSide(redacted)") }
func (StartRunRequest) Format(s fmt.State, _ rune) { fmt.Fprint(s, "StartRunRequest(redacted)") }
func (StartWebhookRunRequest) Format(s fmt.State, _ rune) {
	fmt.Fprint(s, "StartWebhookRunRequest(redacted)")
}
func (CallbackRequest) Format(s fmt.State, _ rune)  { fmt.Fprint(s, "CallbackRequest(redacted)") }
func (SignalRunRequest) Format(s fmt.State, _ rune) { fmt.Fprint(s, "SignalRunRequest(redacted)") }
func (SharedRecord) Format(s fmt.State, _ rune)     { fmt.Fprint(s, "SharedRecord(redacted)") }
func (PackageChunk) Format(s fmt.State, _ rune)     { fmt.Fprint(s, "PackageChunk(redacted)") }
func (ExportChunk) Format(s fmt.State, _ rune)      { fmt.Fprint(s, "ExportChunk(redacted)") }
func (Bundle) Format(s fmt.State, _ rune)           { fmt.Fprint(s, "Bundle(redacted)") }

func (TestPackageRequest) Format(s fmt.State, _ rune) { fmt.Fprint(s, "TestPackageRequest(redacted)") }
