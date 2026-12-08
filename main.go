// Command hz-csv-to-xlsx converts a CSV file to an .xlsx workbook next to it
// (same name, .xlsx extension). Every cell is written as text (number format
// "@"), so values like 00123 or 1E5 are kept exactly as they appear in the CSV.
//
// It is a Go port of the C# CsvToExcelConverter tool, with one addition: a CSV
// value longer than Excel's cell limit (32,767 characters) is reported as an
// error instead of being silently truncated.
//
// Usage:
//
//	hz-csv-to-xlsx <csv-file> [delimiter]
//
// Without a delimiter it is detected from the file; if detection or parsing
// fails, the delimiter is asked for interactively.
package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

const (
	sheetName = "Data"

	// Excel limits (https://support.microsoft.com/office/excel-specifications-and-limits-1672b34d-7043-467e-8e27-269d656771c3).
	maxCellChars = 32767 // counted in UTF-16 code units, as Excel does
	maxRows      = 1048576
	maxCols      = 16384

	// How much of the file delimiter detection looks at.
	detectBytes = 1 << 20
	detectLines = 100

	// How much of an oversized value is echoed in the error report.
	previewChars = 300
)

var candidateDelimiters = []rune{',', ';', '|', '\t'}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// errAborted means the user chose not to continue; it is not a failure.
var errAborted = errors.New("aborted by user")

// badDataError is a CSV parsing problem (malformed quotes, changing column
// count, undetectable delimiter): retrying with another delimiter may help.
type badDataError struct{ err error }

func (e *badDataError) Error() string { return e.err.Error() }
func (e *badDataError) Unwrap() error { return e.err }

// oversizedCell describes one CSV value that does not fit in an Excel cell.
type oversizedCell struct {
	ref    string // Excel reference, e.g. H149
	line   int    // line in the CSV file where the record starts
	length int    // length in UTF-16 code units
	rowKey string // first value of the row, usually an ID
	header string // value of the same column in the first row
	value  string
}

// cellLimitError means at least one value exceeds Excel's cell size. It is
// fatal: another delimiter would not make the data fit.
type cellLimitError struct{ cells []oversizedCell }

func (e *cellLimitError) Error() string {
	return fmt.Sprintf("%d value(s) exceed the Excel cell limit of %d characters; no .xlsx file was written", len(e.cells), maxCellChars)
}

var stdin = bufio.NewReader(os.Stdin)

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fmt.Println("Usage: hz-csv-to-xlsx <csv-file-path> [delimiter]")
		fmt.Println(`  delimiter: a single character, e.g. ";" (use "\t" or "tab" for a tab)`)
		os.Exit(2)
	}

	err := run(os.Args[1], os.Args[2:])
	switch {
	case err == nil:
	case errors.Is(err, errAborted):
		fmt.Println("Aborted by user")
	default:
		printError(err)
		os.Exit(1)
	}
}

func run(csvPath string, rest []string) error {
	fmt.Printf("csvPath: %s\n", csvPath)

	if ext := strings.ToLower(filepath.Ext(csvPath)); ext != ".csv" {
		return fmt.Errorf("wrong file extension: %q", ext)
	}
	if fi, err := os.Stat(csvPath); err != nil {
		return fmt.Errorf("there is no such file: %s", csvPath)
	} else if fi.IsDir() {
		return fmt.Errorf("%s is a directory", csvPath)
	}

	xlsxPath := strings.TrimSuffix(csvPath, filepath.Ext(csvPath)) + ".xlsx"
	if _, err := os.Stat(xlsxPath); err == nil {
		if err := confirmOverwrite(xlsxPath); err != nil {
			return err
		}
	}

	// Delimiter given on the command line: one attempt only.
	if len(rest) > 0 {
		delim, err := parseDelimiter(rest[0])
		if err != nil {
			return err
		}
		fmt.Println(colorize(os.Stdout, ansiGreen, fmt.Sprintf("Delimiter was passed via arguments: %q", string(delim))))
		fmt.Println("Parsing has been started, please wait...")
		return convertAndReport(csvPath, xlsxPath, delim)
	}

	// Try with delimiter detection.
	err := func() error {
		delim, err := detectDelimiter(csvPath)
		if err != nil {
			return err
		}
		fmt.Printf("Detected delimiter: %q\n", string(delim))
		fmt.Println("Parsing has been started, please wait...")
		return convertAndReport(csvPath, xlsxPath, delim)
	}()
	var bad *badDataError
	if !errors.As(err, &bad) {
		return err // success, or an error another delimiter cannot fix
	}

	printError(err)
	fmt.Print("Error detecting a delimiter. Enter the delimiter: ")
	answer, rerr := readLine()
	if rerr != nil {
		return errAborted
	}
	delim, err := parseDelimiter(answer)
	if err != nil {
		return err
	}
	fmt.Printf("Entered delimiter: %q\n", string(delim))
	fmt.Println("Parsing has been started, please wait...")
	if err := convertAndReport(csvPath, xlsxPath, delim); err != nil {
		if errors.As(err, &bad) {
			return fmt.Errorf("error parsing csv with user defined delimiter %q: %w", string(delim), err)
		}
		return err
	}
	return nil
}

