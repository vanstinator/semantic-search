package chunker

import (
	"os"
	"testing"
)

func TestChunkGoFileSmoke(t *testing.T) {
	content, err := os.ReadFile("../../main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	preamble, chunks, err := Split("go", content)
	if err != nil {
		t.Fatalf("Split: %v", err)
	}
	if len(chunks) == 0 {
		t.Fatalf("expected at least one chunk, got 0")
	}
	if preamble == "" {
		t.Errorf("expected a non-empty preamble (package clause + imports), got empty")
	}
	t.Logf("preamble:\n%s", preamble)
	for _, c := range chunks {
		t.Logf("kind=%s symbol=%s lines=%d-%d bytes=%d-%d",
			c.Kind, c.Symbol, c.StartLine, c.EndLine, c.StartByte, c.EndByte)
	}
}
