package foldersizecache

import (
	"container/list"
	"database/sql"
	"errors"
	"time"
)

type Options struct {
	Backend                 string `json:"backend"`
	SQLiteLookup            string `json:"sqlite_lookup"`
	MaxEntries              int    `json:"max_entries"`
	FreshFor                string `json:"fresh_for"`
	RetainFor               string `json:"retain_for"`
	RefreshEntriesPerSecond int    `json:"refresh_entries_per_second"`
	RefreshBatchDuration    string `json:"refresh_batch_duration"`
}

const DefaultRefreshEntriesPerSecond = 512
const DefaultRefreshBatchDuration = time.Second

func DefaultOptions() Options {
	return Options{Backend: "memory", SQLiteLookup: "preload", MaxEntries: 10000, FreshFor: "6h", RetainFor: "168h",
		RefreshEntriesPerSecond: DefaultRefreshEntriesPerSecond, RefreshBatchDuration: "1s"}
}

type Policy struct {
	MaxEntries              int
	FreshFor                time.Duration
	RetainFor               time.Duration
	DirectSQLite            bool
	RefreshEntriesPerSecond int
	RefreshBatchDuration    time.Duration
}

func (o Options) Policy() (Policy, error) {
	if o.Backend != "memory" && o.Backend != "sqlite" {
		return Policy{}, errors.New("folder_sizes.backend must be memory or sqlite")
	}
	if o.SQLiteLookup != "" && o.SQLiteLookup != "preload" && o.SQLiteLookup != "direct" {
		return Policy{}, errors.New("folder_sizes.sqlite_lookup must be preload or direct")
	}
	if o.SQLiteLookup == "direct" && o.Backend != "sqlite" {
		return Policy{}, errors.New("folder_sizes.sqlite_lookup direct requires the sqlite backend")
	}
	if o.MaxEntries <= 0 {
		return Policy{}, errors.New("folder_sizes.max_entries must be positive")
	}
	fresh, err := time.ParseDuration(o.FreshFor)
	if err != nil || fresh <= 0 {
		return Policy{}, errors.New("folder_sizes.fresh_for must be a positive duration")
	}
	retain, err := time.ParseDuration(o.RetainFor)
	if err != nil || retain <= fresh {
		return Policy{}, errors.New("folder_sizes.retain_for must be a duration greater than folder_sizes.fresh_for")
	}
	if o.RefreshEntriesPerSecond <= 0 || o.RefreshEntriesPerSecond > 10000 {
		return Policy{}, errors.New("folder_sizes.refresh_entries_per_second must be between 1 and 10000")
	}
	batch, err := time.ParseDuration(o.RefreshBatchDuration)
	if err != nil || batch < 10*time.Millisecond || batch > time.Minute {
		return Policy{}, errors.New("folder_sizes.refresh_batch_duration must be between 10ms and 1m")
	}
	return Policy{MaxEntries: o.MaxEntries, FreshFor: fresh, RetainFor: retain, DirectSQLite: o.SQLiteLookup == "direct",
		RefreshEntriesPerSecond: o.RefreshEntriesPerSecond, RefreshBatchDuration: batch}, nil
}

type Entry struct {
	Size              int64
	DirectBytes       int64
	DirectBytesKnown  bool
	CalculatedAt      time.Time
	VerificationStart int64
	InvalidatedAt     int64
	DirectoryModified time.Time
	RetryAfter        time.Time
	Error             string
	Successful        bool
	Incomplete        bool
	Dirty             bool
	Restored          bool
	CacheLimitReached bool
}

// VerificationTotal is a cache replacement kept with an unfinished scan.
type VerificationTotal struct {
	Relative []byte
	Entry    Entry
	Previous time.Time
}

type record struct {
	path  string
	entry Entry
}

// Cache evicts the oldest scan first. The owning filesystem service serializes access.
type Cache struct {
	Policy     Policy
	entries    map[string]*list.Element
	order      list.List
	sqlite     *sql.DB
	sqlitePath string
	direct     *directSQLite
}

func New(policy Policy) *Cache {
	if policy.MaxEntries <= 0 {
		policy, _ = DefaultOptions().Policy()
	}
	if policy.RefreshEntriesPerSecond == 0 {
		policy.RefreshEntriesPerSecond = DefaultRefreshEntriesPerSecond
	}
	if policy.RefreshBatchDuration == 0 {
		policy.RefreshBatchDuration = DefaultRefreshBatchDuration
	}
	return &Cache{Policy: policy, entries: make(map[string]*list.Element)}
}

func (c *Cache) Get(path string, now time.Time) (Entry, bool) {
	c.expire(now)
	if element := c.entries[path]; element != nil {
		return element.Value.(*record).entry, true
	}
	return Entry{}, false
}

func (c *Cache) Set(path string, entry Entry) {
	c.expire(entry.CalculatedAt)
	element := c.entries[path]
	// Checkpoints use their scan's start time, so they can arrive after an
	// unrelated scan with a newer total. Keep eviction and expiration ordered.
	after := c.order.Back()
	for after != nil && (after == element || after.Value.(*record).entry.CalculatedAt.After(entry.CalculatedAt)) {
		after = after.Prev()
	}
	if element != nil {
		element.Value.(*record).entry = entry
		if after == nil {
			c.order.MoveToFront(element)
		} else {
			c.order.MoveAfter(element, after)
		}
		return
	}
	value := &record{path: path, entry: entry}
	if after == nil {
		c.entries[path] = c.order.PushFront(value)
	} else {
		c.entries[path] = c.order.InsertAfter(value, after)
	}
	if len(c.entries) > c.Policy.MaxEntries {
		c.removeOldest()
	}
}

func (c *Cache) Invalidate(path string) {
	if element := c.entries[path]; element != nil {
		entry := &element.Value.(*record).entry
		entry.Dirty = true
		entry.RetryAfter = time.Time{}
	}
}

func (c *Cache) RecordRefreshFailure(path string, message string, now time.Time) bool {
	entry, ok := c.Get(path, now)
	if !ok || !entry.Successful {
		return false
	}
	entry.Dirty = true
	entry.Error = message
	entry.RetryAfter = now.Add(min(time.Minute, c.Policy.FreshFor))
	c.entries[path].Value.(*record).entry = entry
	return true
}

func (c *Cache) expire(now time.Time) {
	for front := c.order.Front(); front != nil && now.Sub(front.Value.(*record).entry.CalculatedAt) >= c.Policy.RetainFor; front = c.order.Front() {
		c.removeOldest()
	}
}

func (c *Cache) removeOldest() {
	delete(c.entries, c.order.Remove(c.order.Front()).(*record).path)
}

func (c *Cache) Remove(path string) {
	if element := c.entries[path]; element != nil {
		c.order.Remove(element)
		delete(c.entries, path)
	}
}
