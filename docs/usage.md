# Command-line usage

```bash
# Start Pando
pando

# Scrollback-native TUI: no alt screen, finished messages are printed once into
# the terminal scrollback, only a small live region is redrawn. Native scroll and
# mouse selection; easy to scrape as text. Also PANDO_TUI_MINIMAL=1.
# Combine with --plain (or PANDO_PLAIN=1) for colorless ASCII output.
pando --minimal

# Start Pando as an MCP server (stdio + HTTP /mcp)
pando mcp-server

# Start with debug logging
pando -d

# Start with a specific working directory
pando -c /path/to/project

# Run a single prompt in non-interactive mode
pando -p "Explain the use of context in Go"

# Get response in JSON format
pando -p "Explain the use of context in Go" -f json

# Check for a newer compatible GitHub release
pando update --check

# Update the current binary in place
pando update

# Disable one MCP transport if needed
pando mcp-server --no-stdio
pando mcp-server --no-http
pando mcp-server --profile readonly   # see docs/mcp-server.md

# Convert a document (docx, pdf, xlsx, pptx, html, csv, epub, …) to Markdown
pando convert report.docx              # prints Markdown to stdout
pando convert data.xlsx -o data.md     # writes to a file
pando convert https://example.com/page # converts a web page
pando convert --list-formats           # list supported input formats

# Remote diagnostics: off by default, see docs/telemetry.md
pando telemetry status
pando telemetry enable
```

When Pando starts from a released semantic-version build, it also performs a short background
update check and prints a notice if a newer compatible release is available.
