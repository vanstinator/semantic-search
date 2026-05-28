# Semantic Search

Semantic code search over your codebase, with a VSCode sidebar extension.

This is a simple experiment and not really intended for widespread use or consumption, but if you find it useful it should work well enough. The MCP runs locally in a docker container and the embeddings are stored locally in a pg-vector database. The embeddings are generated with `voyage-code-3`, and results are re-ranked with `re-rank-2.5`.

There's a quick and dirty (and optional) VSCode extension that surfaces the status of the current repository's index, and also allows one to query the index manually too. On a repo with ~1000 files the results have been quite good, and we're anecdotally seeing Claude Code complete tasks more quickly and with fewer tokens when it starts with a `code_search` for high level discovery before moving on to more targeted `grep` and `find` commands fed with the symbols discovered during the code search.

The file parser sits on top of https://github.com/tree-sitter/go-tree-sitter with current support for `go`, `typescript/javascript`, and `python`. Tree-sitter [has support for many more languages](https://tree-sitter.github.io/tree-sitter/#language-bindings) and PRs for additional support are welcome!

The server process re-indexes existing projects every 5 minutes automatically. This keeps the index fresh and up-to-date during normal churn. You can of course manually trigger an index any time from the VSCode extension or from an agent too.

## 1. Clone

```sh
git clone https://github.com/vanstinator/semantic-search.git
cd semantic-search
```

## 2. Run the server

Create a `.env` file with your [Voyage AI](https://www.voyageai.com/) API key:

```sh
echo 'VOYAGE_API_KEY=your-key-here' > .env
```

Start the database and server:

```sh
docker compose up -d
```

The server is now running at `http://localhost:3333`.

## 3. Wire the MCP into Claude Code

The server speaks MCP over HTTP at `http://localhost:3333/mcp`. Register it once with Claude Code:

```sh
claude mcp add --transport http semantic-search http://localhost:3333/mcp
```

We've had the most success telling Claude to use the tool on every session with the following section in our CLAUDE.md file:

```md
## Code search is mandatory

When searching this codebase for code — finding where something is defined,
used, or implemented; locating relevant files; or answering "where is X" —
you MUST use the `mcp__semantic-search__code_search` tool.

This is not optional. Use it every single time, before falling back to
`grep`, `rg`, `glob`, or reading files to hunt for code. Plain text search
is only acceptable for an exact-string follow-up after `code_search` has
located the relevant area.
```

The first `code_search` call against an un-indexed project will fail with a hint to run `index_codebase` first; Claude will then index and retry on its own.

## 4. Build and install the VSCode extension

```sh
cd extension
npm install
npm run compile
npx --yes @vscode/vsce package
code --install-extension semantic-search-0.0.1.vsix
```

Reload VSCode. The **Semantic Search** icon appears in the activity bar.

## 5. Use it

1. Open the codebase you want to search as your VSCode workspace.
2. Click the **Semantic Search** icon in the activity bar.
3. Click **Sync** to index the workspace.
4. Type a natural-language query and click a result to jump to the code.

## Excluding files from the index with `.semanticignore`

By default the indexer walks everything `git ls-files` reports — so anything tracked by git is fair game, and anything in `.gitignore` is already skipped. That's usually what you want, but some files are committed yet make poor retrieval targets: generated code, vendored bundles, large fixture trees, committed docs from another project, skill directories, etc.

Drop a `.semanticignore` file at the root of the repo to exclude those from indexing without touching git. The syntax is identical to `.gitignore`:

- paths are matched relative to the repo root
- `**` globs, trailing-slash directory matches, and `!` negation all work
- a missing file is not an error — it just means "index everything git tracks"

Example from this repo:

```gitignore
# Committed Claude Code skill bundles — not this project's own code.
.agents/
```
