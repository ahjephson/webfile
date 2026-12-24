package clienterror

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"syscall"
)

type explainedError struct {
	error
	detail string
}

func (e *explainedError) Unwrap() error { return e.error }

// WithDiagnostic attaches detail explicitly prepared for the affected user.
// Callers must pass trusted text and use virtual paths for user-visible files.
func WithDiagnostic(err error, detail string) error {
	return &explainedError{err, detail}
}

// Diagnostic exposes structured causes without copying arbitrary error text.
func Diagnostic(err error) string {
	var explanation *explainedError
	if errors.As(err, &explanation) {
		return explanation.detail
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Sprintf("The tool exited with status %d.", exit.ExitCode())
	}
	var sqlite interface{ Code() int }
	if errors.As(err, &sqlite) {
		return sqliteDiagnostic(sqlite.Code())
	}
	var errno syscall.Errno
	reason := ""
	switch {
	case errors.As(err, &errno):
		reason = errno.Error()
	case errors.Is(err, fs.ErrNotExist):
		reason = "no such file or directory"
	case errors.Is(err, fs.ErrPermission):
		reason = "permission denied"
	case errors.Is(err, fs.ErrExist):
		reason = "file already exists"
	}
	if reason != "" {
		var pathErr *fs.PathError
		var linkErr *os.LinkError
		switch {
		case errors.As(err, &pathErr):
			return fmt.Sprintf("%s: %s.", filesystemAction(pathErr.Op), reason)
		case errors.As(err, &linkErr):
			return fmt.Sprintf("%s: %s.", filesystemAction(linkErr.Op), reason)
		default:
			return reason
		}
	}
	if summary := Text(err); summary != string(Unknown) {
		return summary
	}
	return ""
}

func filesystemAction(op string) string {
	switch op {
	case "lstat", "stat", "fstat", "fstatat":
		return "Could not read file metadata"
	case "open", "openat", "openat2":
		return "Could not open the file or folder"
	case "read", "readdir", "readdirent":
		return "Could not read the file or folder"
	case "write", "pwrite":
		return "Could not write the file"
	case "rename", "renameat", "renameat2":
		return "Could not rename the file or folder"
	case "remove", "unlink", "unlinkat":
		return "Could not remove the file or folder"
	default:
		return "Filesystem operation failed"
	}
}

func sqliteDiagnostic(code int) string {
	switch code & 255 {
	case 5, 6:
		return fmt.Sprintf("SQLite database is busy or locked (code %d).", code)
	case 8:
		return fmt.Sprintf("SQLite database is read-only (code %d).", code)
	case 10:
		return fmt.Sprintf("SQLite reported a disk I/O error (code %d).", code)
	case 11:
		return fmt.Sprintf("SQLite database is corrupt (code %d).", code)
	case 13:
		return fmt.Sprintf("SQLite could not write because the disk is full (code %d).", code)
	case 14:
		return fmt.Sprintf("SQLite could not open the database (code %d).", code)
	default:
		return fmt.Sprintf("SQLite error code %d.", code)
	}
}
