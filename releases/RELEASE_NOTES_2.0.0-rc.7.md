# WebFile 2.0.0-rc.7

## Changes in this candidate

- **Find active work and failures faster.** Jobs puts **Needs attention** and **Active jobs** first, with Pause, Resume, and Cancel beside the selected job. The **Workers** menu controls background workers. The next five folder-size checks show their due times and why they are held. Completed rows show when the job finished and its result.
- **Recover from failed thumbnail scans.** Expand a scan to see its failed videos. Use **Retry thumbnail** or **Show in folder** on an individual video. Expand **Technical details** for diagnostics. Older failures without a recorded scan appear individually.
- **Group extraction notifications.** Extraction completions group together when they have the same outcome, regardless of how many files each archive contains.
- **Submit extraction with Enter.** When **Beside each archive** is selected by default, the Extract dialog focuses **Extract** so Enter starts the batch. Escape closes the dialog.

## Highlights since 1.19.0

- **Manage background work.** The **Jobs** view shows active work and 30 days of history. Pause individual thumbnail and folder-size jobs, or suspend their workers from **Jobs → Workers**.
- **Keep folder sizes current.** Enable **Automatically refresh folder sizes** in Settings, then use **Calculate size** to track a folder. WebFile prioritizes known changes and resumes queued checks after a restart.
- **Extract archives from search.** Select archives across multiple folders to extract each beside its source, or choose one shared destination.
- **Follow large batches.** Task notifications combine nearby results into one message and list warnings and failures first. **Task history** keeps individual results, and the active count refreshes after missed updates.
- **Select files by dragging.** Drag from empty space in list or grid view. Hold Shift to add items, Ctrl or Command to toggle them, or press Escape to cancel.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates SQLite databases automatically and preserves your folder-size cache settings. Memory remains the default cache backend.
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
