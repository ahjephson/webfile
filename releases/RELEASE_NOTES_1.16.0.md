# WebFile 1.16.0

## Changes

- Choose **Compress…** to create a 7z, ZIP, TAR, or TAR.GZ archive from selected files and folders. Set your preferred format in **Settings → Archives**. The default is 7z.
- Protect ZIP and 7z archives with a confirmed password. The 7z format also supports filename encryption and an **Advanced options** section for compression method, dictionary size, word size, solid block size, and CPU threads.
- Download multiple selected files individually with **Download all**, or choose which files to download.
- Deletes can run in the fast lane. Queued transfers no longer reserve their source and destination paths while they wait.
- When a source goes missing during a copy or move, choose **Skip and continue** or make skipping the default in **Settings → Transfers**. Task details list skipped items.
- Transfer progress preserves filename casing. Keyboard paste follows the open folder in the active pane, and folder creation and rename fields have accessible names.

## Deployment

Upgrading from 1.15.0 requires no configuration changes. Creating 7z and password-protected ZIP archives uses the configured 7-Zip tool. Refresh open browser tabs after upgrading. The package targets Linux AMD64.

[Full changelog](https://github.com/ahjephson/webfile/compare/1.15.0...1.16.0)
