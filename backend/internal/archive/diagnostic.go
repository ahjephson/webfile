package archive

import (
	"fmt"
	"strings"

	"webfile/internal/clienterror"
)

// Archive tool output can contain paths and password material. Classify known
// messages and retain the process result without exposing the raw transcript.
func archiveToolFailure(err error, output string, passwordUsed bool) error {
	lower := strings.ToLower(output)
	var reason string
	switch {
	case strings.Contains(lower, "no space left"):
		reason = "There is not enough free disk space."
	case strings.Contains(lower, "permission denied") || strings.Contains(lower, "access is denied"):
		reason = "The archive tool was denied access to an input or output."
	case strings.Contains(lower, "unsupported method"):
		reason = "The archive uses a compression method this version of 7-Zip does not support."
	case strings.Contains(lower, "crc failed") || strings.Contains(lower, "crc error"):
		reason = "The archive failed its CRC integrity check."
	case strings.Contains(lower, "unexpected end"):
		reason = "The archive ended unexpectedly. Check that the file and all volumes are complete."
	case strings.Contains(lower, "headers error"):
		reason = "7-Zip could not read the archive headers."
	case strings.Contains(lower, "can not open the file as archive") || strings.Contains(lower, "cannot open as archive"):
		reason = "7-Zip could not read the file as an archive."
	case strings.Contains(lower, "data error"):
		reason = "7-Zip could not decode data in the archive."
	}
	if cause := clienterror.Diagnostic(err); cause != "" {
		if reason == "" {
			reason = cause
		} else {
			reason += " " + cause
		}
	}
	internal := fmt.Errorf("archive tool failed: %w", err)
	if !passwordUsed && strings.TrimSpace(output) != "" {
		internal = fmt.Errorf("%w: %s", internal, sanitizeToolError(output))
	}
	return clienterror.WithDiagnostic(clienterror.Wrap(internal, clienterror.ArchiveToolFailed), reason)
}

type archiveDiagnosticTail struct{ strings.Builder }

func (tail *archiveDiagnosticTail) Write(p []byte) (int, error) {
	appendLimited(&tail.Builder, string(p), 8192)
	return len(p), nil
}
