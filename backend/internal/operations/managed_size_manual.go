package operations

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"

	"webfile/internal/foldersizecache"
)

func (m *Manager) clearInterruptedManagedSizeScans() error {
	_, err := m.store.db.Exec("DELETE FROM managed_size_manual_totals")
	return err
}

func (m *Manager) StageManagedSizeScan(ctx context.Context, id string, totals []foldersizecache.CheckedTotal) error {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO managed_size_manual_totals(scan,path,parent,size,direct_bytes,directory_modified)
VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, total := range totals {
		if _, err := stmt.ExecContext(ctx, id, total.Path, path.Dir(total.Path), total.Entry.Size, total.Entry.DirectBytes,
			total.Entry.DirectoryModified.UnixNano()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (m *Manager) DiscardManagedSizeScan(ctx context.Context, id string) error {
	_, err := m.store.db.ExecContext(ctx, "DELETE FROM managed_size_manual_totals WHERE scan=?", id)
	return err
}

// ApplyManagedSizeScan replaces one complete branch and applies its change
// to the contribution already recorded by each ancestor.
func (m *Manager) ApplyManagedSizeScan(ctx context.Context, scan foldersizecache.ManualSizeScan) error {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var size int64
	if err := tx.QueryRowContext(ctx, "SELECT size FROM managed_size_manual_totals WHERE scan=? AND path=?", scan.ID, scan.Folder).Scan(&size); err != nil {
		return err
	}
	if err := attachManualSizeAncestors(ctx, tx, scan); err != nil {
		return err
	}
	var oldSize, oldPending, seen int64
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN attached THEN size ELSE 0 END,
CASE WHEN attached THEN pending ELSE 0 END, seen FROM managed_size_queue WHERE root=? AND path=?`, scan.Root, scan.Folder).
		Scan(&oldSize, &oldPending, &seen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	lower, upper := scan.Folder+"/", scan.Folder+"0"
	if _, err := tx.ExecContext(ctx, `DELETE FROM managed_size_queue WHERE root=? AND
(path=? OR (path>=? AND path<?))`, scan.Root, scan.Folder, lower, upper); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO managed_size_queue
(root,path,parent,attached,seen,due,size,pending,direct_bytes,directory_modified,revision,publication_generation)
SELECT ?,path,CASE WHEN path=? THEN '' ELSE parent END,1,CASE WHEN path=? THEN ? ELSE 0 END,?,
       size,0,direct_bytes,directory_modified,?,?
FROM managed_size_manual_totals WHERE scan=?`, scan.Root, scan.Root, scan.Folder, seen, scan.Due.UnixNano(),
		scan.Finished.UnixNano(), scan.Generation, scan.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM managed_size_changes WHERE root=? AND
(target=? OR (target>=? AND target<?))`, scan.Root, scan.Folder, lower, upper); err != nil {
		return err
	}
	for parent := scan.Folder; parent != scan.Root; {
		parent = path.Dir(parent)
		// Its saved enumeration may contain a child the manual walk just
		// removed or added. The next check must start with a fresh cursor.
		if _, err := tx.ExecContext(ctx, `UPDATE managed_size_queue AS q SET checkpoint=NULL,
changed=COALESCE((SELECT target FROM managed_size_changes c WHERE c.root=q.root AND c.folder=q.path LIMIT 1),''),
due=CASE WHEN priority=1 AND direct_bytes IS NOT NULL AND
    NOT EXISTS(SELECT 1 FROM managed_size_changes c WHERE c.root=q.root AND c.folder=q.path) THEN ? ELSE due END,
priority=CASE WHEN EXISTS(SELECT 1 FROM managed_size_changes c WHERE c.root=q.root AND c.folder=q.path) THEN priority ELSE 0 END
WHERE root=? AND path=?`, scan.Due.UnixNano(), scan.Root, parent); err != nil {
			return err
		}
	}
	if err := rollUpManagedSize(ctx, tx, scan.Root, scan.Folder, size-oldSize, -oldPending, scan.Finished, scan.Generation); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM managed_size_manual_totals WHERE scan=?", scan.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func attachManualSizeAncestors(ctx context.Context, tx *sql.Tx, scan foldersizecache.ManualSizeScan) error {
	var missing []string
	for folder := scan.Folder; folder != scan.Root; {
		folder = path.Dir(folder)
		if folder == scan.Root {
			break
		}
		if folder == "/" || folder == "." {
			return errors.New("manual folder is outside the managed root")
		}
		var attached bool
		err := tx.QueryRowContext(ctx, "SELECT attached FROM managed_size_queue WHERE root=? AND path=?", scan.Root, folder).Scan(&attached)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if attached {
			break
		}
		missing = append(missing, folder)
	}
	slices.Reverse(missing)
	for _, folder := range missing {
		if _, err := tx.ExecContext(ctx, `INSERT INTO managed_size_queue(root,path,parent,attached,due) VALUES(?,?,?,1,0)
ON CONFLICT(root,path) DO UPDATE SET attached=1`, scan.Root, folder, path.Dir(folder)); err != nil {
			return err
		}
		if err := rollUpManagedSize(ctx, tx, scan.Root, folder, 0, 1, scan.Finished, scan.Generation); err != nil {
			return err
		}
	}
	return nil
}
