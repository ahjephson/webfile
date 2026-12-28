package foldersizecache

import (
	"maps"
	"slices"
)

type ScanIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Folder string `json:"folder,omitempty"`
}

const scanIssueLimit = 64

// ScanIssues holds a bounded sample of omitted entries for a managed tree.
type ScanIssues struct {
	Entries             []ScanIssue     `json:"entries,omitempty"`
	More                bool            `json:"more,omitempty"`
	OverflowFolders     map[string]bool `json:"overflow_folders,omitempty"`
	LegacyOverflowSince int64           `json:"legacy_overflow_since,omitempty"`
}

func (report *ScanIssues) Add(entry ScanIssue) {
	if len(report.Entries) >= scanIssueLimit {
		report.AddOverflow(entry.Folder)
		return
	}
	report.Entries = append(report.Entries, entry)
}

func (report *ScanIssues) AddOverflow(folder string) {
	report.More = true
	if folder == "" || len(report.OverflowFolders) >= scanIssueLimit && !report.OverflowFolders[folder] {
		// Preserve overflow even when a directory could not be recorded.
		report.LegacyOverflowSince = -1
		return
	}
	if report.OverflowFolders == nil {
		report.OverflowFolders = make(map[string]bool)
	}
	report.OverflowFolders[folder] = true
}

func (report ScanIssues) Clone() ScanIssues {
	report.Entries = slices.Clone(report.Entries)
	report.OverflowFolders = maps.Clone(report.OverflowFolders)
	return report
}