func confirmOverwrite(xlsxPath string) error {
	for {
		fmt.Printf("Excel file: %q already exists. Do you want to overwrite it? (Y/n): ", xlsxPath)
		answer, err := readLine()
		if err != nil {
			fmt.Println()
			return errAborted
		}
		switch strings.ToLower(answer) {
		case "n":
			return errAborted
		case "", "y":
			return nil
		}
	}
}

func readLine() (string, error) {
	line, err := stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// parseDelimiter accepts a single character; "\t" and "tab" mean a tab.
func parseDelimiter(s string) (rune, error) {
	switch strings.ToLower(s) {
	case `\t`, "tab":
		return '\t', nil
	}
	r, size := utf8.DecodeRuneInString(s)
	if s == "" || size != len(s) || r == utf8.RuneError {
		return 0, fmt.Errorf("delimiter must be exactly one character, got %q", s)
	}
	if r == '"' || r == '\r' || r == '\n' {
		return 0, fmt.Errorf("invalid delimiter %q", s)
	}
	return r, nil
}

// convertAndReport converts the file and, for oversized values, prints a
// report of every offending cell before returning the error.
func convertAndReport(csvPath, xlsxPath string, delim rune) error {
	err := convert(csvPath, xlsxPath, delim)
	var limit *cellLimitError
	if errors.As(err, &limit) {
		reportOversized(limit.cells)
	}
	var bad *badDataError
	var parseErr *csv.ParseError
	if errors.As(err, &bad) && errors.As(err, &parseErr) {
		reportBadData(csvPath, parseErr)
	}
	if err == nil {
		fmt.Println(colorize(os.Stdout, ansiGreen, "Successfully converted to: "+xlsxPath))
	}
	return err
}

func convert(csvPath, xlsxPath string, delim rune) error {
	in, err := os.Open(csvPath)
	if err != nil {
		return err
	}
	defer in.Close()

	r := csv.NewReader(skipBOM(bufio.NewReaderSize(in, 1<<16)))
	r.Comma = delim
	r.FieldsPerRecord = 0 // every record must have as many fields as the first
	r.ReuseRecord = true

	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", sheetName); err != nil {
		return err
	}
	textStyle, err := f.NewStyle(&excelize.Style{NumFmt: 49}) // 49 = "@" (text)
	if err != nil {
		return err
	}
	sw, err := f.NewStreamWriter(sheetName)
	if err != nil {
		return err
	}

	var (
		header    []string
		oversized []oversizedCell
		cells     []any
	)
	for rowIndex := 1; ; rowIndex++ {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return &badDataError{err}
		}
		if rowIndex > maxRows {
			return fmt.Errorf("the CSV has more than %d rows, the maximum of an Excel sheet", maxRows)
		}
		if len(record) > maxCols {
			return fmt.Errorf("the CSV has %d columns, more than the %d an Excel sheet can hold", len(record), maxCols)
		}
		if rowIndex == 1 {
			header = append([]string(nil), record...)
		}

		cells = cells[:0]
		for i, value := range record {
			if n := utf16Len(value); n > maxCellChars {
				line, _ := r.FieldPos(i)
				ref, _ := excelize.CoordinatesToCellName(i+1, rowIndex)
				oversized = append(oversized, oversizedCell{
					ref:    ref,
					line:   line,
					length: n,
					rowKey: record[0],
					header: header[i],
					value:  value,
				})
			}
			cells = append(cells, excelize.Cell{StyleID: textStyle, Value: value})
		}
		if len(oversized) > 0 {
			continue // keep scanning to report every oversized value, but stop writing
		}
		ref, _ := excelize.CoordinatesToCellName(1, rowIndex)
		if err := sw.SetRow(ref, cells); err != nil {
			return fmt.Errorf("row %d: %w", rowIndex, err)
		}
	}
	if len(oversized) > 0 {
		return &cellLimitError{oversized}
	}
	if err := sw.Flush(); err != nil {
		return err
	}
	return saveAtomically(f, xlsxPath)
}

