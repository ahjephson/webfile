package foldersizecache

type ScanIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ScanIssues holds a bounded sample of omitted entries for a managed tree.
type ScanIssues struct {
	Entries []ScanIssue `json:"entries,omitempty"`
	More    bool        `json:"more,omitempty"`
}

func (report *ScanIssues) Add(entry ScanIssue) {
	const limit = 64
	if len(report.Entries) == limit {
		report.More = true
		return
	}
	report.Entries = append(report.Entries, entry)
}
