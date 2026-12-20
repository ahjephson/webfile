# WebFile 1.16.1

## Fixes

- Restored thumbnail cache and socket access for packaged systemd installations.
- Filesystem workers stop using a configured root if its directory is replaced. Restart the affected worker or `webfile-launcher.service` after replacing or remounting a root.
- Live connections close when their WebFile session expires or signs out. Starting one account's worker no longer delays requests to another account's ready worker.
- Resuming an upload checks that the selected file matches the staged bytes before appending. Refresh open WebFile tabs after upgrading. Existing partial uploads can resume with the original file.
- Editor saves detect same-size file replacements and check the file version again after staging the save.
- Live directory updates continue when two paths refer to the same directory, and filename search continues in other branches when it reaches the depth limit in one branch.

## Deployment

On packaged systemd installs, the thumbnail directory `/var/cache/webfile/thumbnails` must be owned by `webfile:webfile` with mode `0750`. The thumbnail socket directory `/run/webfile/cache` must be owned by `webfile:webfile` with mode `0755` so account workers can traverse it. The package provisions both defaults. To reapply their ownership and modes on an existing install, run `sudo systemd-tmpfiles --create /usr/lib/tmpfiles.d/webfile.conf`.

If you configured a different `thumbnails.cache_dir` or `thumbnails.cache_socket`, make sure the `webfile` service account can write to the cache directory and the socket's parent directory. Account workers also need permission to traverse the socket's parent directories. Add the custom directories to `ReadWritePaths=` in a `webfile.service` drop-in. For custom socket directories under `/run`, provision them at boot with a local tmpfiles rule. Then run `sudo systemctl daemon-reload` and restart `webfile.service`.
