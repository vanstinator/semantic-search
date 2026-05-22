# CLAUDE.md

## Code search is mandatory

When searching this codebase for code — finding where something is defined,
used, or implemented; locating relevant files; or answering "where is X" —
you MUST use the `mcp__semantic-search__code_search` tool.

This is not optional. Use it every single time, before falling back to
`grep`, `rg`, `glob`, or reading files to hunt for code. Plain text search
is only acceptable for an exact-string follow-up after `code_search` has
located the relevant area.
