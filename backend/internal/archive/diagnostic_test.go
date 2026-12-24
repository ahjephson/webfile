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
	err := archiveToolFailure(processError, "CRC Failed : /private/archive.7z\npassword-here", true)
	detail := clienterror.Diagnostic(err)
	if !strings.Contains(detail, "CRC integrity check") || !strings.Contains(detail, "status 2") ||
		strings.Contains(detail, "/private") || strings.Contains(detail, "password-here") {
		t.Fatalf("unexpected archive detail: %q", detail)
	}
	if strings.Contains(err.Error(), "password-here") {
		t.Fatalf("password material reached the server error: %v", err)
	}
	const unclassified = "Unrecognized error while reading /private/archive.7z"
	err = archiveToolFailure(processError, unclassified, false)
	if !strings.Contains(err.Error(), unclassified) || strings.Contains(clienterror.Diagnostic(err), "/private") {
		t.Fatalf("unexpected public/private archive diagnostic split: %v / %s", err, clienterror.Diagnostic(err))
	}
}
