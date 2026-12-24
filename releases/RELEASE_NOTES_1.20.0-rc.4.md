# WebFile 1.20.0-rc.4

## Changes since rc.3

- Copies and moves already running with elevated access can finish after automatic expiry. New elevated requests require reauthentication. Manually dropping access stops elevated work, and WebFile reports a failed revocation so you can retry.
- The Tasks dialog keeps Task history, Jobs, and Folder sizes in separate tabs. Task history and Jobs use a consistently placed Actions menu, and Jobs remembers its filters and selection.
- Automatic folder-size refresh is now configured in Settings. The Folder sizes tab appears when refresh is enabled and offers a folder browser for looking up saved totals and refresh status. Turning refresh off keeps the tracked folders.
