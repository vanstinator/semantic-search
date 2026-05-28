# Semantic Search

Semantic code search over your codebase, with a VSCode sidebar extension. This is a simple experiment and not really intended for widespread use or consumption, but if you find it useful it should work well enough. The MCP runs locally in a docker container and the embeddings are stored locally in a pg-vector database. The embeddings are generated with `voyage-code-3`, and results are re-ranked with `re-rank-2.5`. There's a quick and dirty (and optional) VSCode extension that surfaces the status of the current repository's index, and also allows one to query the index manually too. On a repo with ~1000 files the results have been quite good, and we're anecdotally seeing Claude Code complete tasks more quickly and with fewer tokens when it starts with a `code_search` for high level discovery before moving on to more targeted `grep` and `find` commands fed with the symbols discovered during the code search.

The file parser sits on top of https://github.com/tree-sitter/go-tree-sitter with current support for `go`, `typescript/javascript`, and `python`. Tree-sitter [has support for many more languages](https://tree-sitter.github.io/tree-sitter/#language-bindings) and PRs for additional support are welcome!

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

## 3. Build and install the VSCode extension

```sh
cd extension
npm install
npm run compile
npx --yes @vscode/vsce package
code --install-extension semantic-search-0.0.1.vsix
```

Reload VSCode. The **Semantic Search** icon appears in the activity bar.

## 4. Use it

1. Open the codebase you want to search as your VSCode workspace.
2. Click the **Semantic Search** icon in the activity bar.
3. Click **Sync** to index the workspace.
4. Type a natural-language query and click a result to jump to the code.
