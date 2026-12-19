# Previews and archives

WebFile uses the logged-in user's read permissions for previews and downloads. Format support depends on the file, installed server tools and browser.

Text and code files open in the [Monaco editor](editor.md), which also provides a live Markdown preview.

## Spreadsheets and Word documents

CSV and TSV files open as a grid. Choose **Edit as text** to open the source in the editor. XLSX previews offer a worksheet selector and show formatted numbers, merged cells and basic cell styles. Formula results come from the saved workbook.

Choose **Charts** on an XLSX worksheet to see its supported column, bar, line, area, pie and doughnut charts. Hover or tap chart points for values, or expand **Chart data** to read them in a table. The preview uses saved chart and cell values. Download the workbook for advanced chart types or the original Excel layout.

DOCX previews render formatted text, images, tables, headers and footers in the browser. Page breaks and fonts may differ from Word. WebFile falls back to a text preview when formatted rendering is unavailable. Large previews may show only part of the file.

## Images, video and audio

Images can open in the gallery, with touch navigation and fullscreen/immersive controls. Video thumbnails use server-side FFmpeg; the browser does not download a source video just to animate a file tile.

Audio previews use the browser's native player, with seeking, volume and no autoplay. Common formats include MP3, WAV, FLAC, AAC, M4A, Ogg and Opus, subject to browser decoding support. Byte-range requests support seeking.

## Thumbnail settings

Settings provides per-account image/video generation switches and worker, thread, timeout and queue controls. Changes apply without restarting. Disabling video generation cancels queued and running generation. Accounts without saved preferences inherit the server defaults.

Cache paths, the Unix socket and the total cache-size limit are server configuration. A shared cached thumbnail is served only after a worker verifies access to the source as the requesting user.

## Archives

A compatible 7-Zip executable handles archive inspection, extraction and creation. Browse an archive preview before extracting, then review the destination and conflict choices. Password-protected operations prompt for the archive password; WebFile does not persist plaintext archive passwords.

For password-protected archive creation, the worker keeps any scratch copies of the source files in its private temporary directory. Administrators can set `TMPDIR` for the process that launches workers to use a trusted filesystem with sufficient space.

Folder downloads are prepared as cancellable archive tasks. Download becomes available when creation finishes. Archive previews and extraction retain path-containment and no-overwrite protections; they do not bypass the user's Linux permissions.

If inspection or extraction fails, check the archive tool path, destination permissions and available space. See [troubleshooting](troubleshooting.md).
