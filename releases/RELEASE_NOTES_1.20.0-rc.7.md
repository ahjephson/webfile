# WebFile 1.20.0-rc.7

## Changes since rc.6

- The Tasks pane and file task history now show normal and elevated tasks together. An **Elevated** badge identifies privileged tasks, and the selected history entry stays open when access expires.
- Copies and moves that outlive elevation stay visible while they finish. Stopping elevated work requires acknowledgement when a task is still running, including work that starts just before access is dropped.
- **Jobs → Actions** lets you suspend and resume background thumbnail scans and automatic folder-size refresh independently. Suspension survives a worker restart. Queued jobs wait, running scans pause at checkpoints, and an interrupted background encode retries its file on resume. Manual **Calculate size** and thumbnail requests while browsing remain available.
- Folder details distinguish a suspended refresh from disabled automatic refresh and continue to show the last saved total.
