package chunker

import (
	"fmt"
	"strings"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
	tsjs "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tspy "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tsts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// langSpec wires a tree-sitter language to a per-language extractor that
// decides which top-level nodes become chunks and what their symbol is.
type langSpec struct {
	language *tree_sitter.Language
	// extract inspects a top-level node and returns (kind, symbol, true) if it
	// should become a chunk. It may recurse for wrappers like
	// export_statement / decorated_definition.
	extract func(node *tree_sitter.Node, content []byte) (kind, symbol string, ok bool)
	// preambleKinds is the set of top-level node kinds that form the file
	// preamble — the package/module clause and import declarations. Their text
	// is concatenated and returned alongside the chunks rather than chunked.
	preambleKinds map[string]bool
	// version is bumped whenever this language's extractor or preamble logic
	// changes in a way that should force previously-indexed files to be
	// re-chunked. The indexer persists it on each file row and re-processes
	// any file whose stored version is below the current value.
	version int
}

// Preamble node kinds per grammar family — the package/module clause and
// import declarations that lead a file.
var (
	goPreambleKinds = map[string]bool{"package_clause": true, "import_declaration": true}
	jsPreambleKinds = map[string]bool{"import_statement": true}
	pyPreambleKinds = map[string]bool{"import_statement": true, "import_from_statement": true}
)

var codeLanguages = map[string]langSpec{
	"go":         {language: tree_sitter.NewLanguage(tsgo.Language()), extract: extractGo, preambleKinds: goPreambleKinds},
	"javascript": {language: tree_sitter.NewLanguage(tsjs.Language()), extract: extractJSLike, preambleKinds: jsPreambleKinds},
	"jsx":        {language: tree_sitter.NewLanguage(tsjs.Language()), extract: extractJSLike, preambleKinds: jsPreambleKinds},
	// version 1 (2026-05-25): extractTSLike learned export_statement,
	// ambient_declaration, internal_module/module, function_signature.
	"typescript": {language: tree_sitter.NewLanguage(tsts.LanguageTypescript()), extract: extractTSLike, preambleKinds: jsPreambleKinds, version: 1},
	"tsx":        {language: tree_sitter.NewLanguage(tsts.LanguageTSX()), extract: extractTSLike, preambleKinds: jsPreambleKinds, version: 1},
	"python":     {language: tree_sitter.NewLanguage(tspy.Language()), extract: extractPython, preambleKinds: pyPreambleKinds},
}

// LanguageVersion returns the current chunker version for a language. The
// indexer persists this on each file row so a chunker change can force
// previously-indexed files to be re-processed: bump a language's version in
// codeLanguages above and the next index run will re-chunk every file in that
// language. Languages without an AST grammar (or unknown languages) report 0.
func LanguageVersion(language string) int {
	return codeLanguages[language].version
}

func chunkAST(spec langSpec, content []byte) (string, []Chunk, error) {
	parser := tree_sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(spec.language); err != nil {
		return "", nil, fmt.Errorf("chunker: set language: %w", err)
	}

	tree := parser.Parse(content, nil)
	if tree == nil {
		return "", nil, fmt.Errorf("chunker: parse returned nil tree")
	}
	defer tree.Close()

	root := tree.RootNode()
	if root == nil {
		return "", nil, nil
	}

	var preamble []string
	var chunks []Chunk
	count := root.NamedChildCount()
	for i := uint(0); i < count; i++ {
		child := root.NamedChild(i)
		if child == nil {
			continue
		}
		if spec.preambleKinds[child.Kind()] {
			preamble = append(preamble, nodeText(child, content))
			continue
		}
		kind, symbol, ok := spec.extract(child, content)
		if !ok {
			continue
		}
		chunks = append(chunks, makeChunk(child, content, kind, symbol))
	}
	return strings.Join(preamble, "\n"), chunks, nil
}

func makeChunk(n *tree_sitter.Node, content []byte, kind, symbol string) Chunk {
	startByte, endByte := n.ByteRange()
	startPos := n.StartPosition()
	endPos := n.EndPosition()
	// tree-sitter reports zero-indexed rows; convert to 1-indexed for display.
	startLine := int(startPos.Row) + 1
	endLine := int(endPos.Row) + 1
	if endPos.Column == 0 && endLine > startLine {
		// EndPosition points at the byte AFTER the node — when the node ends
		// at a newline that puts us on the next line at column 0. Walk back
		// one line so the displayed range matches the human-visible content.
		endLine--
	}
	return Chunk{
		Kind:      kind,
		Symbol:    symbol,
		StartByte: int(startByte),
		EndByte:   int(endByte),
		StartLine: startLine,
		EndLine:   endLine,
		Content:   string(content[startByte:endByte]),
	}
}

func nodeText(n *tree_sitter.Node, content []byte) string {
	if n == nil {
		return ""
	}
	start, end := n.ByteRange()
	if int(end) > len(content) {
		return ""
	}
	return string(content[start:end])
}

// singleSpecName returns the declared name when a const/var declaration holds
// exactly one spec of specKind, and "" for grouped declarations like
// `const ( a = 1; b = 2 )` where no single name represents the chunk.
func singleSpecName(n *tree_sitter.Node, content []byte, specKind string) string {
	var name string
	count := 0
	for i := uint(0); i < n.NamedChildCount(); i++ {
		spec := n.NamedChild(i)
		if spec == nil || spec.Kind() != specKind {
			continue
		}
		count++
		if count > 1 {
			return ""
		}
		name = nodeText(spec.ChildByFieldName("name"), content)
	}
	return name
}

// --- per-language extractors ---

func extractGo(n *tree_sitter.Node, content []byte) (string, string, bool) {
	switch n.Kind() {
	case "function_declaration":
		return "function", nodeText(n.ChildByFieldName("name"), content), true
	case "method_declaration":
		return "method", nodeText(n.ChildByFieldName("name"), content), true
	case "type_declaration":
		// Most type_declarations contain a single type_spec; grab its name.
		for i := uint(0); i < n.NamedChildCount(); i++ {
			spec := n.NamedChild(i)
			if spec != nil && spec.Kind() == "type_spec" {
				return "type", nodeText(spec.ChildByFieldName("name"), content), true
			}
		}
		return "type", "", true
	case "const_declaration":
		return "const", singleSpecName(n, content, "const_spec"), true
	case "var_declaration":
		return "var", singleSpecName(n, content, "var_spec"), true
	}
	return "", "", false
}

func extractPython(n *tree_sitter.Node, content []byte) (string, string, bool) {
	switch n.Kind() {
	case "function_definition":
		return "function", nodeText(n.ChildByFieldName("name"), content), true
	case "class_definition":
		return "class", nodeText(n.ChildByFieldName("name"), content), true
	case "decorated_definition":
		def := n.ChildByFieldName("definition")
		if def == nil {
			return "", "", false
		}
		switch def.Kind() {
		case "function_definition":
			return "function", nodeText(def.ChildByFieldName("name"), content), true
		case "class_definition":
			return "class", nodeText(def.ChildByFieldName("name"), content), true
		}
	case "expression_statement":
		// Module-level `NAME = ...` config/constant assignments. A bare
		// docstring or call is also an expression_statement; only an
		// assignment child becomes a chunk.
		if n.NamedChildCount() == 1 {
			if assign := n.NamedChild(0); assign != nil && assign.Kind() == "assignment" {
				return "variable", nodeText(assign.ChildByFieldName("left"), content), true
			}
		}
	}
	return "", "", false
}

func extractJSLike(n *tree_sitter.Node, content []byte) (string, string, bool) {
	switch n.Kind() {
	case "function_declaration", "generator_function_declaration":
		return "function", nodeText(n.ChildByFieldName("name"), content), true
	case "class_declaration":
		return "class", nodeText(n.ChildByFieldName("name"), content), true
	case "export_statement":
		// `export function foo()`, `export class Foo`, `export const foo = ...`
		decl := n.ChildByFieldName("declaration")
		if decl == nil {
			return "", "", false
		}
		return extractJSLike(decl, content)
	case "lexical_declaration", "variable_declaration":
		// `const foo = () => {}` / `let foo = function() {}` chunk as the
		// function or class; any other top-level binding (`const FOO = 42`,
		// `const config = {...}`) chunks as a value declaration.
		kind := "variable"
		if kw := n.Child(0); kw != nil && nodeText(kw, content) == "const" {
			kind = "const"
		}
		var symbol string
		for i := uint(0); i < n.NamedChildCount(); i++ {
			decl := n.NamedChild(i)
			if decl == nil || decl.Kind() != "variable_declarator" {
				continue
			}
			name := nodeText(decl.ChildByFieldName("name"), content)
			if symbol == "" {
				symbol = name
			}
			value := decl.ChildByFieldName("value")
			if value == nil {
				continue
			}
			switch value.Kind() {
			case "arrow_function", "function_expression":
				return "function", name, true
			case "class":
				return "class", name, true
			}
		}
		return kind, symbol, true
	}
	return "", "", false
}

func extractTSLike(n *tree_sitter.Node, content []byte) (string, string, bool) {
	switch n.Kind() {
	case "interface_declaration":
		return "interface", nodeText(n.ChildByFieldName("name"), content), true
	case "type_alias_declaration":
		return "type", nodeText(n.ChildByFieldName("name"), content), true
	case "enum_declaration":
		return "enum", nodeText(n.ChildByFieldName("name"), content), true
	case "abstract_class_declaration":
		return "class", nodeText(n.ChildByFieldName("name"), content), true
	case "function_signature":
		// `declare function foo(): void;` — a body-less function declaration.
		return "function", nodeText(n.ChildByFieldName("name"), content), true
	case "internal_module", "module":
		// `namespace Foo {}` (internal_module) and `declare module 'x' {}`
		// (module). Chunk the whole block under its name; we don't recurse
		// into the body — nested members are best kept with the surrounding
		// namespace context.
		return "namespace", nodeText(n.ChildByFieldName("name"), content), true
	case "ambient_declaration":
		// `declare ...` wraps the real declaration (function_signature,
		// class_declaration, lexical_declaration, module, ...). Recurse so
		// each lands in the right bucket. Common in `.d.ts` files.
		if c := n.NamedChild(0); c != nil {
			return extractTSLike(c, content)
		}
		return "", "", false
	case "export_statement":
		// Intercept before extractJSLike — its export_statement case recurses
		// into itself and would miss TS-only declarations like
		// `export interface Foo {}`, `export type Bar = ...`, `export enum Baz {}`.
		decl := n.ChildByFieldName("declaration")
		if decl == nil {
			return "", "", false
		}
		return extractTSLike(decl, content)
	}
	return extractJSLike(n, content)
}
