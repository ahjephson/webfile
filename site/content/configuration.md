# Configuration

Installed services load `/etc/webfile/webfile.json`. Start with the [complete example configuration](https://github.com/ahjephson/webfile/blob/main/webfile.example.json); unknown JSON fields are rejected. Restart the services after editing server configuration.

## Choose roots

Roots are entry points into the filesystem. `{home}` expands to the logged-in user's home directory and `{user}` to their username.

```json
"roots": [
  { "name": "Home", "path": "{home}", "excluded_names": ["lost+found"] },
  { "name": "Media", "path": "/srv/media", "excluded_paths": ["/private/archive"] }
]
```

`excluded_names` matches exact, case-sensitive entry names anywhere below that root. `excluded_paths` matches exact, case-sensitive paths relative to the root and rejects direct access to those paths and their descendants. Neither option supports glob patterns. Linux permissions remain the access boundary.

Symlinks can be followed only when their resolved target stays within the root being accessed. A link from `/srv/media` to `/mnt/archive` cannot be opened through the Media root, even if the Linux account can access `/mnt/archive`. Add `/mnt/archive` as a separate root and access it through that entry instead. This also applies to Monaco editor reads and saves. Renaming, moving or deleting the symlink itself does not follow its target.

## Server settings

| Setting | Purpose |
| --- | --- |
| `listen` | Broker address and port. The production example listens on `0.0.0.0:8080`. |
| `editor_max_bytes` | Maximum size accepted by the text editor; the example uses 5 MiB. |
| `auth` | Authentication mode, cookie policy, session lifetime and login limits. See [authentication](authentication.md). |
| `auth.elevation_groups` | Groups permitted to request root workers after PAM reauthentication; empty disables elevation. |
| `auth.proxy_secret_file` | Private file containing the authenticating proxy’s 64-character hexadecimal credential; required in proxy mode. |
| `tls` | Certificate and private-key paths for direct HTTPS. |
| `runtime.worker_dir` | Per-user worker sockets and runtime state. |
| `runtime.data_dir` | Persistent application state; the package uses `/var/lib/webfile`. |
| `runtime.launcher_socket` | Local socket used by the broker to request workers. |
| `runtime.launcher_group` | Group allowed to communicate with the root launcher. |
| `runtime.min_user_uid` | Minimum permitted local user UID; defaults to 1000. |
| `archive.executable` | Compatible 7-Zip executable. |
| `watch.polling` | Polling fallback policy; defaults to `auto`. |
| `watch.poll_interval` | Poll interval; defaults to `5s`. |

Keep the broker unprivileged. Do not solve file-access errors by running it as root.

## Folder-size cache

Each worker retains folder totals in memory. The **Calculate size** task caches totals for the selected directory and its descendants, within the configured capacity. Opening **Details** calculates a recursive total for the viewed folder. Browsing can show cached totals without starting a scan.

During **Calculate size**, finished subfolder totals enter the cache while the rest of the scan continues. SQLite writes these totals in batches. If the scan stops, you can browse the totals already saved and calculate any remaining folders individually. The folder being scanned gets its new total only after the scan finishes.

| Setting | Default | Purpose |
| --- | --- | --- |
| `folder_sizes.backend` | `memory` | Set to `sqlite` to retain recent totals across upgrades and restarts. |
| `folder_sizes.sqlite_lookup` | `preload` | With the SQLite backend, set to `direct` to read folder totals from disk in batches and skip loading the cache into memory at startup. |
| `folder_sizes.max_entries` | `10000` | Maximum number of totals per worker. The worker evicts the oldest scans first. If a manual scan exceeds this limit, it still calculates the full size, caches the folders closest to the selected folder, and reports the limit in Tasks. |
| `folder_sizes.fresh_for` | `6h` | Age at which a total is marked stale. Detected changes can mark it stale sooner. |
| `folder_sizes.retain_for` | `168h` | Age at which the total stops being shown. This must be longer than `fresh_for`. |
| `folder_sizes.refresh_entries_per_second` | `512` | Shared limit for filesystem entries checked per second by automatic folder size refresh. Lower this on slow or busy storage. |
| `folder_sizes.refresh_batch_duration` | `1s` | Time budget for a periodic or restart verification batch. For example, use `250ms` to yield more often. The budget is checked between filesystem calls. |

Both time settings accept Go durations such as `30m` or `48h`. A stale total stays visible with a clock icon until it is recalculated, expires, or is evicted. The icon explains whether WebFile detected a change, the total aged past the freshness limit, a refresh failed, or the total was restored from disk.

SQLite stores totals in `~/.local/share/webfile/folder-sizes.db` for each account. The default `preload` lookup mode loads retained totals into memory at startup. Direct mode uses the same database and reads totals as needed, so switching modes requires no rescan. With direct lookup enabled, the file browser can show listings with 1,000 or more folders before their cached totals arrive. For large trees, set `folder_sizes.max_entries` to cover the number of folder totals you want to retain. In both modes, totals from before a worker restart are marked stale until recalculated. Elevated sessions use their own memory cache. If the database cannot be opened, the worker logs a warning and uses memory.

Automatic refresh uses `fresh_for` to schedule verification of manually tracked folders. Verification checkpoints let the running worker continue from its last completed batch. After a worker restart, verification begins again in batches because completed subtrees may have changed while the worker was offline. Parent totals update as branches finish when the previous contribution is known. Otherwise the parent updates when its children have been verified. The two refresh limits are server settings and leave manual **Calculate size** runs at their normal speed.

## Thumbnail defaults

`thumbnails` configures the shared cache and default generation settings. The example uses a 10 GiB cache at `/var/cache/webfile/thumbnails`, two image workers, two video workers, two FFmpeg threads per process, a 300-second video timeout and a queue limit of 200 videos.

Set `image_workers` or `video_workers` to zero to disable that kind by default. Users can override generation settings for their own account in Settings. Cache paths, the cache socket and total cache size remain server settings.

Set `thumbnails.scan_entries_per_second` to control the shared budget for background folder traversal across accounts. It defaults to 100 and accepts 1–10,000. Set `thumbnails.scan_interval` to a Go duration of at least one second. The default is `24h`. An account starts its next pass when the interval has elapsed and the previous pass has finished. Users opt in under **Settings → Thumbnails**. Successful WebFile changes queue affected videos without waiting for the next sweep.

Video thumbnails require `ffmpeg` and `ffprobe`. The cache never grants access to a source file: workers must first open it using the requesting user's permissions.

## Listener and public URL overrides

Use `--public-url` to tell WebFile the address people use in their browsers. For a proxy listening on the same server:

```bash
webfile serve -config /etc/webfile/webfile.json \
  --http 127.0.0.1:6201 \
  --public-url https://files.example.com
```

`--http` cannot be combined with `--host` or `--port`. `--public-url` derives the base path and allowed external origin; it cannot be combined with `--base-path` or `--origins`. See the [reverse proxy guide](reverse-proxy.md) before using an HTTP backend listener in production.

To serve beneath a path, include it in the URL, for example `https://files.example.com/files/`, and configure the proxy to preserve that path.
