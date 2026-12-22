# WebFile 1.19.0

## Faster browsing for large folder trees

- **Direct SQLite lookup** is now available for the folder-size cache. It reads totals from the existing per-user SQLite database as needed and skips loading the cache into memory at startup.
- With direct lookup enabled, listings with **1,000 or more folders** can show filenames first. Cached sizes fill in automatically as they arrive.
- **About WebFile → Folder size diagnostics** shows whether SQLite is using direct or preloaded lookups.

## Folder-size improvements

- **Calculate size** still calculates the full total when a tree exceeds the cache limit. It keeps totals for the closest subfolders first and reports the limit in **Tasks**.
- Completed calculations show readable sizes such as `87.8 GiB`. **Calculate size** and **Details** are grouped at the bottom of the context and Actions menus.

## Upgrading

No configuration changes are required. Memory remains the default, and existing SQLite configurations continue to preload totals. To opt in to direct lookup, set `folder_sizes.backend` to `"sqlite"` and `folder_sizes.sqlite_lookup` to `"direct"` in `webfile.json`. Existing cached totals carry over.
