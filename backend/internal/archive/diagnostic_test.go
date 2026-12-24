package archive

import (
	"os/exec"
	"strings"
	"testing"

	"webfile/internal/clienterror"
)

func TestArchiveDiagnosticKeepsTheCauseAndOmitsToolTranscript(t *testing.T) {
	processError := exec.Command("sh", "-c", "exit 2").Run()
	if processError == nil {
		t.Fatal("expected the test process to fail")
	}
	err := archiveToolFailure(processError, "CRC Failed : /private/archive.7z\npassword-here")
	detail := clienterror.Diagnostic(err)
	if !strings.Contains(detail, "CRC integrity check") || !strings.Contains(detail, "status 2") ||
		strings.Contains(detail, "/private") || strings.Contains(detail, "password-here") {
		t.Fatalf("unexpected archive detail: %q", detail)
	}
}
