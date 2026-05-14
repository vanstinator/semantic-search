package chunker

// Line-window chunking parameters. ~200 lines per chunk with 20-line overlap
// is a reasonable starting point for markdown, json, yaml, and any code we
// don't have a grammar for. Revisit once we have retrieval-quality data.
const (
	linesPerChunk = 200
	lineOverlap   = 20
)

func chunkLines(content []byte) []Chunk {
	if len(content) == 0 {
		return nil
	}

	// lineStarts[i] is the byte offset where line (i+1) begins.
	lineStarts := []int{0}
	for i, b := range content {
		if b == '\n' && i+1 < len(content) {
			lineStarts = append(lineStarts, i+1)
		}
	}
	totalLines := len(lineStarts)

	var chunks []Chunk
	step := linesPerChunk - lineOverlap
	if step <= 0 {
		step = linesPerChunk
	}

	for start := 0; start < totalLines; start += step {
		endLine := start + linesPerChunk
		if endLine > totalLines {
			endLine = totalLines
		}
		startByte := lineStarts[start]
		var endByte int
		if endLine < totalLines {
			endByte = lineStarts[endLine]
		} else {
			endByte = len(content)
		}
		chunks = append(chunks, Chunk{
			Kind:      "text",
			StartByte: startByte,
			EndByte:   endByte,
			StartLine: start + 1,
			EndLine:   endLine,
			Content:   string(content[startByte:endByte]),
		})
		if endLine == totalLines {
			break
		}
	}
	return chunks
}
