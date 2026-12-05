package mcp

import (
	"fmt"
	"strings"
	"testing"

	"cc-gateway/internal/gate"
)

func TestReviewWarningPreview(t *testing.T) {
	items := []gate.Warning{{ID: "handled", Status: "handled"}}
	for index := range 500 {
		items = append(items, gate.Warning{ID: fmt.Sprint(index), Code: "topology_quality", Status: "open", Target: "unowned_file:fixture"})
	}
	items = append(items, gate.Warning{ID: "failed", Code: "verify_failed", Status: "open", Message: strings.Repeat("failure ", 200)})
	preview := warningsForMCP(items)
	if len(preview) != gate.WarningPreviewLimit || preview[0].ID != "failed" || len(preview[0].Summary) > 350 || preview[1].ID != "0" {
		t.Fatalf("unbounded or unprioritized preview: %+v", preview)
	}
	if items[0].ID != "handled" || items[len(items)-1].ID != "failed" {
		t.Fatal("creating a preview mutated the report")
	}
}
