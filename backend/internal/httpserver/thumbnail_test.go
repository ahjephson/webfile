package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/filesystem"
	"webfile/internal/operations"
)

func TestDiscoveryFailureRemainsInHistoryAfterRestart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged scanner")
	}
	target, root := testDownloadServer(t)
	defer target.files.Close()
	blocked := filepath.Join(root, "blocked")
	if err := os.Mkdir(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	db := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := operations.Open(db, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	NewWorker(target.files, nil, nil, nil, manager, t.TempDir())
	settings := target.files.ThumbnailSettings()
	settings.ScanVideoThumbnails = true
	if err := target.files.ConfigureThumbnails(settings); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		page, err := manager.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Failures) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("discovery failure was not recorded")
		}
		time.Sleep(25 * time.Millisecond)
	}
	settings.ScanVideoThumbnails = false
	if err := target.files.ConfigureThumbnails(settings); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := operations.Open(db, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	server := NewWorker(target.files, nil, nil, nil, reopened, t.TempDir())
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/fs/thumbnails/failures?search=Thumbnail+discovery", nil))
	var page operations.ThumbnailFailurePage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Failures) != 1 {
		t.Fatalf("history=%s, err=%v", response.Body, err)
	}
	failure := page.Failures[0]
	if failure.Phase != "discovering" || failure.Path != "/Files" ||
		!strings.Contains(failure.Diagnostic, "/Files/blocked") || !strings.Contains(failure.Diagnostic, "permission denied") ||
		strings.Contains(failure.Diagnostic, root) {
		t.Fatalf("unexpected discovery failure: %+v", failure)
	}
}

func TestFailedVideoThumbnailAppearsInJobHistory(t *testing.T) {
	for _, test := range []struct {
		phase, probe, ffmpeg, detail string
		summary                      clienterror.Message
	}{
		{phase: "probing", probe: "printf '%s: Invalid data found when processing input\\n' \"$7\" >&2\nexit 1\n",
			detail: "Invalid data found when processing input", summary: clienterror.ThumbnailProbe},
		{phase: "generating", probe: "printf '20\\n'\n",
			ffmpeg: "while [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = -i ]; then printf '%s: input opened\\n' \"$2\" >&2; break; fi\n  shift\ndone\nprintf \"Unknown encoder 'libwebp'\\n\" >&2\nexit 1\n",
			detail: "Unknown encoder 'libwebp'", summary: clienterror.ThumbnailGenerate},
	} {
		t.Run(test.phase, func(t *testing.T) {
			checkThumbnailHistoryDiagnostic(t, test.phase, test.probe, test.ffmpeg, test.detail, test.summary)
		})
	}
}

func checkThumbnailHistoryDiagnostic(t *testing.T, phase, probe, ffmpeg, detail string, summary clienterror.Message) {
	t.Helper()
	target, root := testDownloadServer(t)
	database := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := operations.Open(database, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	defer target.files.Close()
	tools := t.TempDir()
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(tools, "ffprobe"), []byte("#!/bin/sh\n"+probe), 0o700); err != nil {
		t.Fatal(err)
	}
	if ffmpeg != "" {
		if err := os.WriteFile(filepath.Join(tools, "ffmpeg"), []byte("#!/bin/sh\n"+ffmpeg), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "broken.mp4"), []byte{0, 1, 2, 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	server := NewWorker(target.files, nil, nil, nil, manager, t.TempDir())
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/fs/thumbnail?path=/Files/broken.mp4", nil))
	if response.Code != http.StatusAccepted {
		t.Fatalf("thumbnail request returned %d: %s", response.Code, response.Body)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		response = httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/fs/thumbnails/failures", nil))
		var body struct {
			Failures []operations.ThumbnailFailure `json:"failures"`
		}
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("history request returned %d: %s", response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Failures) == 1 {
			failure := body.Failures[0]
			if failure.Path != "/Files/broken.mp4" || failure.Phase != phase || failure.Error != string(summary) ||
				!strings.Contains(failure.Diagnostic, detail) || !strings.Contains(failure.Diagnostic, "[video file]") ||
				strings.Contains(failure.Diagnostic, root) {
				t.Fatalf("unexpected thumbnail failure: %+v", failure)
			}
			queued := httptest.NewRecorder()
			server.Handler().ServeHTTP(queued, httptest.NewRequest(http.MethodGet, "/api/fs/thumbnails/jobs", nil))
			var live struct {
				Jobs []filesystem.VideoThumbnailJob `json:"jobs"`
			}
			if err := json.Unmarshal(queued.Body.Bytes(), &live); err != nil || len(live.Jobs) != 1 ||
				live.Jobs[0].Diagnostic != failure.Diagnostic {
				t.Fatalf("live thumbnail job diagnostic: %s, err=%v", queued.Body, err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("failure not saved: %s", response.Body)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestThumbnailResponsesCannotBeCached(t *testing.T) {
	target, root := testDownloadServer(t)
	t.Cleanup(target.files.Close)
	picture := image.NewRGBA(image.Rect(0, 0, 8, 8))
	picture.Set(0, 0, color.RGBA{R: 255, A: 255})
	var data bytes.Buffer
	if err := png.Encode(&data, picture); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "picture.png"), data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	thumbnail, err := target.files.Thumbnail(context.Background(), "/Files/picture.png", 320, 320)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		etag string
	}{
		{name: "first request"},
		{name: "matching old validator", etag: thumbnail.ETag},
		{name: "wildcard validator", etag: "*"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/fs/thumbnail?path=%2FFiles%2Fpicture.png", nil)
			request.Header.Set("If-None-Match", test.etag)
			response := httptest.NewRecorder()
			target.thumbnail(response, request)
			if response.Code != http.StatusOK {
				t.Errorf("status = %d, want 200 with the full image", response.Code)
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
			}
			for _, header := range []string{"ETag", "Last-Modified"} {
				if value := response.Header().Get(header); value != "" {
					t.Errorf("unexpected %s: %q", header, value)
				}
			}
			if response.Header().Get("Content-Type") != "image/png" || !bytes.Equal(response.Body.Bytes(), thumbnail.Data) {
				t.Error("response did not contain the complete thumbnail")
			}
		})
	}
}

func TestThumbnailErrorsCannotBeCached(t *testing.T) {
	target, _ := testDownloadServer(t)
	t.Cleanup(target.files.Close)
	request := httptest.NewRequest(http.MethodGet, "/api/fs/thumbnail?path=%2FFiles%2Fmissing.png", nil)
	response := httptest.NewRecorder()
	target.thumbnail(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
}
