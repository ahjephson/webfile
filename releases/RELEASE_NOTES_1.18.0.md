# WebFile 1.18.0

## Folder sizes

- Choose **Calculate size** from a folder’s context menu or the **Actions** menu to scan it recursively. Progress appears in Tasks, and the scan caches totals for the folder and every subfolder. Opening Details caches only the selected folder’s total.
- Listings and Details show when a cached total is stale. The server administrator can configure the cache capacity, how long totals stay fresh, and when they expire.
- To keep folder sizes across restarts and upgrades, set `folder_sizes.backend` to `"sqlite"` in `webfile.json`. Memory remains the default. WebFile marks restored totals stale until it recalculates them.

## About WebFile

- The bottom bar shows the running version and opens **About WebFile** for build details, support, and folder-size diagnostics. Expand diagnostics to see cache usage, stale totals, scan activity, and SQLite disk usage when enabled.

## Deployment

Upgrading from 1.17.1 requires no configuration changes. The release package targets Linux AMD64.

[Full changelog](https://github.com/ahjephson/webfile/compare/1.17.1...1.18.0)
