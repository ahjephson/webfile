# WebFile 2.0.0-rc.3

WebFile 2.0 adds a dedicated **Jobs** view, automatic refresh for tracked folder sizes, and mouse drag selection in list and grid views.

## Changes in this candidate

- **Consolidated task notifications.** When many tasks finish close together, one notification updates as results arrive. Warnings and failures appear first, and **Task history** shows individual results.
- **Live status for large queues.** WebFile sends task completions separately from queue-position changes and refreshes status promptly after a missed update. This keeps the active count and notifications current during batches such as extracting hundreds of small archives.

## Archive extraction and file tasks

- **Extract archives from search.** Select archives in different folders and choose **Extract X archives…** to preview a named folder beside each source. Choose **One destination folder** to use a shared location.
- **Manage the file queue.** The top toolbar shows active and queued tasks. Reordering follows the visible file queue. The drawer and **Task history** include normal and elevated tasks, with a badge for elevated work.
- **Retry interrupted uploads.** Task history retains progress for expired partial uploads and tells you when to select the file again to start over.
- **Review cross-disk moves.** Moves and Undo report source items that were kept. WebFile preserves the current Undo if a new task cannot be queued.

## Jobs, thumbnails and folder sizes

- Open **Jobs** from the bottom toolbar for current background work and 30 days of history. The dialog remembers filters and position. **Clear history** previews how many finished jobs match your filters.
- Choose **Jobs → Actions → Generate video thumbnails** to scan a folder and its subfolders. WebFile skips valid cached previews and gives browsing requests priority.
- Turn on **Automatically refresh folder sizes** in Settings, then use **Calculate size** to track a folder. WebFile prioritizes known changes and resumes queued checks after a restart. The **Folder sizes** tab shows saved totals, progress and warnings.
- Automatic size updates reach both visible panes and affected search results. Successful rechecks clear warnings for the folders they cover. Saving automatic sizing in Settings refreshes the visible pane.
- Pause individual thumbnail and folder-size jobs from **Jobs**, or suspend the worker from **Jobs → Actions**. Completed manual subfolder totals are retained when a scan is cancelled. A manual calculation of a tracked subfolder updates its managed parents without rescanning them.

## Selection and elevated transfers

- Drag from empty space in list or grid view to select items. Hold Shift to add items, Ctrl or Command to toggle items, or press Escape to cancel.
- Copies and moves already in progress can finish after elevation expires. Starting new elevated work requires reauthentication. Manually dropping access still stops elevated work.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates its SQLite databases automatically and preserves the configured folder-size cache backend and lookup mode. Memory remains the default.
- Administrators can tune background verification with `folder_sizes.refresh_entries_per_second` (default `512`) and `folder_sizes.refresh_batch_duration` (default `1s`).
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
