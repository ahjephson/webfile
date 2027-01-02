# WebFile 2.0.0-rc.15

## Changes in this candidate

- **See the correct result after elevating.** If a delete hits a permission error and succeeds after you elevate, WebFile shows **Delete complete**. The grouped notification clears the original error and keeps any unrelated failures visible.

## Highlights since 1.19.0

- **Open locked items.** If your account can elevate, opening a locked file or folder offers temporary elevated access and opens the item after reauthentication.
- **Continue file operations after elevating.** **Elevate and retry** resumes the request with the original selection and settings. A partially completed delete skips targets that WebFile already removed. You can also retry a newly failed task from **Task history**.
- **Browse in split view.** When you reopen split view, the new pane starts in the folder you’re viewing. Browser Back exits recursive folder search, and Forward restores it.
- **See media properties in Details.** Supported images, videos, and audio files show format-specific metadata. WebFile reads it on demand within a fixed byte budget.
- **Manage background work.** The **Jobs** view shows active work and 30 days of history. Pause individual thumbnail and folder-size jobs, or suspend workers from **Jobs → Workers**.
- **Keep folder sizes current.** Enable **Automatically refresh folder sizes** in Settings, then use **Calculate size** to track a folder. WebFile scans newly added branches directly and keeps the job status steady while checks are queued.
- **Extract archives from search.** Select archives across multiple folders to extract each beside its source, or choose one shared destination.
- **Follow large batches.** Task notifications group nearby results. **Task history** keeps individual results, and the active count refreshes after missed updates.
- **Select files by dragging.** Drag from empty space in list or grid view. Hold Shift to add items, Ctrl or Command to toggle them, or press Escape to cancel.

## Upgrading from 1.19.0

- Keep your existing configuration. WebFile migrates SQLite databases automatically and preserves your folder-size cache settings. Memory remains the default cache backend.
- The package targets Linux AMD64 with glibc and Linux-PAM. The supplied deployment uses systemd. Archives use `7zz` or `7z`, and video thumbnails require `ffmpeg` and `ffprobe`.
