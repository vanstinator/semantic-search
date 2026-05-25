package chunker

import "testing"

// Regression for TS/TSX shapes that previously fell through to text chunking:
// TSX with TS-only declarations, ambient `.d.ts`-style declarations, and
// `namespace` blocks.
func TestChunkTSEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		lang string
		src  string
		want []struct{ kind, symbol string }
	}{
		{
			name: "tsx with exported interface and type",
			lang: "tsx",
			src: `import React from 'react';

export interface Props {
  title: string;
}

export type Variant = 'a' | 'b';

export default function Page(props: Props) {
  return <div>{props.title}</div>;
}
`,
			want: []struct{ kind, symbol string }{
				{"interface", "Props"},
				{"type", "Variant"},
				{"function", "Page"},
			},
		},
		{
			name: "ambient declare const + function",
			lang: "typescript",
			src: `declare const VERSION: string;
declare function init(): void;
declare class Widget { run(): void; }
`,
			want: []struct{ kind, symbol string }{
				{"const", "VERSION"},
				{"function", "init"},
				{"class", "Widget"},
			},
		},
		{
			name: "declare module .d.ts",
			lang: "typescript",
			src: `declare module 'my-lib' {
  export function bar(): number;
}
`,
			want: []struct{ kind, symbol string }{
				{"namespace", "'my-lib'"},
			},
		},
		{
			name: "exported namespace",
			lang: "typescript",
			src: `export namespace Utils {
  export function add(a: number, b: number): number { return a + b; }
}
`,
			want: []struct{ kind, symbol string }{
				{"namespace", "Utils"},
			},
		},
		{
			name: "export default function",
			lang: "typescript",
			src: `export default function handler() { return 1; }
`,
			want: []struct{ kind, symbol string }{
				{"function", "handler"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, chunks, err := Split(tc.lang, []byte(tc.src))
			if err != nil {
				t.Fatalf("Split: %v", err)
			}
			if len(chunks) != len(tc.want) {
				t.Fatalf("expected %d chunks, got %d:\n%s", len(tc.want), len(chunks), dumpChunks(chunks))
			}
			for i, c := range chunks {
				if c.Kind != tc.want[i].kind || c.Symbol != tc.want[i].symbol {
					t.Errorf("chunk %d: got kind=%s symbol=%s, want kind=%s symbol=%s",
						i, c.Kind, c.Symbol, tc.want[i].kind, tc.want[i].symbol)
				}
			}
		})
	}
}

func dumpChunks(chunks []Chunk) string {
	s := ""
	for _, c := range chunks {
		s += "  kind=" + c.Kind + " symbol=" + c.Symbol + "\n"
	}
	return s
}
