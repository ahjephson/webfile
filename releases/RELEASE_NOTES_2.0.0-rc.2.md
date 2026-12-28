# WebFile 2.0.0-rc.2

WebFile 2.0 adds a dedicated **Jobs** view, automatic refresh for tracked folder sizes, and mouse drag selection in list and grid views.

## Changes in this candidate

- **Extract archives from search.** Select archives in different folders and choose **Extract X archives…** to preview a named folder beside each source. Choose **One destination folder** to extract them to a shared location.
- **Reorder file tasks.** Moving a queued file task up or down now follows the order in the visible queue.
- **Recognize expired uploads.** Task history preserves progress for expired partial uploads and tells you to select the file again to start over.
- **See updated folder totals.** Published totals refresh both visible panes and affected search results. Saving automatic sizing in Settings refreshes the visible pane, including when only the right pane is open.
- **Clear resolved size warnings.** Successful automatic rechecks clear warnings for the folders they cover. Warnings for folders that still need attention stay visible.

## Jobs, thumbnails and folder sizes

- The top toolbar shows active and queued file tasks. **Task history** combines normal and elevated work and marks elevated tasks with a badge.
- Open **Jobs** from the bottom toolbar for current background work and 30 days of history. The dialog remembers filters and position. **Clear history** previews how many finished jobs match your filters.
- Choose **Jobs → Actions → Generate video thumbnails** to scan a folder and its subfolders. The worker skips valid cached previews and gives browsing requests priority.
- Turn on **Automatically refresh folder sizes** in Settings, then use **Calculate size** to track a folder. WebFile prioritizes known changes and resumes queued checks after a restart. The **Folder sizes** tab shows saved totals, progress and warnings.
- Pause individual thumbnail and folder-size jobs from **Jobs**, or suspend the worker from **Jobs → Actions**. Completed manual subfolder totals are retained when a scan is cancelled. A manual calculation of a tracked subfolder updates its managed parents without rescanning them.

## Selection and transfers

- Drag from empty space to select files in list or grid view. Hold Shift to add items, Ctrl or Command to toggle items, or press Escape to cancel.
- Copies and moves already in progress can finish after elevation expires. Starting new elevated work requires reauthentication. Manually dropping access still stops elevated work.
- Cross-disk moves and Undo report source items that were kept. WebFile preserves the current Undo if a new task cannot be queued.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates its SQLite databases automatically and preserves the configured folder-size cache backend and lookup mode. Memory remains the default.
- Administrators can tune background verification with `folder_sizes.refresh_entries_per_second` (default `512`) and `folder_sizes.refresh_batch_duration` (default `1s`).
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
