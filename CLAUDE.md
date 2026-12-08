# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Purpose

Go CLI/TUI that converts a CSV into an `.xlsx` next to it (same name), every cell written as text (number format `@`, style NumFmt 49). It is a port of the C# tool in `/home/holz/data/repos/cs/CsvToExcelConverter` (CsvHelper + ClosedXML). Treat that directory as read-only reference; build/run it only from a copy (e.g. `dotnet build -o out` in a scratch dir) when comparing behaviour.

## Commands

```sh
go build -o hz-csv-to-xlsx .                    # build
go vet ./... && gofmt -l .                      # lint
go test ./...                                   # all tests
go test -run TestTUIFlow -v ./...               # single test; -v logs rendered TUI screens
./hz-csv-to-xlsx                                # TUI: pick a .csv from the current directory
./hz-csv-to-xlsx [-truncate] <file.csv> [delim] # CLI mode; delim is one char, or "\t" / "tab"
```

## Layout

- `convert.go` — the core, no printing: `Convert(ctx, csvPath, xlsxPath, Options)` plus delimiter detection and preview helpers (`readFirstLine`, `readFirstRecord`, `countOutsideQuotes`). Both front ends call it.
- `cli.go` — mode used when a path is given; mirrors the C# app's flow (overwrite prompt, auto-detect, on bad data ask for a delimiter and retry once).
- `tui.go` — Bubble Tea v2 app (`charm.land/bubbletea/v2`, `bubbles/v2`, `lipgloss/v2` — note the `charm.land` import paths, not `github.com/charmbracelet`). Screens: files → settings → (confirm overwrite) → running → result. `main.go` starts it when there are no positional args and stdin/stdout are terminals.
- TUI tests drive `model.Update` with `tea.KeyPressMsg` and run the conversion by unpacking the `tea.BatchMsg` returned on enter (`finish` in `tui_test.go`); assert on `ansi.Strip(m.View().Content)`.

## Behavior worth knowing before changing it

- **Cell-size limit.** excelize silently truncates values over 32,767 chars, so `Convert` checks each value itself, counting UTF-16 code units (as Excel does — an emoji counts 2). `OverflowError` (default) keeps scanning to collect *all* oversized values, writes nothing, returns `*cellLimitError`. `OverflowTruncate` cuts with `truncateUTF16` (never splits a surrogate pair) and lists the cut cells in `Result.Truncated`. `oversizedCell` keeps only a 300-char preview, not the value.
- **Error types drive control flow:** `*badDataError` (parse errors: bad quotes, column-count change via `FieldsPerRecord = 0`, undetectable delimiter) is the "try another delimiter" case; `*cellLimitError` is not. In CLI, `errAborted` exits 0.
- Delimiter detection (`detectDelimiter`) is quote-aware, looks at up to 1 MiB / 100 lines, and prefers a candidate (`, ; | \t`) with the same non-zero count on every line. It is intentionally better than CsvHelper's (which fails on the sample product export).
- In the TUI, the settings screen's "Auto" choice is the detected delimiter; if detection failed, converting is refused until one is chosen. The first-record column preview is cached per delimiter in `model.records` (a map, so the cache is shared across the value-receiver model copies).
- `Convert` checks `ctx` every 500 rows (`progressEvery`) and reports progress through `Options.Progress`; the TUI stores it in an `atomic.Int64` read on spinner ticks. Ctrl+C while running cancels and quits once `Convert` returns.
- Column-count changes are errors, matching the C# `DetectColumnCountChanges = true` (the C# app also rejects the sample eBay export for this).
- UTF-8 BOM is stripped; `encoding/csv` turns `\r\n` inside quoted fields into `\n`.
- Output goes through a temp file (`.hz-csv-to-xlsx-*.xlsx.tmp`, chmod 0644) renamed over the target; if rename fails (e.g. on `/mnt/c`), the target is removed and rename retried. Nothing is written on any error or cancel.
- Equivalence with the C# tool was verified by diffing every cell of both outputs for the product sample CSV; repeat that check if changing parsing or writing.
