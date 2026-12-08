# hz-csv-to-xlsx

Converts a CSV file to an Excel workbook (`.xlsx`) saved next to it with the same name. Every cell is stored as **text**, so values like `00123`, `1E5` or long article numbers stay exactly as they are in the CSV.

It has an interactive terminal UI for picking the file and settings, and a command-line mode for one-off or scripted use.

## Build

Requires Go 1.27+.

```sh
go build -o hz-csv-to-xlsx .

# Windows executable
GOOS=windows GOARCH=amd64 go build -o hz-csv-to-xlsx.exe .
```

## Interactive mode (TUI)

Run it without arguments in the folder that contains your CSV files:

```sh
cd /path/to/csv/files
hz-csv-to-xlsx
```

1. **Choose a file** from the `.csv` files in the current folder. Files that already have an `.xlsx` are marked.
2. **Check the settings:**
   - The **first line** of the file is shown with the selected delimiter highlighted (quoted text in blue), along with how often `,` `;` `|` and Tab occur outside quotes and which delimiter was detected.
   - The **first row split into columns** with the selected delimiter. If it shows a single column, the delimiter is probably wrong.
   - **Delimiter:** Auto (detected), `;`, `,`, Tab, `|`, or Custom (type any single character).
   - **Too-long cells:** *Stop with error* or *Truncate to 32767* (see below).
3. **Convert.** If the `.xlsx` already exists you are asked before it is overwritten.
4. **Result:** the number of rows converted, or what went wrong — the cells that are too long, or the CSV lines that could not be parsed. From here you can go back to the settings, pick another file, or quit.

| Key | Action |
| --- | --- |
| ↑ / ↓ | move between files or settings |
| ← / → | change the selected setting |
| Enter | choose file / convert |
| Esc | back |
| q | quit (file list and result screens) |
| Ctrl+C | quit; cancels a running conversion |

## Command-line mode

```sh
hz-csv-to-xlsx [-truncate] <file.csv> [delimiter]
```

- `delimiter` — a single character, e.g. `";"`. Use `"\t"` or `tab` for a tab. When omitted, it is detected from the file; if the file can't be parsed with the detected delimiter, you are asked to enter one.
- `-truncate` — cut values that are too long instead of failing.

Examples:

```sh
hz-csv-to-xlsx products.csv
hz-csv-to-xlsx products.csv ";"
hz-csv-to-xlsx -truncate categories.csv
```

The exit code is `0` on success (or when you decline to overwrite), `1` on any error and `2` on wrong usage.

## Values longer than an Excel cell

An Excel cell holds at most **32,767 characters**. Characters are counted the way Excel counts them, so an emoji counts as 2.

- **Stop with error** (default): the whole file is checked and every value that is too long is reported with its cell (e.g. `H149`), CSV line, column name and the row's first value (usually the ID). No `.xlsx` is written.
- **Truncate:** too-long values are cut to 32,767 characters and the file is converted. The result lists which cells were cut.

## Other behavior

- Every row must have the same number of columns as the first one; otherwise the conversion fails and shows the offending line.
- A UTF-8 byte-order mark at the start of the file is ignored.
- Line breaks inside quoted values are kept (Windows `\r\n` becomes `\n`).
- The sheet is named `Data`.
- The workbook is written to a temporary file first, so a failed or cancelled conversion never leaves a broken `.xlsx` behind.
- Colored output in command-line mode respects [`NO_COLOR`](https://no-color.org).

## Development

```sh
go vet ./...
go test ./...
go test -run TestTUIFlow -v ./...   # logs the rendered TUI screens
```

This is a Go port of the C# `CsvToExcelConverter` tool. For the same input it produces the same cell values; on top of that it reports too-long values instead of failing with an unclear error, can truncate them, and has the TUI.
