# WebFile 1.17.0

## Changes

- Preview CSV and TSV files as grids, switch worksheets and view supported charts in XLSX files, and preview formatted Word documents in the browser.
- Details opens as a dialog when its pane is too narrow to keep the file list readable. Split panes are labelled by their orientation, Search puts Cancel and Search together, and closing Tasks returns keyboard focus to its toolbar button.
- Keyboard shortcuts stay with the open dialog. For example, pressing Escape in Settings leaves the editor open underneath.

## Fixes

- Gallery thumbnails remain selectable while their images load.
- Restored thumbnail cache and socket access for packaged systemd installations.
- Filesystem workers stop using a configured root if its directory is replaced. Restart the affected worker or `webfile-launcher.service` after replacing or remounting a root.
- When a WebFile session expires, sign in again to resume work. The editor keeps unsaved text in the open tab. Starting one account's worker no longer delays requests to another account's ready worker.
- Resuming an upload checks that the selected file matches the staged bytes before appending. Refresh open WebFile tabs after upgrading. Resume with the original file or use **Discard partial upload** in task history to start over.
- Editor saves verify the file they replace. If the filesystem cannot perform a checked replacement, choose **Save as** or explicitly confirm **Overwrite**.
- Live directory updates continue when two paths refer to the same directory, and filename search continues in other branches when it reaches the depth limit in one branch.

## Deployment

On packaged systemd installs, the thumbnail directory `/var/cache/webfile/thumbnails` must be owned by `webfile:webfile` with mode `0750`. The thumbnail socket directory `/run/webfile/cache` must be owned by `webfile:webfile` with mode `0755` so account workers can traverse it. The package provisions both defaults. To reapply their ownership and modes on an existing install, run `sudo systemd-tmpfiles --create /usr/lib/tmpfiles.d/webfile.conf`.

If you configured a different `thumbnails.cache_dir` or `thumbnails.cache_socket`, make sure the `webfile` service account can write to the cache directory and the socket's parent directory. Account workers also need permission to traverse the socket's parent directories. Add the custom directories to `ReadWritePaths=` in a `webfile.service` drop-in. For custom socket directories under `/run`, provision them at boot with a local tmpfiles rule. Then run `sudo systemctl daemon-reload` and restart `webfile.service`.

[Full changelog](https://github.com/ahjephson/webfile/compare/1.16.0...1.17.0)
