import * as path from 'path';
import * as vscode from 'vscode';
import { getStatus, search, syncEvents, Hit } from './client';

export function activate(context: vscode.ExtensionContext): void {
  const provider = new SearchViewProvider(context.extensionUri);
  context.subscriptions.push(
    vscode.window.registerWebviewViewProvider(
      SearchViewProvider.viewType,
      provider,
    ),
  );
}

export function deactivate(): void {}

class SearchViewProvider implements vscode.WebviewViewProvider {
  public static readonly viewType = 'semanticSearch.panel';
  private view?: vscode.WebviewView;

  constructor(private readonly extensionUri: vscode.Uri) {}

  resolveWebviewView(view: vscode.WebviewView): void {
    this.view = view;
    view.webview.options = {
      enableScripts: true,
      localResourceRoots: [vscode.Uri.joinPath(this.extensionUri, 'media')],
    };
    view.webview.html = this.html(view.webview);
    view.webview.onDidReceiveMessage((msg) => this.handle(msg));
  }

  private config<T>(key: string, fallback: T): T {
    return vscode.workspace
      .getConfiguration('semanticSearch')
      .get<T>(key, fallback);
  }

  private serverUrl(): string {
    return this.config('serverUrl', 'http://localhost:3333').replace(/\/+$/, '');
  }

  private projectRoot(): string | undefined {
    return vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  }

  private post(msg: unknown): void {
    void this.view?.webview.postMessage(msg);
  }

  private async handle(msg: { type: string; [k: string]: unknown }): Promise<void> {
    const root = this.projectRoot();
    if (!root) {
      this.post({ type: 'fatal', message: 'Open a folder to use Semantic Search.' });
      return;
    }
    const base = this.serverUrl();

    try {
      switch (msg.type) {
        case 'ready':
        case 'refreshStatus':
          this.post({ type: 'status', status: await getStatus(base, root) });
          break;

        case 'sync':
          for await (const ev of syncEvents(base, root)) {
            if (ev.type === 'progress') {
              this.post({ type: 'progress', progress: ev.progress });
            } else if (ev.type === 'result') {
              this.post({ type: 'syncDone', result: ev.result });
            } else {
              this.post({ type: 'syncError', message: ev.message });
            }
          }
          this.post({ type: 'status', status: await getStatus(base, root) });
          break;

        case 'search': {
          const limit = this.config('resultLimit', 15);
          const hits = await search(base, root, String(msg.query ?? ''), limit);
          this.post({ type: 'results', hits });
          break;
        }

        case 'openChunk':
          await this.openChunk(root, msg.hit as Hit);
          break;
      }
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      this.post({ type: 'opError', context: msg.type, message });
    }
  }

  private async openChunk(root: string, hit: Hit): Promise<void> {
    const uri = vscode.Uri.file(path.join(root, hit.file_path));
    const doc = await vscode.workspace.openTextDocument(uri);
    const editor = await vscode.window.showTextDocument(doc, { preview: true });

    const lastLine = doc.lineCount - 1;
    const startLine = clamp(hit.start_line - 1, 0, lastLine);
    const endLine = clamp(hit.end_line - 1, startLine, lastLine);
    const range = new vscode.Range(
      startLine,
      0,
      endLine,
      doc.lineAt(endLine).text.length,
    );
    editor.selection = new vscode.Selection(range.start, range.end);
    editor.revealRange(range, vscode.TextEditorRevealType.InCenter);
  }

  private html(webview: vscode.Webview): string {
    const asset = (...p: string[]) =>
      webview.asWebviewUri(
        vscode.Uri.joinPath(this.extensionUri, 'media', ...p),
      );
    const scriptUri = asset('main.js');
    const styleUri = asset('main.css');
    const nonce = nonceString();
    const csp = [
      `default-src 'none'`,
      `style-src ${webview.cspSource}`,
      `script-src 'nonce-${nonce}'`,
    ].join('; ');

    return `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta http-equiv="Content-Security-Policy" content="${csp}" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <link href="${styleUri}" rel="stylesheet" />
  <title>Semantic Search</title>
</head>
<body>
  <section class="header">
    <div class="status-row">
      <span id="status-text" class="status-text">Connecting…</span>
      <button id="sync-btn" class="sync-btn" disabled>Sync</button>
    </div>
    <div id="counts" class="counts"></div>
    <div id="progress" class="progress hidden">
      <div id="progress-bar" class="progress-bar"></div>
    </div>
    <div id="progress-label" class="progress-label hidden"></div>
  </section>

  <section class="search">
    <form id="search-form" class="search-form">
      <input
        id="search-input"
        class="search-input"
        type="text"
        placeholder="Describe the code you're looking for…"
        autocomplete="off"
      />
    </form>
    <div id="results" class="results"></div>
  </section>

  <script nonce="${nonce}" src="${scriptUri}"></script>
</body>
</html>`;
  }
}

function clamp(n: number, lo: number, hi: number): number {
  return Math.min(hi, Math.max(lo, n));
}

function nonceString(): string {
  const chars =
    'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
  let out = '';
  for (let i = 0; i < 32; i++) {
    out += chars.charAt(Math.floor(Math.random() * chars.length));
  }
  return out;
}
