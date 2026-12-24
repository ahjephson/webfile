# WebFile 1.20.0-rc.2

The second release candidate for WebFile 1.20.0 improves task and job diagnostics. Open **Task history** or **Jobs** in the Tasks dialog to see the reason alongside the failure summary. New diagnostics survive a worker restart.

## Changes since rc.1

- Video thumbnail failures show the relevant FFmpeg or ffprobe output with private paths and URLs redacted. Jobs also explains cache write failures and records the first thumbnail discovery error per root as soon as it occurs.
- **Calculate size** explains partial totals with a count of unreadable entries and examples. It also reports errors saving totals to SQLite.
- File task history shows the phase and known cause of failures, including permission errors, full disks, and common 7-Zip errors.

## Upgrading

WebFile updates the existing history database automatically. No configuration changes are required.
