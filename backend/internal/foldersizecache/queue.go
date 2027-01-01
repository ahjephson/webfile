package foldersizecache

import "time"

// CheckFolder is one directory in the managed refresh schedule.
type CheckFolder struct {
	Path       string
	Changed    string
	Checkpoint []byte
	Unchecked  bool
}

type ScheduledCheck struct {
	Path     string
	DueAt    time.Time
	Priority bool
}

type AddedFolders struct {
	Parent           string
	Paths            []string
	PreviousModified time.Time
	Modified         time.Time
}

type CheckBatch struct {
	Generation    string
	Folder        string
	Changed       string
	Visit         int64
	Children      []string
	Checkpoint    []byte
	Entry         *Entry
	NextDue       time.Time
	Discovered    time.Time
	RecheckParent bool
}

type CheckedTotal struct {
	Path       string
	Entry      Entry
	Revision   time.Time
	Generation string
}

// ManualSizeScan identifies a complete recursive calculation staged for the queue.
type ManualSizeScan struct {
	ID         string
	Root       string
	Folder     string
	Generation string
	Finished   time.Time
	Due        time.Time
}
