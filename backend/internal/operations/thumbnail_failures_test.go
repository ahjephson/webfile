package operations

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"webfile/internal/clienterror"
)

func TestThumbnailFailureHistorySurvivesReopenAndSanitizesDiagnostics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := Open(path, 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	failure := ThumbnailFailure{
		ID: "first", Path: "/Files/video.mp4", Phase: "generating",
		Error: "/private/server/path: ffmpeg stderr", UpdatedAt: time.Now().UTC().Add(-time.Second),
	}
	if err := manager.RecordThumbnailFailure(failure); err != nil {
		t.Fatal(err)
	}
	page, err := manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures := page.Failures
	if err != nil || len(failures) != 1 || failures[0].Error != string(clienterror.Unknown) {
		t.Fatalf("failures=%+v err=%v", failures, err)
	}
	failure.ID, failure.Error = "retry", string(clienterror.ThumbnailProbe)
	failure.ScanParent = "thumbnail-scan"
	failure.Diagnostic = "ffprobe: exit status 1\n[video file]: Invalid data found when processing input"
	failure.UpdatedAt = failure.UpdatedAt.Add(time.Millisecond)
	if err := manager.RecordThumbnailFailure(failure); err != nil {
		t.Fatal(err)
	}
	failure.ID = "individual-retry"
	failure.ScanParent = ""
	failure.UpdatedAt = failure.UpdatedAt.Add(time.Millisecond)
	if err := manager.RecordThumbnailFailure(failure); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	manager, err = Open(path, 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	page, err = manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures = page.Failures
	failure.ScanParent = "thumbnail-scan"
	failure.Occurrences = 3
	if err != nil || len(failures) != 1 || failures[0] != failure {
		t.Fatalf("failures=%+v err=%v want=%+v", failures, err, failure)
	}
	if _, err := manager.DismissThumbnailFailure(t.Context(), failure.ID, failure.UpdatedAt.Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	page, err = manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures = page.Failures
	if err != nil || len(failures) != 1 {
		t.Fatalf("an older dismissal removed a newer failure: %v, err=%v", failures, err)
	}
	if path, err := manager.DismissThumbnailFailure(t.Context(), failure.ID, failure.UpdatedAt); err != nil || path != failure.Path {
		t.Fatalf("dismissed path = %q, err = %v", path, err)
	}
	page, err = manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures = page.Failures
	if err != nil || len(failures) != 0 {
		t.Fatalf("dismissed failure remained: %v, err=%v", failures, err)
	}
}

func TestThumbnailFailureDiagnosticMigratesExistingHistory(t *testing.T) {
	database := filepath.Join(t.TempDir(), "tasks.db")
	store, err := OpenStore(database)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Second).UnixNano()
	if _, err := store.db.Exec(`ALTER TABLE thumbnail_failures DROP COLUMN diagnostic`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`ALTER TABLE thumbnail_failures DROP COLUMN scan_parent`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO thumbnail_failures VALUES (?, ?, ?, ?, ?, ?)`,
		"/Files/old.mp4", "old", "generating", string(clienterror.ThumbnailGenerate), now, 3); err != nil {
		t.Fatal(err)
	}
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := Open(database, 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	page, err := manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	if err != nil || len(page.Failures) != 1 {
		t.Fatalf("history=%+v, error=%v", page, err)
	}
	failure := page.Failures[0]
	if failure.Error != string(clienterror.ThumbnailGenerate) || failure.Diagnostic != "" || failure.ScanParent != "" || failure.Occurrences != 3 {
		t.Fatalf("legacy failure changed: %+v", failure)
	}
}

func TestThumbnailFailureHistoryRetention(t *testing.T) {
	manager, err := Open(filepath.Join(t.TempDir(), "tasks.db"), 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	now := time.Now().Add(-time.Minute)
	const recentFailures = 201
	for index := 0; index < recentFailures; index++ {
		failure := ThumbnailFailure{Path: fmt.Sprintf("/Files/%d.mp4", index), UpdatedAt: now.Add(time.Duration(index) * time.Millisecond)}
		if err := manager.RecordThumbnailFailure(failure); err != nil {
			t.Fatal(err)
		}
	}
	page, err := manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures := page.Failures
	if err != nil || len(failures) != thumbnailFailurePageSize || page.Next == nil || failures[0].Path != "/Files/200.mp4" {
		t.Fatalf("unexpected first page of %d failures, err=%v", len(failures), err)
	}
	for cursor := page.Next; cursor != nil; cursor = page.Next {
		page, err = manager.ListThumbnailFailures(t.Context(), "", "", false, cursor, page.AsOf)
		if err != nil {
			t.Fatal(err)
		}
		failures = append(failures, page.Failures...)
	}
	if len(failures) != recentFailures || failures[len(failures)-1].Path != "/Files/0.mp4" {
		t.Fatalf("retained %d failures, err=%v", len(failures), err)
	}
	if _, err := manager.store.db.Exec(`UPDATE thumbnail_failures SET updated_at = ?`, now.Add(-31*24*time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	page, err = manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures = page.Failures
	if err != nil || len(failures) != 0 {
		t.Fatalf("expired failures=%+v err=%v", failures, err)
	}
	if err := manager.RecordThumbnailFailure(ThumbnailFailure{Path: "/Files/new.mp4", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := manager.store.db.QueryRow(`SELECT COUNT(*) FROM thumbnail_failures`).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("stored %d failures after expiry cleanup, err=%v", stored, err)
	}
}

func TestThumbnailFailurePageSearchAndStableCursor(t *testing.T) {
	manager, err := Open(filepath.Join(t.TempDir(), "tasks.db"), 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	now := time.Now().Add(-time.Minute)
	for index := range thumbnailFailurePageSize + 1 {
		failure := ThumbnailFailure{Path: fmt.Sprintf("/Files/Épisode-%03d.mp4", index), UpdatedAt: now}
		if err := manager.RecordThumbnailFailure(failure); err != nil {
			t.Fatal(err)
		}
	}
	for _, oldest := range []bool{false, true} {
		page, err := manager.ListThumbnailFailures(t.Context(), "ÉPISODE", "", oldest, nil, time.Time{})
		if err != nil || page.Next == nil || len(page.Failures) != thumbnailFailurePageSize {
			t.Fatalf("first page: %d results, next=%v, err=%v", len(page.Failures), page.Next, err)
		}
		last, err := manager.ListThumbnailFailures(t.Context(), "épisode", "", oldest, page.Next, page.AsOf)
		if err != nil || last.Next != nil || len(last.Failures) != 1 || last.Failures[0].Path == page.Next.Path {
			t.Fatalf("last page: %+v, err=%v", last, err)
		}
	}
}

func TestThumbnailFailureSearchUsesBrowserCaseRules(t *testing.T) {
	manager, err := Open(filepath.Join(t.TempDir(), "tasks.db"), 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	for _, path := range []string{"/Files/ΟΣ/greek.mp4", "/Files/ISIK/video.mp4", "/Files/İSİK/other.mp4"} {
		if err := manager.RecordThumbnailFailure(ThumbnailFailure{Path: path, UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ search, locale, want string }{
		{"ος/", "en-GB", "/Files/ΟΣ/greek.mp4"},
		{"ısık/", "tr-TR", "/Files/ISIK/video.mp4"},
		{"i\u0307si\u0307k/", "en-GB", "/Files/İSİK/other.mp4"},
	} {
		page, err := manager.ListThumbnailFailures(t.Context(), test.search, test.locale, false, nil, time.Time{})
		if err != nil || len(page.Failures) != 1 || page.Failures[0].Path != test.want {
			t.Errorf("query %q (%s): failures=%+v, err=%v", test.search, test.locale, page.Failures, err)
		}
	}
}
