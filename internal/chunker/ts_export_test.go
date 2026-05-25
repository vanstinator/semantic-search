package chunker

import "testing"

// Regression: TS files where every top-level declaration is wrapped in
// `export` (a very common `types.ts` shape) used to produce zero AST chunks
// and fall back to line-based text chunking, losing all symbols and the
// import preamble.
func TestChunkTSExportedDeclarations(t *testing.T) {
	src := []byte(`import { Foo } from './foo';

export interface User {
  id: string;
  name: string;
}

export type UserId = string;

export enum Role {
  Admin,
  User,
}
`)
	preamble, chunks, err := Split("typescript", src)
	if err != nil {
		t.Fatalf("Split: %v", err)
	}
	if preamble == "" {
		t.Errorf("expected import preamble, got empty")
	}
	want := []struct{ kind, symbol string }{
		{"interface", "User"},
		{"type", "UserId"},
		{"enum", "Role"},
	}
	if len(chunks) != len(want) {
		t.Fatalf("expected %d chunks, got %d", len(want), len(chunks))
	}
	for i, c := range chunks {
		if c.Kind != want[i].kind || c.Symbol != want[i].symbol {
			t.Errorf("chunk %d: got kind=%s symbol=%s, want kind=%s symbol=%s",
				i, c.Kind, c.Symbol, want[i].kind, want[i].symbol)
		}
	}
}
