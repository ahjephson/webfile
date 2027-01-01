package operations

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"modernc.org/sqlite"
	"webfile/internal/clienterror"
)

const thumbnailFailureLifetime = 30 * 24 * time.Hour

type ThumbnailFailure struct {
	ID          string    `json:"id"`
	ScanParent  string    `json:"scan_parent,omitempty"`
	Path        string    `json:"path"`
	Phase       string    `json:"phase"`
	Error       string    `json:"error"`
	Diagnostic  string    `json:"diagnostic,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
	Occurrences int       `json:"occurrences"`
}

type ThumbnailFailureCursor struct {
	UpdatedAt time.Time `json:"updated_at"`
	Path      string    `json:"path"`
}

type ThumbnailFailurePage struct {
	Failures []ThumbnailFailure      `json:"failures"`
	Next     *ThumbnailFailureCursor `json:"next,omitempty"`
	AsOf     time.Time               `json:"as_of"`
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("webfile_thumbnail_matches", 4, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		name, phase, search, locale := args[0].(string), args[1].(string), args[2].(string), args[3].(string)
		label := "Video thumbnail"
		displayName := path.Base(name)
		if phase == "discovering" {
			label = "Thumbnail discovery"
			if name == "/" {
				displayName = "All folders"
			}
		}
		return strings.Contains(thumbnailSearchLower(locale).String(label+" · "+displayName+" "+name), search), nil
	})
}

func thumbnailSearchLower(locale string) cases.Caser {
	base, _, _ := strings.Cut(locale, "-")
	switch strings.ToLower(base) {
	case "tr":
		return cases.Lower(language.Turkish)
	case "az":
		return cases.Lower(language.Azerbaijani)
	case "lt":
		return cases.Lower(language.Lithuanian)
	default:
		return cases.Lower(language.Und)
	}
}

func (m *Manager) RecordThumbnailFailure(failure ThumbnailFailure) error {
	if m.store == nil {
		return nil
	}
	tx, err := m.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM thumbnail_failures WHERE updated_at < ?`,
		failure.UpdatedAt.Add(-thumbnailFailureLifetime).UnixNano()); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO thumbnail_failures (path, id, scan_parent, phase, error, diagnostic, updated_at, occurrences)
VALUES (?, ?, ?, ?, ?, ?, ?, 1)
ON CONFLICT(path) DO UPDATE SET id = excluded.id, phase = excluded.phase, error = excluded.error,
    scan_parent = COALESCE(NULLIF(excluded.scan_parent, ''), thumbnail_failures.scan_parent),
    diagnostic = excluded.diagnostic, updated_at = excluded.updated_at, occurrences = thumbnail_failures.occurrences + 1
WHERE excluded.updated_at > thumbnail_failures.updated_at`,
		failure.Path, failure.ID, failure.ScanParent, failure.Phase, clienterror.Stored(failure.Error), failure.Diagnostic, failure.UpdatedAt.UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

const thumbnailFailurePageSize = 100

func (m *Manager) ListThumbnailFailures(ctx context.Context, search, locale string, oldest bool, cursor *ThumbnailFailureCursor, asOf time.Time) (ThumbnailFailurePage, error) {
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	}
	page := ThumbnailFailurePage{Failures: []ThumbnailFailure{}, AsOf: asOf}
	if m.store == nil {
		return page, nil
	}
	comparison, order := "<", "DESC"
	if oldest {
		comparison, order = ">", "ASC"
	}
	query := `
SELECT id, path, scan_parent, phase, error, diagnostic, updated_at, occurrences FROM thumbnail_failures
WHERE updated_at BETWEEN ? AND ?`
	args := []any{time.Now().Add(-thumbnailFailureLifetime).UnixNano(), asOf.UnixNano()}
	if cursor != nil {
		query += " AND (updated_at, path) " + comparison + " (?, ?)"
		args = append(args, cursor.UpdatedAt.UnixNano(), cursor.Path)
	}
	if search = strings.TrimSpace(search); search != "" {
		query += " AND webfile_thumbnail_matches(path, phase, ?, ?)"
		args = append(args, thumbnailSearchLower(locale).String(search), locale)
	}
	query += " ORDER BY updated_at " + order + ", path " + order + " LIMIT ?"
	rows, err := m.store.db.QueryContext(ctx, query, append(args, thumbnailFailurePageSize+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var failure ThumbnailFailure
		var timestamp int64
		if err := rows.Scan(&failure.ID, &failure.Path, &failure.ScanParent, &failure.Phase, &failure.Error, &failure.Diagnostic, &timestamp, &failure.Occurrences); err != nil {
			return page, err
		}
		failure.UpdatedAt = time.Unix(0, timestamp).UTC()
		failure.Error = clienterror.Stored(failure.Error)
		page.Failures = append(page.Failures, failure)
	}
	if len(page.Failures) > thumbnailFailurePageSize {
		page.Failures = page.Failures[:thumbnailFailurePageSize]
		last := page.Failures[len(page.Failures)-1]
		page.Next = &ThumbnailFailureCursor{UpdatedAt: last.UpdatedAt, Path: last.Path}
	}
	return page, rows.Err()
}

func (m *Manager) DismissThumbnailFailure(ctx context.Context, id string, updatedAt time.Time) (string, error) {
	if m.store == nil {
		return "", nil
	}
	var path string
	err := m.store.db.QueryRowContext(ctx, `DELETE FROM thumbnail_failures WHERE id = ? AND updated_at <= ? RETURNING path`, id, updatedAt.UnixNano()).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return path, err
}