// saveAtomically writes to a temp file next to dst and renames it over dst,
// so a failed save never leaves a truncated workbook behind.
func saveAtomically(f *excelize.File, dst string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".hz-csv-to-xlsx-*.xlsx.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename

	if err := tmp.Chmod(0o644); err != nil { // CreateTemp makes it 0600
		tmp.Close()
		return err
	}
	if _, err := f.WriteTo(tmp); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", dst, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		// Rename over an existing file can fail on some mounts (e.g. /mnt/c).
		if rmErr := os.Remove(dst); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return err
		}
		return os.Rename(tmpPath, dst)
	}
	return nil
}

// utf16Len returns the length of s as Excel counts it: in UTF-16 code units.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func skipBOM(r *bufio.Reader) *bufio.Reader {
	if b, err := r.Peek(len(utf8BOM)); err == nil && bytes.Equal(b, utf8BOM) {
		r.Discard(len(utf8BOM))
	}
	return r
}

// detectDelimiter reads the start of the file and picks the candidate that
// occurs, outside quotes, the same non-zero number of times on every line,
// preferring the one that occurs most. If none is consistent, it falls back to
// a candidate present on every line.
func detectDelimiter(csvPath string) (rune, error) {
	in, err := os.Open(csvPath)
	if err != nil {
		return 0, err
	}
	defer in.Close()

	buf, err := io.ReadAll(io.LimitReader(skipBOM(bufio.NewReader(in)), detectBytes))
	if err != nil {
		return 0, err
	}
	complete := len(buf) < detectBytes // whole file read: the last line is complete

	var lines []map[rune]int
	counts := map[rune]int{}
	inQuotes, lineHasData := false, false
	for _, c := range string(buf) {
		switch {
		case c == '"':
			inQuotes = !inQuotes
			lineHasData = true
		case inQuotes:
		case c == '\n' || c == '\r':
			if lineHasData {
				lines = append(lines, counts)
				counts = map[rune]int{}
				lineHasData = false
			}
		default:
			lineHasData = true
			for _, d := range candidateDelimiters {
				if c == d {
					counts[d]++
				}
			}
		}
		if len(lines) == detectLines {
			break
		}
	}
	if lineHasData && complete && !inQuotes && len(lines) < detectLines {
		lines = append(lines, counts)
	}
	if len(lines) == 0 {
		return 0, &badDataError{errors.New("could not detect the delimiter: no complete line found")}
	}

	best, bestScore := rune(0), 0
	for _, consistentOnly := range []bool{true, false} {
		for _, d := range candidateDelimiters {
			first, total, ok := lines[0][d], 0, true
			for _, l := range lines {
				if l[d] == 0 || (consistentOnly && l[d] != first) {
					ok = false
					break
				}
				total += l[d]
			}
			if ok && total > bestScore {
				best, bestScore = d, total
			}
		}
		if best != 0 {
			return best, nil
		}
	}
	return 0, &badDataError{errors.New("could not detect the delimiter")}
}

func reportOversized(cells []oversizedCell) {
	for _, c := range cells {
		fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, "<<<<<<<<<<<"))
		fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, fmt.Sprintf(
			"Cell %s (CSV line %d, column %q, row starting with %q) is %d characters long; Excel allows at most %d (%d over).",
			c.ref, c.line, c.header, truncate(c.rowKey, 40), c.length, maxCellChars, c.length-maxCellChars)))
		fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, fmt.Sprintf("DATA (first %d characters):", previewChars)))
		fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiYellow, truncate(c.value, previewChars)))
		fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, ">>>>>>>>>>>>>"))
	}
}

func reportBadData(csvPath string, pe *csv.ParseError) {
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, fmt.Sprintf("Bad data found on line %d", pe.Line)))
	from := pe.StartLine
	if pe.Line-from > 5 {
		from = pe.Line - 5
	}
	raw, err := readLines(csvPath, from, pe.Line)
	if err != nil || raw == "" {
		return
	}
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, "Bad data row:"))
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiYellow, truncate(raw, 2000)))
}

// readLines returns lines from..to (1-based, inclusive) of the file.
func readLines(path string, from, to int) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	var out []string
	for n := 1; sc.Scan() && n <= to; n++ {
		if n >= from {
			out = append(out, sc.Text())
		}
	}
	return strings.Join(out, "\n"), sc.Err()
}

// truncate shortens s to at most n runes, marking the cut with "…".
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func printError(err error) {
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, fmt.Sprintf("error: %v", err)))
}

const (
	ansiRed    = "\x1b[31m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiReset  = "\x1b[0m"
)

// colorize wraps msg in the given ANSI color if f is a terminal and the
// NO_COLOR convention (https://no-color.org) isn't set.
func colorize(f *os.File, color, msg string) string {
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return msg
	}
	if fi, err := f.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return msg
	}
	return color + msg + ansiReset
}
