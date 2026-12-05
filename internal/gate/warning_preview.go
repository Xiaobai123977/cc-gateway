package gate

const WarningPreviewLimit = 20

// PreviewWarnings preserves report order within each priority group.
// Worker callers can defer warnings that already have an explanation.
func PreviewWarnings(warnings []Warning, deferWorkerReasons bool) []Warning {
	if len(warnings) <= WarningPreviewLimit {
		return warnings
	}
	var groups [3][]Warning
	for _, warning := range warnings {
		priority := 0
		if warning.Status == "handled" || deferWorkerReasons && warning.WorkerReason != "" {
			priority = 2
		} else if warning.Code == "topology_quality" {
			priority = 1
		}
		if len(groups[priority]) < WarningPreviewLimit {
			groups[priority] = append(groups[priority], warning)
		}
	}
	preview := make([]Warning, 0, WarningPreviewLimit)
	for _, group := range groups {
		preview = append(preview, group[:min(len(group), WarningPreviewLimit-len(preview))]...)
	}
	return preview
}
