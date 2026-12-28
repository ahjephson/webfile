# WebFile 2.0.0-rc.4

## Changes in this candidate

- **See the next five folder-size checks.** Open a **Refresh folder sizes** job in **Jobs**. Below the current folder, **Up next** lists up to five folders already due for that managed root, in the order WebFile will check them. The list advances as checks finish.

## Highlights since 1.19.0

- **Manage background work.** The **Jobs** view shows active work and 30 days of history. Pause individual thumbnail and folder-size jobs, or suspend their workers from **Jobs → Actions**.
- **Keep folder sizes current.** Enable **Automatically refresh folder sizes** in Settings, then use **Calculate size** to track a folder. WebFile prioritizes known changes and resumes queued checks after a restart.
- **Extract archives from search.** Select archives across multiple folders to extract each beside its source, or choose one shared destination.
- **Follow large batches.** Task notifications combine nearby results into one message and list warnings and failures first. **Task history** keeps individual results, and the active count refreshes after missed updates.
- **Select files by dragging.** Drag from empty space in list or grid view. Hold Shift to add items, Ctrl or Command to toggle them, or press Escape to cancel.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates SQLite databases automatically and preserves your folder-size cache settings. Memory remains the default cache backend.
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
