# WebFile 2.0.0

WebFile 2.0 brings together the changes since 1.19.0. It adds a dedicated place to manage background jobs, keeps calculated folder sizes up to date, and brings mouse drag selection to list and grid views.

## Tasks and Jobs

- The top toolbar opens the queue for active and queued file tasks. Normal and elevated tasks appear together in the queue and in **Task history**, with an **Elevated** badge on privileged work. The bottom toolbar shows the background job count and opens **Jobs**.
- The Tasks dialog remembers your filters, selected entry, and scroll position. **Clear history** shows how many finished jobs match the current filters and asks for confirmation. Jobs history is kept for 30 days.
- Failure details in the regular worker's history survive a restart. Elevated background job diagnostics are available while that worker is active. Video thumbnail failures include relevant FFmpeg or ffprobe output with sensitive paths and URLs redacted. File task history identifies the phase and known cause of a failure. Folder-size diagnostics show which entries were omitted and why, with examples for large reports.

## Background maintenance

- Open **Jobs → Actions → Generate video thumbnails** to pick a folder. WebFile scans its subfolders in the background, reuses valid cached thumbnails, and gives foreground requests priority.
- Turn on **Automatically refresh folder sizes** in Settings, then use **Calculate size** on the folders you want to track. WebFile verifies changed branches and checks tracked folders periodically in small batches. After a worker restart, it begins a fresh check in batches so changes made while it was offline can be picked up. When a child total changes, WebFile updates the parent as soon as it has enough information. The **Folder sizes** tab shows the saved total, refresh status, and diagnostics for a folder you pick. Turning refresh off preserves the tracked folders.
- **Jobs → Actions** lets you suspend and resume background thumbnail generation and folder-size refresh independently. Suspension survives a worker restart. Browsing can still request thumbnails, and manual **Calculate size** remains available.
- Manual size calculations save completed subfolders as they go. If you cancel, the totals already cached remain available. SQLite retains those totals across worker restarts. The root total updates when the scan finishes.

## Browsing and file operations

- Drag from empty space to select files and folders in list or grid view. Hold Shift to add to the selection, or Ctrl (Command on macOS) to toggle items in the box. Press Escape to cancel. The view scrolls as you drag near its edge.
- Copies and moves already running with elevated access can finish after automatic expiry. New elevated requests require reauthentication. Manually dropping access stops elevated work and asks for acknowledgement when tasks are still running.
- Cross-disk moves and Undo report source items they had to keep. WebFile saves tasks before they start and preserves the available Undo if a new task cannot be queued.
- Recursive deletion reports when an excluded path prevents it from proceeding. Abandoned uploads expire after seven days of inactivity and can be retried. Archive extraction rolls back cancellation accepted before its output is committed. After a worker crash, WebFile removes registered compression staging files and temporary inputs. Elevated cleanup depends on the worker's private state surviving.
- Spreadsheet charts recover missing category labels when worksheet data is complete and keep their saved points when it is incomplete.

## Upgrading from 1.19.0

- Existing configuration can be kept. WebFile updates its SQLite databases automatically. The folder-size cache still defaults to memory, and existing SQLite configurations continue to use their configured lookup mode.
- Administrators can tune automatic folder-size refresh with `folder_sizes.refresh_entries_per_second` (default `512`) and `folder_sizes.refresh_batch_duration` (default `1s`). These settings apply to background verification. The duration is checked between filesystem calls.
- The packaged build targets Linux AMD64 and uses glibc, Linux-PAM, and systemd for the supplied deployment. Archives use `7zz` or `7z`. Video thumbnails require `ffmpeg` and `ffprobe`.
