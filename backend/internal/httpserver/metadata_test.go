package httpserver

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"webfile/internal/filesystem"
)

func TestDetailsImagePropertiesAreOptInAndReadFresh(t *testing.T) {
	server, root := testDownloadServer(t)
	if err := os.Symlink("photo.PNG", filepath.Join(root, "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "invalid.png"), []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	readDetails := func(path string, properties bool) filesystem.Details {
		t.Helper()
		query := "/api/fs/details?path=/Files/" + path + "&refresh=false"
		if properties {
			query += "&properties=true"
		}
		result := httptest.NewRecorder()
		server.details(result, httptest.NewRequest(http.MethodGet, query, nil))
		if result.Code != http.StatusOK {
			t.Fatalf("details returned %d: %s", result.Code, result.Body.String())
		}
		if properties && result.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("properties response must use Cache-Control: no-store")
		}
		var details filesystem.Details
		if err := json.Unmarshal(result.Body.Bytes(), &details); err != nil {
			t.Fatal(err)
		}
		return details
	}

	for _, width := range []int{23, 31} {
		var payload bytes.Buffer
		if err := png.Encode(&payload, image.NewGray(image.Rect(0, 0, width, 17))); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "photo.PNG"), payload.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		details := readDetails("photo.PNG", true)
		if props := details.Properties; props == nil || props.Image == nil || props.Image.Width != width {
			t.Fatalf("expected current image width %d in %+v", width, details)
		}
	}
	if details := readDetails("photo.PNG", false); details.Properties != nil {
		t.Fatal("regular Details call included file properties")
	}
	for _, path := range []string{"invalid.png", "link.png"} {
		if details := readDetails(path, true); details.Properties != nil || details.Name != path {
			t.Fatalf("expected ordinary details only for %s, got %+v", path, details)
		}
	}
}
