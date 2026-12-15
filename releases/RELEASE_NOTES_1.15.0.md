# WebFile 1.15.0

## Changes

- Expand **Details** on a multi-item copy or move to see each source path and the destination, both during the transfer and in task history.
- Eligible same-filesystem moves can finish while unrelated tasks are running or queued. Cross-filesystem moves and moves that need conflict review use the regular queue.
- One regular task starts automatically. Use **More actions → Start now** on a queued task to use the second regular slot. **Hold** keeps a task queued until you release it. **Pause** lets a running copy or move free its slot at the next safe checkpoint.
- Updated backend and frontend dependencies.

## Deployment

Upgrading from 1.14.0 requires no configuration changes. Refresh open browser tabs after upgrading. The package targets Linux AMD64.

[Full changelog](https://github.com/ahjephson/webfile/compare/1.14.0...1.15.0)
