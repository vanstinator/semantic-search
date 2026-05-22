// Webview script. Owns the DOM; all server I/O happens in the extension host
// and is exchanged over postMessage.
(function () {
  const vscode = acquireVsCodeApi();

  const el = {
    statusText: document.getElementById('status-text'),
    syncBtn: document.getElementById('sync-btn'),
    counts: document.getElementById('counts'),
    progress: document.getElementById('progress'),
    progressBar: document.getElementById('progress-bar'),
    progressLabel: document.getElementById('progress-label'),
    searchForm: document.getElementById('search-form'),
    searchInput: document.getElementById('search-input'),
    results: document.getElementById('results'),
  };

  let syncing = false;
  let lastHits = [];

  el.syncBtn.addEventListener('click', () => {
    if (syncing) {
      return;
    }
    startSyncing();
    vscode.postMessage({ type: 'sync' });
  });

  el.searchForm.addEventListener('submit', (e) => {
    e.preventDefault();
    const query = el.searchInput.value.trim();
    if (!query) {
      return;
    }
    el.results.innerHTML = '<div class="hint">Searching…</div>';
    vscode.postMessage({ type: 'search', query });
  });

  window.addEventListener('message', (event) => {
    const msg = event.data;
    switch (msg.type) {
      case 'status':
        renderStatus(msg.status);
        break;
      case 'progress':
        renderProgress(msg.progress);
        break;
      case 'syncDone':
        renderSyncDone(msg.result);
        break;
      case 'syncError':
        stopSyncing();
        el.statusText.textContent = 'Sync failed: ' + msg.message;
        break;
      case 'results':
        renderResults(msg.hits);
        break;
      case 'opError':
        if (msg.context === 'sync') {
          stopSyncing();
        }
        if (msg.context === 'search') {
          el.results.innerHTML =
            '<div class="error">Search failed: ' + escapeHtml(msg.message) + '</div>';
        } else {
          el.statusText.textContent = 'Error: ' + msg.message;
        }
        break;
      case 'fatal':
        el.statusText.textContent = msg.message;
        el.syncBtn.disabled = true;
        el.searchInput.disabled = true;
        break;
    }
  });

  function startSyncing() {
    syncing = true;
    el.syncBtn.disabled = true;
    el.syncBtn.textContent = 'Syncing…';
    el.progress.classList.remove('hidden');
    el.progressLabel.classList.remove('hidden');
    el.progressBar.style.width = '0%';
    el.progressBar.classList.add('indeterminate');
    el.progressLabel.textContent = 'Starting…';
  }

  function stopSyncing() {
    syncing = false;
    el.syncBtn.disabled = false;
    el.syncBtn.textContent = 'Sync';
    el.progress.classList.add('hidden');
    el.progressLabel.classList.add('hidden');
    el.progressBar.classList.remove('indeterminate');
  }

  function renderStatus(status) {
    if (status.syncing) {
      startSyncing();
      if (status.progress) {
        renderProgress(status.progress);
      }
    } else {
      stopSyncing();
    }

    if (!status.indexed) {
      el.statusText.textContent = 'Not indexed yet';
      el.counts.textContent = 'Run a sync to build the search index.';
      return;
    }
    el.statusText.textContent = 'Indexed';
    const parts = [
      plural(status.file_count, 'file'),
      plural(status.chunk_count, 'chunk'),
    ];
    if (status.last_indexed) {
      parts.push('updated ' + formatTime(status.last_indexed));
    }
    el.counts.textContent = parts.join('  ·  ');
  }

  function renderProgress(p) {
    el.progressLabel.classList.remove('hidden');
    el.progress.classList.remove('hidden');
    if (p.phase === 'prune' || p.phase === 'done') {
      el.progressBar.classList.remove('indeterminate');
      el.progressBar.style.width = '100%';
      el.progressLabel.textContent =
        p.phase === 'done' ? 'Finishing…' : 'Pruning removed files…';
      return;
    }
    if (p.files_total > 0) {
      el.progressBar.classList.remove('indeterminate');
      const pct = Math.round((p.files_processed / p.files_total) * 100);
      el.progressBar.style.width = pct + '%';
      let label = 'Indexing ' + p.files_processed + '/' + p.files_total;
      if (p.current_file) {
        label += '  ·  ' + p.current_file;
      }
      el.progressLabel.textContent = label;
    } else {
      el.progressBar.classList.add('indeterminate');
      el.progressLabel.textContent = 'Scanning…';
    }
  }

  function renderSyncDone(r) {
    el.progressBar.classList.remove('indeterminate');
    el.progressBar.style.width = '100%';
    el.progressLabel.textContent =
      'Synced: ' +
      r.files_changed +
      ' changed, ' +
      r.files_skipped +
      ' unchanged, ' +
      r.files_deleted +
      ' removed  ·  ' +
      r.chunks_written +
      ' chunks written';
  }

  function renderResults(hits) {
    lastHits = hits || [];
    el.results.innerHTML = '';
    if (lastHits.length === 0) {
      el.results.innerHTML = '<div class="hint">No matching code found.</div>';
      return;
    }
    lastHits.forEach((hit, i) => {
      el.results.appendChild(resultCard(hit, i));
    });
  }

  function resultCard(hit, index) {
    const card = document.createElement('div');
    card.className = 'result';
    card.tabIndex = 0;

    const head = document.createElement('div');
    head.className = 'result-head';

    const title = document.createElement('span');
    title.className = 'result-title';
    title.textContent = hit.symbol || hit.kind || 'chunk';

    const score = document.createElement('span');
    score.className = 'result-score';
    score.textContent = hit.score.toFixed(3);

    head.appendChild(title);
    head.appendChild(score);

    const loc = document.createElement('div');
    loc.className = 'result-loc';
    loc.textContent =
      hit.file_path + ':' + hit.start_line + '-' + hit.end_line;

    const preview = document.createElement('pre');
    preview.className = 'result-preview';
    preview.textContent = previewText(hit.content);

    card.appendChild(head);
    card.appendChild(loc);
    card.appendChild(preview);

    const open = () => vscode.postMessage({ type: 'openChunk', hit: hit });
    card.addEventListener('click', open);
    card.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        open();
      }
    });
    return card;
  }

  function previewText(content) {
    const lines = (content || '').replace(/\s+$/, '').split('\n');
    if (lines.length > 6) {
      return lines.slice(0, 6).join('\n') + '\n…';
    }
    return lines.join('\n');
  }

  function plural(n, noun) {
    return n + ' ' + noun + (n === 1 ? '' : 's');
  }

  function formatTime(iso) {
    const d = new Date(iso);
    if (isNaN(d.getTime())) {
      return iso;
    }
    return d.toLocaleString();
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>]/g, (c) => {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;' }[c];
    });
  }

  vscode.postMessage({ type: 'ready' });
})();
