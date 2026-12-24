# WebFile 1.20.0-rc.3

This release candidate adds two background jobs to the Jobs view.

## Changes since rc.2

- **Generate video thumbnails** queues a folder and its subfolders from Jobs. It skips valid cached thumbnails, yields to foreground requests, and records progress and failures.
- **Managed folder sizes** is an opt-in setting in Jobs. A manual **Calculate size** enrols a folder and its subtree. Background refreshes update affected branches, save completed totals as they go, and roll changes up to their parents.
- Look up a managed path in Jobs to see its status, last saved total, and related job. The file listing shows a warning only when a managed total needs attention.

## Upgrading

WebFile migrates the existing task and folder-size databases automatically. Enable managed folder sizes in Jobs, then use **Calculate size** on folders you want to track. The configured cache backend determines whether saved totals survive a restart.
