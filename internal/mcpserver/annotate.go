package mcpserver

import (
	"fmt"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

const AnnotateToolName = "annotate"

func boolPtr(b bool) *bool { return &b }

type annotateArgs struct {
	Operations []annotateArgsOperation `json:"operations" jsonschema:"1 to 100 annotation operations, applied atomically"`
}

type annotateArgsOperation struct {
	Op        string `json:"op" jsonschema:"upsert or delete"`
	EventID   int64  `json:"event_id" jsonschema:"id of an existing event"`
	Namespace string `json:"namespace" jsonschema:"1 to 128 ASCII characters from letters, digits, _, -, ., /"`
	Key       string `json:"key" jsonschema:"1 to 128 ASCII characters from letters, digits, _, -, ., /"`
	Value     any    `json:"value,omitempty" jsonschema:"JSON value; required for upsert, forbidden for delete; at most 64 KiB of UTF-8 JSON"`
}

func AnnotateDescription(o memory.Options) string {
	return fmt.Sprintf(`Atomically apply a batch of annotation operations in event_annotations without modifying original transcripts.

Operation fields: "op" ("upsert"|"delete"), "event_id" (existing events.id), "namespace" and "key" (1-128 ASCII chars: letters, digits, _ - . /), "value" (any JSON for upsert; omit for delete).
Rules: writer_id is hub-assigned as %s (never send writer_id; unknown fields are rejected). Identity is (event_id, namespace, key, writer_id). Upsert stores compact JSON, keeps created_at_ms on updates, and is a no-op on identical retries; absent delete counts as unchanged. Limits: %d ops, %d request bytes, %d bytes per value, no duplicate identities in one batch. Returns {"applied": n, "unchanged": m}. Query via sql.

Example:
{"operations":[{"op":"upsert","event_id":42,"namespace":"tags","key":"garbage","value":{"reason":"aborted start, single record","evidence":42}},{"op":"delete","event_id":42,"namespace":"tags","key":"needs-review"}]}
`, o.WriterID, store.MaxAnnotationOperations, o.MaxAnnotateRequestBytes, store.MaxAnnotationValueBytes)
}
