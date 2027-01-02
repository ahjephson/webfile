// Package clienterror translates diagnostics into messages safe for API clients.
package clienterror

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"syscall"
)

type Message string

const FilesystemPermissionDenied = "filesystem_permission_denied"

const (
	Unknown                   Message = "The operation could not be completed. Please try again or contact your administrator."
	NotFound                  Message = "The file or folder no longer exists."
	Permission                Message = "You do not have permission to access this file or folder."
	Exists                    Message = "The destination already exists or has changed. Refresh the folder and try again."
	NoSpace                   Message = "There is not enough free disk space to complete the operation."
	Quota                     Message = "Your storage quota has been reached."
	ReadOnly                  Message = "The destination is read-only."
	InvalidPath               Message = "The file or folder path is not valid."
	NotDirectory              Message = "The selected destination is not a folder."
	TooLarge                  Message = "The file is too large to open in the editor."
	Cancelled                 Message = "The operation was cancelled."
	Timeout                   Message = "The operation timed out. Please try again."
	Incomplete                Message = "The transfer was interrupted. Please try again to resume it."
	UploadExpired             Message = "The partial upload expired. Select the file again to start over."
	Recovery                  Message = "Some files have been retained for recovery. Contact your administrator before retrying."
	Cleanup                   Message = "Cleanup could not be completed. Some files may remain; contact your administrator."
	Unavailable               Message = "Tasks are currently unavailable. Please try again."
	UndoChanged               Message = "Undo stopped because files or folders changed. Review the remaining items."
	UploadPrefixMismatch      Message = "The selected file does not match the partial upload. Select the original file or discard the partial upload in task history to start over."
	EditorExchangeUnavailable Message = "This filesystem cannot check for changes during replacement. Save a new file or choose Overwrite to replace the current file."

	ArchiveWithinSource      Message = "Choose an archive destination outside the folders being compressed."
	ArchiveDuplicateNames    Message = "Selected items share a name. Rename one or compress them separately."
	ArchiveInvalidName       Message = "A source item has a name that cannot be stored safely in an archive."
	ArchiveUnsupportedSource Message = "The selection contains a symbolic link or special file. Archive creation supports regular files and folders."
	ArchiveSourceChanged     Message = "A source file changed during compression. Review it and try again."
	ArchiveToolUnavailable   Message = "7-Zip is unavailable. Ask your administrator to check the archive tool configuration."
	ArchiveToolFailed        Message = "7-Zip could not complete the archive operation."
	ThumbnailToolUnavailable Message = "A video thumbnail tool (FFmpeg or ffprobe) is unavailable. Ask your administrator to check the installation."
	ThumbnailProbe           Message = "Could not read the video duration. The file may be damaged or unsupported."
	ThumbnailGenerate        Message = "FFmpeg could not generate a thumbnail from this video."
	ThumbnailPublish         Message = "Could not save the generated thumbnail to the cache."
	ThumbnailDiscovery       Message = "Video thumbnail discovery could not check every item."
	ThumbnailScanFailed      Message = "The folder thumbnail scan finished with errors."
	ThumbnailUnsupported     Message = "The file type does not support thumbnails."
	FolderSizeFailed         Message = "Could not calculate the folder size."
)

type diagnostic struct {
	text    string
	message Message
	cause   error
}

func (e *diagnostic) Error() string          { return e.text }
func (e *diagnostic) ClientMessage() Message { return e.message }
func (e *diagnostic) Unwrap() error          { return e.cause }

// New keeps an internal diagnostic and an explicitly selected public message.
func New(text string, message Message) error { return &diagnostic{text: text, message: message} }

// Wrap adds a public summary while preserving the typed cause.
func Wrap(err error, message Message) error {
	return &diagnostic{text: err.Error(), message: message, cause: err}
}

// Code identifies kernel access denials without treating application policy
// refusals or errors requiring recovery as candidates for elevation.
func Code(err error) string {
	if (errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)) && Text(err) == string(Permission) {
		return FilesystemPermissionDenied
	}
	return ""
}

func Text(err error) string {
	if err == nil {
		return ""
	}
	var friendly interface{ ClientMessage() Message }
	if errors.As(err, &friendly) {
		return Stored(string(friendly.ClientMessage()))
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return string(NotFound)
	case errors.Is(err, fs.ErrPermission):
		return string(Permission)
	case errors.Is(err, fs.ErrExist):
		return string(Exists)
	case errors.Is(err, syscall.ENOSPC):
		return string(NoSpace)
	case errors.Is(err, syscall.EDQUOT):
		return string(Quota)
	case errors.Is(err, syscall.EROFS):
		return string(ReadOnly)
	case errors.Is(err, syscall.ENOTDIR):
		return string(NotDirectory)
	case errors.Is(err, context.Canceled):
		return string(Cancelled)
	case errors.Is(err, context.DeadlineExceeded):
		return string(Timeout)
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return string(Incomplete)
	default:
		return string(Unknown)
	}
}

// Stored only accepts our fixed messages. Legacy persisted errors have lost
// their type information and must never be treated as safe diagnostic text.
func Stored(text string) string {
	switch Message(text) {
	case "", Unknown, NotFound, Permission, Exists, NoSpace, Quota, ReadOnly,
		InvalidPath, NotDirectory, TooLarge, Cancelled, Timeout, Incomplete, UploadExpired,
		Recovery, Cleanup, Unavailable, UndoChanged, UploadPrefixMismatch, EditorExchangeUnavailable, ArchiveWithinSource, ArchiveDuplicateNames,
		ArchiveInvalidName, ArchiveUnsupportedSource, ArchiveSourceChanged, ArchiveToolUnavailable, ArchiveToolFailed,
		ThumbnailToolUnavailable, ThumbnailProbe, ThumbnailGenerate, ThumbnailPublish, ThumbnailDiscovery, ThumbnailScanFailed, ThumbnailUnsupported, FolderSizeFailed:
		return text
	default:
		return string(Unknown)
	}
}
