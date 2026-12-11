# WebFile 1.14.0

## Changes

- Enable **Generate video thumbnails in the background** under **Settings → Thumbnails** to queue previews after changes made through WebFile. A rate-limited sweep checks accessible roots for changes made elsewhere, including edits made in place. The setting is off by default. The sweep checks file metadata first and skips reading videos and thumbnails that are already cached.
- Updated backend and frontend dependencies, including the Vite build toolchain and Monaco editor.
- Built with Go 1.27.5, which includes standard-library security fixes. [Go release history](https://go.dev/doc/devel/release#go1.27.5)
- Monaco now uses the patched DOMPurify version shared by WebFile’s Markdown preview. [Security advisory](https://github.com/advisories/GHSA-hrxw-jjj6-2g2j)
- Fixed the archive password dialog moving focus away from the password field when retrying in WebKit.

## Deployment

Upgrading from 1.13.1 requires no configuration changes. Refresh open browser tabs after upgrading. The package targets Linux AMD64. Video previews use FFmpeg and ffprobe. Background generation uses the Linux `nice` command.

Administrators can set `thumbnails.scan_entries_per_second` and `thumbnails.scan_interval`. The defaults are 100 entries per second shared across accounts and 24 hours between sweep starts. The first sweep begins when an account opts in.

[Full changelog](https://github.com/ahjephson/webfile/compare/1.13.1...1.14.0)
