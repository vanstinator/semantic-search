# Semantic Search

Semantic code search over your codebase, with a VSCode sidebar extension.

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
