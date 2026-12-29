<!-- fastctx:begin -->
## Local file inspection

For reading, searching, and finding local files, prefer the FastCtx MCP
server's own tools — `inspect_local_file`, `grep`, and `glob` — over shell
equivalents. Use plain absolute filesystem paths, including for local
references presented as URIs. Read only what the task needs and batch text
reads with `files=[{"path": ...}, ...]`. Follow the exact continuation
parameters in a `Partial` result.

Use FastCtx's `replace` for mechanical find-and-replace across files.
Use `apply_patch` for generated content, semantic rewrites, or small edits.
<!-- fastctx:end -->
