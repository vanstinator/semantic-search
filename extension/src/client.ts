// HTTP client for the semantic-search server's /api/* surface. All calls run
// in the extension host (Node), which has unrestricted network access — the
// webview never talks to the server directly, so no CORS handling is needed.

export interface Progress {
  phase: string;
  files_total: number;
  files_processed: number;
  current_file?: string;
}

export interface Status {
  project_root: string;
  indexed: boolean;
  file_count: number;
  chunk_count: number;
  last_indexed?: string;
  syncing: boolean;
  progress?: Progress;
}

export interface SyncResult {
  files_scanned: number;
  files_changed: number;
  files_skipped: number;
  files_deleted: number;
  chunks_written: number;
}

export interface Hit {
  file_path: string;
  language: string;
  kind: string;
  symbol: string;
  start_line: number;
  end_line: number;
  score: number;
  content: string;
}

export type SyncEvent =
  | { type: 'progress'; progress: Progress }
  | { type: 'result'; result: SyncResult }
  | { type: 'error'; message: string };

async function fail(res: Response): Promise<never> {
  let detail = `${res.status} ${res.statusText}`;
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) {
      detail = body.error;
    }
  } catch {
    // non-JSON error body — keep the status line
  }
  throw new Error(detail);
}

export async function getStatus(base: string, root: string): Promise<Status> {
  const url = `${base}/api/status?project_root=${encodeURIComponent(root)}`;
  const res = await fetch(url);
  if (!res.ok) {
    return fail(res);
  }
  return (await res.json()) as Status;
}

export async function search(
  base: string,
  root: string,
  query: string,
  topK: number,
): Promise<Hit[]> {
  const res = await fetch(`${base}/api/search`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ project_root: root, query, top_k: topK }),
  });
  if (!res.ok) {
    return fail(res);
  }
  const body = (await res.json()) as { hits: Hit[] };
  return body.hits ?? [];
}

// syncEvents triggers an incremental index and yields each Server-Sent Event
// the server streams: a run of `progress` events followed by one terminal
// `result` or `error` event.
export async function* syncEvents(
  base: string,
  root: string,
): AsyncGenerator<SyncEvent> {
  const url = `${base}/api/sync?project_root=${encodeURIComponent(root)}`;
  const res = await fetch(url, { method: 'POST' });
  if (!res.ok) {
    return fail(res);
  }
  if (!res.body) {
    throw new Error('sync: empty response stream');
  }

  const decoder = new TextDecoder();
  let buffer = '';
  for await (const chunk of res.body as AsyncIterable<Uint8Array>) {
    buffer += decoder.decode(chunk, { stream: true });
    let sep: number;
    while ((sep = buffer.indexOf('\n\n')) !== -1) {
      const raw = buffer.slice(0, sep);
      buffer = buffer.slice(sep + 2);
      const parsed = parseEvent(raw);
      if (parsed) {
        yield parsed;
      }
    }
  }
}

function parseEvent(raw: string): SyncEvent | undefined {
  let event = '';
  let data = '';
  for (const line of raw.split('\n')) {
    if (line.startsWith('event:')) {
      event = line.slice(6).trim();
    } else if (line.startsWith('data:')) {
      data += line.slice(5).trim();
    }
  }
  if (!event || !data) {
    return undefined;
  }
  const payload = JSON.parse(data);
  if (event === 'progress') {
    return { type: 'progress', progress: payload as Progress };
  }
  if (event === 'result') {
    return { type: 'result', result: payload as SyncResult };
  }
  if (event === 'error') {
    return { type: 'error', message: (payload as { message: string }).message };
  }
  return undefined;
}
