// Package chunker splits a file into retrievable chunks. Code files are
// chunked along AST boundaries via tree-sitter (one chunk per top-level
// declaration: function, class, type, const, etc.). Files we don't have a
// grammar for — or whose AST yields no chunks — fall back to fixed line
// windows. Split also returns a per-file preamble (the package/module clause
// and import block) for callers to prepend to each chunk as embedding context.
package chunker

// Chunk is the unit we embed and store. Line and byte ranges are inclusive of
// the start and exclusive of the end (Go convention).
type Chunk struct {
	Language string
	// Kind is the AST node category the chunk came from, or "text" for the
	// line-window fallback. Examples: "function", "method", "type",
	// "interface", "class", "const", "var", "variable", "text".
	Kind string
	// Symbol is the declared identifier, when one applies (e.g. function or
	// type name). Empty for "text" chunks and for declarations without a
	// useful name.
	Symbol string

	StartByte int
	EndByte   int
	// StartLine and EndLine are 1-indexed for human display.
	StartLine int
	EndLine   int

	Content string
}

// Split splits content into chunks using the strategy appropriate for the
// file's language, and returns the file preamble (package/module clause and
// imports) for code languages. language is one of the identifiers produced by
// internal/walker; an unknown or unsupported language falls back to
// line-window chunking and an empty preamble.
func Split(language string, content []byte) (string, []Chunk, error) {
	if spec, ok := codeLanguages[language]; ok {
		preamble, chunks, err := chunkAST(spec, content)
		if err != nil {
			return "", nil, err
		}
		if len(chunks) > 0 {
			for i := range chunks {
				chunks[i].Language = language
			}
			return preamble, chunks, nil
		}
	}
	chunks := chunkLines(content)
	for i := range chunks {
		chunks[i].Language = language
	}
	return "", chunks, nil
}
