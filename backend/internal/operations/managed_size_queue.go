package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"time"

	"webfile/internal/foldersizecache"
)

func (m *Manager) EnsureManagedSizeQueue(ctx context.Context, root, identity string, due time.Time) error {
	var previous string
	err := m.store.db.QueryRowContext(ctx, "SELECT identity FROM managed_size_queues WHERE root=?", root).Scan(&previous)
	if err == nil && previous == identity {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if previous != "" && previous != identity {
		if _, err := tx.ExecContext(ctx, "DELETE FROM managed_size_queues WHERE root=?", root); err != nil {
			return err
		}
	}
	if err := seedManagedSizeQueue(ctx, tx, root, due); err != nil {
		return err
	}
	if previous != identity {
		if _, err := tx.ExecContext(ctx, "UPDATE managed_size_queues SET identity=? WHERE root=?", identity, root); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func seedManagedSizeQueue(ctx context.Context, tx *sql.Tx, root string, due time.Time) error {
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO managed_size_queues(root) VALUES(?)", root); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO managed_size_queue(root,path,parent,attached,due) VALUES(?,?,?,1,?)",
		root, root, "", due.UnixNano())
	return err
}

func (m *Manager) MarkManagedSizeChange(ctx context.Context, root, changed string, due time.Time) error {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := seedManagedSizeQueue(ctx, tx, root, due); err != nil {
		return err
	}
	if err := markManagedSizeChange(ctx, tx, root, changed, due); err != nil {
		return err
	}
	return tx.Commit()
}

// A checked parent already has the contributions of its existing children.
// Attach known additions directly so discovery starts inside the new branch.
func (m *Manager) AddManagedSizeFolders(ctx context.Context, root string, added foldersizecache.AddedFolders, due time.Time, generation string) (bool, error) {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var modified int64
	err = tx.QueryRowContext(ctx, `SELECT directory_modified FROM managed_size_queue
WHERE root=? AND path=? AND attached=1 AND direct_bytes IS NOT NULL AND checkpoint IS NULL`, root, added.Parent).Scan(&modified)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if modified != added.PreviousModified.UnixNano() && modified != added.Modified.UnixNano() {
		return false, nil
	}
	var attached int64
	for _, folder := range added.Paths {
		result, err := tx.ExecContext(ctx, `INSERT INTO managed_size_queue(root,path,parent,attached,due) VALUES(?,?,?,1,?)
ON CONFLICT(root,path) DO UPDATE SET attached=1 WHERE attached=0 AND parent=excluded.parent`,
			root, folder, added.Parent, due.UnixNano())
		if err != nil {
			return false, err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		attached += inserted
		if err := markManagedSizeChange(ctx, tx, root, folder, due); err != nil {
			return false, err
		}
	}
	// Hold ancestor publication until the new contributions are complete.
	if attached > 0 {
		if err := rollUpManagedSize(ctx, tx, root, added.Paths[0], 0, attached, time.Now(), generation); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE managed_size_queue SET directory_modified=? WHERE root=? AND path=?",
		added.Modified.UnixNano(), root, added.Parent); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func markManagedSizeChange(ctx context.Context, tx *sql.Tx, root, changed string, due time.Time) error {
	for target := changed; ; target = path.Dir(target) {
		result, err := tx.ExecContext(ctx, `UPDATE managed_size_queue
SET priority=1, changed=?, due=CASE WHEN priority=1 THEN MIN(due,?) ELSE ? END, checkpoint=NULL
WHERE root=? AND path=? AND attached=1`, changed, due.UnixNano(), due.UnixNano(), root, target)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected > 0 {
			_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO managed_size_changes(root,folder,target) VALUES(?,?,?)", root, target, changed)
			return err
		}
		if target == root {
			return nil
		}
		if target == "/" || target == "." {
			return errors.New("folder size change is outside its managed root")
		}
	}
}

func (m *Manager) NextManagedSizeFolder(ctx context.Context, root string, now time.Time) (foldersizecache.CheckFolder, error) {
	folders, err := m.NextManagedSizeFolders(ctx, root, now, 1)
	if err != nil || len(folders) == 0 {
		return foldersizecache.CheckFolder{}, err
	}
	return folders[0], nil
}

func (m *Manager) NextManagedSizeFolders(ctx context.Context, root string, now time.Time, limit int) ([]foldersizecache.CheckFolder, error) {
	tx, err := m.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var folders []foldersizecache.CheckFolder
	// Query each priority separately so a future change cannot obstruct an
	// already due periodic check, and both probes use the schedule index.
	for _, priority := range []int{1, 0} {
		if len(folders) >= limit {
			break
		}
		rows, err := tx.QueryContext(ctx, `SELECT path, changed, checkpoint, direct_bytes IS NULL
FROM managed_size_queue WHERE root=? AND attached=1 AND priority=? AND due<=? ORDER BY due, path LIMIT ?`,
			root, priority, now.UnixNano(), limit-len(folders))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var folder foldersizecache.CheckFolder
			if err := rows.Scan(&folder.Path, &folder.Changed, &folder.Checkpoint, &folder.Unchecked); err != nil {
				rows.Close()
				return nil, err
			}
			folders = append(folders, folder)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return folders, nil
}

func (m *Manager) ManagedSizeFolderSchedule(ctx context.Context, root, current string, limit int) ([]foldersizecache.ScheduledCheck, error) {
	// Read a bounded number of rows per priority from the schedule index.
	// Keep future checks in the result without loading scan checkpoints.
	rows, err := m.store.db.QueryContext(ctx, `SELECT path, due, priority FROM (
    SELECT path, due, priority FROM managed_size_queue
    WHERE root=? AND attached=1 AND priority=1 AND path<>? ORDER BY due, path LIMIT ?
)
UNION ALL
SELECT path, due, priority FROM (
    SELECT path, due, priority FROM managed_size_queue
    WHERE root=? AND attached=1 AND priority=0 AND path<>? ORDER BY due, path LIMIT ?
)`, root, current, limit, root, current, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var checks []foldersizecache.ScheduledCheck
	for rows.Next() {
		var check foldersizecache.ScheduledCheck
		var due int64
		if err := rows.Scan(&check.Path, &due, &check.Priority); err != nil {
			return nil, err
		}
		check.DueAt = time.Unix(0, due)
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

func (m *Manager) NextManagedSizeDue(ctx context.Context, root string) (time.Time, error) {
	var earliest time.Time
	for _, priority := range []int{1, 0} {
		var due int64
		err := m.store.db.QueryRowContext(ctx, `SELECT due FROM managed_size_queue
WHERE root=? AND attached=1 AND priority=? ORDER BY due, path LIMIT 1`, root, priority).Scan(&due)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return time.Time{}, err
		}
		if candidate := time.Unix(0, due); earliest.IsZero() || candidate.Before(earliest) {
			earliest = candidate
		}
	}
	return earliest, nil
}

// Imported warnings without an owning folder need a successful check of
// every attached directory before their truncated flag can be cleared.
func (m *Manager) ManagedSizeDiagnosticsCheckedSince(ctx context.Context, root string, since int64) (bool, error) {
	var complete bool
	err := m.store.db.QueryRowContext(ctx, `SELECT NOT EXISTS (
    SELECT 1 FROM managed_size_queue WHERE root=? AND attached=1 AND diagnostic_checked_at<?
)`, root, since).Scan(&complete)
	return complete, err
}

func (m *Manager) ManagedSizeMissingFolders(ctx context.Context, root string, folders []string) (map[string]bool, error) {
	paths, err := json.Marshal(folders)
	if err != nil {
		return nil, err
	}
	rows, err := m.store.db.QueryContext(ctx, `SELECT folder.value FROM json_each(?) folder
WHERE NOT EXISTS (SELECT 1 FROM managed_size_queue WHERE root=? AND path=folder.value AND attached=1)`, string(paths), root)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	missing := make(map[string]bool)
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		missing[path] = true
	}
	return missing, rows.Err()
}

func (m *Manager) SaveManagedSizeBatch(ctx context.Context, root string, batch foldersizecache.CheckBatch) error {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, child := range batch.Children {
		// Unchecked folders are immediately eligible, even if the wall
		// clock moves backwards between discovery and the next selection.
		if _, err := tx.ExecContext(ctx, `INSERT INTO managed_size_queue(root,path,parent,seen,due) VALUES(?,?,?,?,0)
ON CONFLICT(root,path) DO UPDATE SET seen=excluded.seen`, root, child, batch.Folder, batch.Visit); err != nil {
			return err
		}
	}
	switch {
	case batch.Entry == nil && batch.Checkpoint != nil:
		_, err = tx.ExecContext(ctx, "UPDATE managed_size_queue SET checkpoint=? WHERE root=? AND path=?", batch.Checkpoint, root, batch.Folder)
	case batch.Entry == nil: // Defer an unavailable folder and keep its last total.
		_, err = tx.ExecContext(ctx, `UPDATE managed_size_queue SET due=?, priority=0, checkpoint=NULL
WHERE root=? AND path=?`, batch.NextDue.UnixNano(), root, batch.Folder)
		if err == nil && batch.RecheckParent {
			err = markManagedSizeChange(ctx, tx, root, path.Dir(batch.Folder), time.Unix(0, 0))
		}
	default:
		err = finishManagedSizeFolder(ctx, tx, root, batch)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func finishManagedSizeFolder(ctx context.Context, tx *sql.Tx, root string, batch foldersizecache.CheckBatch) error {
	var oldSize, oldPending int64
	if err := tx.QueryRowContext(ctx, "SELECT size,pending FROM managed_size_queue WHERE root=? AND path=?",
		root, batch.Folder).Scan(&oldSize, &oldPending); err != nil {
		return err
	}
	// Remove disappeared children and their queued descendants without
	// opening any of those directories.
	if _, err := tx.ExecContext(ctx, `WITH RECURSIVE gone(path) AS (
    SELECT path FROM managed_size_queue WHERE root=? AND parent=? AND seen!=?
    UNION ALL SELECT q.path FROM managed_size_queue q JOIN gone ON q.parent=gone.path WHERE q.root=?
)
DELETE FROM managed_size_queue WHERE root=? AND path IN (SELECT path FROM gone)`,
		root, batch.Folder, batch.Visit, root, root); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE managed_size_queue SET attached=1 WHERE root=? AND parent=? AND attached=0",
		root, batch.Folder); err != nil {
		return err
	}
	if batch.Changed != "" {
		if err := moveManagedSizeChangesToChildren(ctx, tx, root, batch.Folder, batch.Discovered); err != nil {
			return err
		}
	}
	var size, pending int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(size),0), COALESCE(SUM(pending),0) FROM managed_size_queue WHERE root=? AND parent=?",
		root, batch.Folder).Scan(&size, &pending); err != nil {
		return err
	}
	size += batch.Entry.DirectBytes
	if _, err := tx.ExecContext(ctx, `UPDATE managed_size_queue
SET size=?, pending=?, direct_bytes=?, directory_modified=?, revision=MAX(revision+1,?), publication_generation=?,
    due=?, priority=0, changed='', checkpoint=NULL, publish=(?=0), diagnostic_checked_at=?
WHERE root=? AND path=?`, size, pending, batch.Entry.DirectBytes, batch.Entry.DirectoryModified.UnixNano(),
		batch.Entry.CalculatedAt.UnixNano(), batch.Generation, batch.NextDue.UnixNano(), pending, batch.Discovered.UnixNano(), root, batch.Folder); err != nil {
		return err
	}
	return rollUpManagedSize(ctx, tx, root, batch.Folder, size-oldSize, pending-oldPending, batch.Entry.CalculatedAt, batch.Generation)
}

func rollUpManagedSize(ctx context.Context, tx *sql.Tx, root, folder string, sizeDelta, pendingDelta int64, revision time.Time, generation string) error {
	if folder == root || sizeDelta == 0 && pendingDelta == 0 {
		return nil
	}
	for parent := path.Dir(folder); ; parent = path.Dir(parent) {
		if _, err := tx.ExecContext(ctx, `UPDATE managed_size_queue
SET size=size+?, pending=pending+?, revision=MAX(revision+1,?), publication_generation=?, publish=(pending+?=0 AND direct_bytes IS NOT NULL)
WHERE root=? AND path=?`, sizeDelta, pendingDelta, revision.UnixNano(), generation, pendingDelta, root, parent); err != nil {
			return err
		}
		if parent == root {
			return nil
		}
	}
}

// Changes may be reported before their directories are discovered. Move the
// matching requests down independently so two changed branches keep priority.
func moveManagedSizeChangesToChildren(ctx context.Context, tx *sql.Tx, root, folder string, due time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO managed_size_changes(root, folder, target)
SELECT q.root, q.path, c.target FROM managed_size_queue q JOIN managed_size_changes c
ON c.root=q.root AND c.folder=q.parent
WHERE q.root=? AND q.parent=? AND (c.target=q.path OR substr(c.target,1,length(q.path)+1)=q.path||'/')`, root, folder); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE managed_size_queue AS q
SET priority=1, due=MIN(due,?), checkpoint=NULL,
    changed=(SELECT target FROM managed_size_changes c WHERE c.root=q.root AND c.folder=q.path ORDER BY target LIMIT 1)
WHERE root=? AND parent=? AND EXISTS (SELECT 1 FROM managed_size_changes c WHERE c.root=q.root AND c.folder=q.path)`,
		due.UnixNano(), root, folder); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM managed_size_changes WHERE root=? AND folder=?", root, folder)
	return err
}

func (m *Manager) ManagedSizeTotalsToPublish(ctx context.Context, root, after string, limit int) ([]foldersizecache.CheckedTotal, error) {
	rows, err := m.store.db.QueryContext(ctx, `SELECT path, size, direct_bytes, directory_modified, revision, publication_generation FROM managed_size_queue
WHERE root=? AND publish=1 AND path>? ORDER BY path LIMIT ?`, root, after, limit)
	if err != nil {
		return nil, err
	}
	return readCheckedTotals(rows)
}

func (m *Manager) ManagedSizeTotalsToRestore(ctx context.Context, root string, limit int) ([]foldersizecache.CheckedTotal, error) {
	rows, err := m.store.db.QueryContext(ctx, `SELECT path, size, direct_bytes, directory_modified, revision, publication_generation FROM managed_size_queue
WHERE root=? AND pending=0 AND direct_bytes IS NOT NULL ORDER BY revision DESC, path LIMIT ?`, root, limit)
	if err != nil {
		return nil, err
	}
	return readCheckedTotals(rows)
}

func readCheckedTotals(rows *sql.Rows) ([]foldersizecache.CheckedTotal, error) {
	defer rows.Close()
	var totals []foldersizecache.CheckedTotal
	for rows.Next() {
		var total foldersizecache.CheckedTotal
		var modified, revision int64
		if err := rows.Scan(&total.Path, &total.Entry.Size, &total.Entry.DirectBytes, &modified, &revision, &total.Generation); err != nil {
			return nil, err
		}
		total.Entry.Successful, total.Entry.DirectBytesKnown = true, true
		total.Entry.DirectoryModified = time.Unix(0, modified)
		total.Revision = time.Unix(0, revision)
		totals = append(totals, total)
	}
	return totals, rows.Err()
}

func (m *Manager) AckManagedSizeTotals(ctx context.Context, root string, paths []string) error {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, folder := range paths {
		if _, err := tx.ExecContext(ctx, "UPDATE managed_size_queue SET publish=0 WHERE root=? AND path=?", root, folder); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func removeUnmanagedQueues(ctx context.Context, tx *sql.Tx, roots []string) error {
	rows, err := tx.QueryContext(ctx, "SELECT root FROM managed_size_queues")
	if err != nil {
		return err
	}
	defer rows.Close()
	var obsolete []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return err
		}
		if !slices.Contains(roots, root) {
			obsolete = append(obsolete, root)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, root := range obsolete {
		if _, err := tx.ExecContext(ctx, "DELETE FROM managed_size_queues WHERE root=?", root); err != nil {
			return err
		}
	}
	return nil
}
