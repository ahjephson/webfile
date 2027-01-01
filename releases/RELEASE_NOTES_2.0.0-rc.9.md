# WebFile 2.0.0-rc.9

## Changes in this candidate

- **Use the same layout across the Tasks modal.** Task history, Jobs, and Folder sizes share compact rows with single-line paths. Jobs keep their groups and completion times, and the wider list leaves more room for paths. Select a row to see its full path and details. On narrow screens, **Back to results** returns to the selected row.
- **Avoid duplicate thumbnail downloads.** Image tiles and the gallery use one request per thumbnail, and the gallery keeps its download queue bounded.
- **Harden file-handle and test-proxy behavior.** Linux file handles use names derived from their open descriptors. The browser test proxy forwards requests to its configured upstream.
- **Update Go and frontend dependencies.** This candidate also updates the GitHub Actions used for validation and the documentation site.

## Highlights since 1.19.0

- **Manage background work.** The **Jobs** view shows active work and 30 days of history. Pause individual thumbnail and folder-size jobs, or suspend their workers from **Jobs → Workers**.
- **Keep folder sizes current.** Enable **Automatically refresh folder sizes** in Settings, then use **Calculate size** to track a folder. WebFile scans newly added branches directly and keeps the job status steady while checks are queued.
- **Extract archives from search.** Select archives across multiple folders to extract each beside its source, or choose one shared destination.
- **Follow large batches.** Task notifications combine nearby results into one message and list warnings and failures first. **Task history** keeps individual results, and the active count refreshes after missed updates.
- **Select files by dragging.** Drag from empty space in list or grid view. Hold Shift to add items, Ctrl or Command to toggle them, or press Escape to cancel.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates SQLite databases automatically and preserves your folder-size cache settings. Memory remains the default cache backend.
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
