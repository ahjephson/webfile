# WebFile 2.0.0

WebFile 2.0 adds a dedicated **Jobs** view, automatic refresh for the folder sizes you track, and mouse drag selection in list and grid views.

## See and manage background work

- **Unified Tasks.** The top toolbar shows active and queued file tasks. The queue and **Task history** show normal and elevated work together, with a badge for elevated tasks.
- **Jobs at a glance.** Open **Jobs** from the bottom toolbar to see progress and 30 days of history. The dialog remembers your filters and position. **Clear history** previews how many finished jobs match your filters before you remove them.
- **Find out what failed.** Task history shows which step failed and why. Thumbnail failures include relevant FFmpeg or ffprobe output with sensitive paths and URLs redacted. Folder-size diagnostics explain which entries were omitted. Regular job diagnostics survive a worker restart. Elevated background job diagnostics are available during the elevated session.

## Generate thumbnails and keep folder sizes current

- **Generate video thumbnails for a folder.** Choose **Jobs → Actions → Generate video thumbnails** and pick a folder. WebFile scans its subfolders in the background, skips valid cached thumbnails, and gives browsing requests priority.
- **Track folder sizes.** Turn on **Automatically refresh folder sizes** in Settings, then use **Calculate size** on a folder. WebFile checks the tree in small batches, including after a restart, and updates parent totals as enough child results become available. The **Folder sizes** tab shows saved totals, refresh status, and any warnings. Turning refresh off keeps the tracked folders.
- **Pause background work.** Suspend thumbnail generation and folder-size refresh independently from **Jobs → Actions**. Suspension survives a restart. Manual calculations and thumbnails requested while browsing remain available.
- **Keep partial scan results.** Manual calculations cache each subfolder as it finishes. If you cancel, those totals stay available. SQLite retains them across worker restarts. The selected folder gets its new total when the scan finishes.

## Select files and finish transfers

- **Drag to select.** Start from empty space in list or grid view. Hold Shift to add items, Ctrl (Command on macOS) to toggle items, or press Escape to cancel. The view scrolls when you drag near an edge.
- **Keep elevated transfers running.** Copies and moves already in progress can finish after elevation expires. Starting new elevated work requires reauthentication. Manually dropping access still stops elevated work, with an extra confirmation when tasks are running.
- **Clearer cross-disk move results.** Moves and Undo report source items that were kept. WebFile saves tasks before they start and preserves the current Undo if a new task cannot be queued.

Other fixes cover excluded paths during recursive deletion, expiry and retry of abandoned uploads, archive cancellation and cleanup after a crash, and missing spreadsheet chart labels. Elevated archive cleanup requires the worker's private state to survive.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates its SQLite databases automatically and preserves the configured folder-size cache backend and lookup mode. Memory remains the default.
- Administrators can tune background verification with `folder_sizes.refresh_entries_per_second` (default `512`) and `folder_sizes.refresh_batch_duration` (default `1s`). WebFile checks the time budget between filesystem calls.
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
