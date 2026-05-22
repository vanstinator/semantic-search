# Semantic Search — VSCode extension

A sidebar UI for the `semantic-search` server: sync your codebase's index and
search it in natural language without leaving the editor.

## What it does

- **Header** — shows whether the workspace is indexed, file/chunk counts, and
  the time of the last sync.
- **Sync button** — triggers an incremental reindex of the current workspace
  folder. A progress bar fills file-by-file as the server streams progress.
- **Search bar** — type a natural-language description of the code you want
  ("where retry logic is applied to HTTP requests") and get a ranked list of
  matching chunks. Click a result to open the file and select the chunk.

## Requirements

The `semantic-search` server must be running and reachable. By default the
extension talks to `http://localhost:3333` (the port `docker-compose` maps).
Change it via the `semanticSearch.serverUrl` setting.

The extension indexes and searches the **first workspace folder**, so open the
codebase you want to search as your VSCode workspace.

## Settings

| Setting                      | Default                   | Description                              |
| ---------------------------- | ------------------------- | ---------------------------------------- |
| `semanticSearch.serverUrl`   | `http://localhost:3333`   | Base URL of the semantic-search server.  |
| `semanticSearch.resultLimit` | `15`                      | Maximum number of search results.        |

## Developing

```sh
npm install
npm run compile      # or: npm run watch
```

Press **F5** ("Run Extension") to launch an Extension Development Host with the
extension loaded. The Semantic Search icon appears in the activity bar.

## How it talks to the server

The extension uses the server's `/api/*` REST surface, which runs alongside the
MCP endpoint:

- `GET  /api/status?project_root=…` — index state and counts.
- `POST /api/sync?project_root=…` — incremental index; streams per-file
  progress as Server-Sent Events.
- `POST /api/search` — semantic search (`{project_root, query, top_k}`).

All HTTP happens in the extension host; the webview only exchanges
`postMessage` events, so no CORS configuration is needed.
