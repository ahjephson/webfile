# WebFile 1.20.0-rc.6

## Changes since rc.5

- Managed folder sizes use bounded, resumable batches for periodic and restart checks. Parent totals update as child batches finish, and known changes invalidate saved progress when necessary. Administrators can tune the refresh budget. The defaults are one second per batch and 512 entries per second.
- Cross-disk moves and Undo report any source items they had to keep. WebFile saves tasks before starting them and preserves the available Undo if a new task cannot be queued.
- Recursive deletion blocks folders that contain an excluded path and explains why in Task history.
- Cancelling a thumbnail job while its source changes no longer crashes the worker. Abandoned uploads expire after seven days of inactivity, show the reason in history, and can be retried.
- Extraction rolls back cancellation accepted before the archive contents are committed. After a worker crash, WebFile cleans up registered ZIP and 7z staging, including temporary inputs for encrypted archives. Elevated cleanup requires the worker's private runtime state to survive.
- Calculate size follows the 30-day Jobs retention policy, keeping space in Task history for file operations.
