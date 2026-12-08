# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Purpose

Single-file Go CLI (`main.go`, only dependency `github.com/xuri/excelize/v2`) that converts a CSV into an `.xlsx` next to it (same name), every cell written as text (number format `@`, style NumFmt 49). It is a port of the C# tool in `/home/holz/data/repos/cs/CsvToExcelConverter` (CsvHelper + ClosedXML). Treat that directory as read-only reference; build/run it only from a copy (e.g. `dotnet build -o out` in a scratch dir) when comparing behaviour.

## Commands

```sh
go build -o hz-csv-to-xlsx .               # build
go vet ./... && gofmt -l .                 # lint
go test ./...                              # all tests
go test -run TestCellLimit/emoji ./...     # single test / subtest
./hz-csv-to-xlsx <file.csv> [delimiter]    # delimiter: one char, or "\t" / "tab"
```

## Behavior worth knowing before changing it

- **Cell-size limit is the key addition over the C# version.** excelize silently truncates values over 32,767 chars, so `convert` checks each value itself, counting UTF-16 code units (as Excel does — an emoji counts 2). It keeps scanning to collect *all* oversized values, stops writing rows after the first, and returns `*cellLimitError`; no `.xlsx` is written. Don't remove this check assuming the library enforces it.
- **Two error types drive control flow in `run`:** `*badDataError` (CSV parse errors: bad quotes, column-count change via `FieldsPerRecord = 0`, undetectable delimiter) triggers the interactive "enter the delimiter" retry when the delimiter was auto-detected; `*cellLimitError` and everything else are fatal (exit 1). `errAborted` (user answered `n` / stdin EOF) exits 0.
- Delimiter detection (`detectDelimiter`) is quote-aware, looks at up to 1 MiB / 100 lines, and prefers a candidate (`, ; | \t`) with the same non-zero count on every line. It is intentionally better than CsvHelper's (which fails on the sample product export).
- Column-count changes are errors, matching the C# `DetectColumnCountChanges = true` (the C# app also rejects the sample eBay export for this).
- UTF-8 BOM is stripped; `encoding/csv` turns `\r\n` inside quoted fields into `\n`.
- Output goes through a temp file (`.hz-csv-to-xlsx-*.xlsx.tmp`, chmod 0644) renamed over the target; if rename fails (e.g. on `/mnt/c`), the target is removed and rename retried.
- Colored output follows `NO_COLOR` and is disabled when not a terminal.
- Equivalence with the C# tool was verified by diffing every cell of both outputs for the product sample CSV; repeat that check if changing parsing or writing.
