package main

import (
	"bufio"
	"bytes"
	"context"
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

	// How much of an oversized value is kept for reports.
	previewChars = 300

	// How often (in rows) Convert reports progress and checks for cancellation.
	progressEvery = 500
)

var candidateDelimiters = []rune{',', ';', '|', '\t'}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// OverflowMode says what to do with a value longer than an Excel cell holds.
type OverflowMode int

const (
	OverflowError    OverflowMode = iota // fail, write nothing
	OverflowTruncate                     // cut the value to maxCellChars
)

func (m OverflowMode) String() string {
	if m == OverflowTruncate {
		return fmt.Sprintf("truncate to %d characters", maxCellChars)
	}
	return "stop with an error"
}

// Options configure Convert.
type Options struct {
	Delimiter rune
	Overflow  OverflowMode
	// Progress, if set, is called every progressEvery rows with the number
	// of rows read so far. It runs on Convert's goroutine.
	Progress func(rows int)
}

// Result describes a successful conversion.
type Result struct {
	Rows      int
	Truncated []oversizedCell // only with OverflowTruncate
}

// badDataError is a CSV parsing problem (malformed quotes, changing column
// count, undetectable delimiter): retrying with another delimiter may help.
type badDataError struct{ err error }

func (e *badDataError) Error() string { return e.err.Error() }
func (e *badDataError) Unwrap() error { return e.err }

// oversizedCell describes one CSV value that does not fit in an Excel cell.
type oversizedCell struct {
	ref     string // Excel reference, e.g. H149
	line    int    // line in the CSV file where the field starts
	length  int    // length in UTF-16 code units
	rowKey  string // first value of the row, usually an ID
	header  string // value of the same column in the first row
	preview string // first previewChars characters of the value
}

// cellLimitError means at least one value exceeds Excel's cell size. It is
// not a badDataError: another delimiter would not make the data fit.
type cellLimitError struct{ cells []oversizedCell }

func (e *cellLimitError) Error() string {
	return fmt.Sprintf("%d value(s) exceed the Excel cell limit of %d characters; no .xlsx file was written", len(e.cells), maxCellChars)
}

// xlsxPathFor returns the output path: the CSV path with an .xlsx extension.
func xlsxPathFor(csvPath string) string {
	return strings.TrimSuffix(csvPath, filepath.Ext(csvPath)) + ".xlsx"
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

// delimiterName is a readable name for a delimiter.
func delimiterName(d rune) string {
	if d == '\t' {
		return "Tab"
	}
	return fmt.Sprintf("%q", string(d))
}

// Convert writes csvPath as a workbook at xlsxPath. Nothing is written unless
// it returns a nil error. Cancelling ctx stops it with ctx.Err().
func Convert(ctx context.Context, csvPath, xlsxPath string, opt Options) (Result, error) {
	var res Result

	in, err := os.Open(csvPath)
	if err != nil {
		return res, err
	}
	defer in.Close()

	r := csv.NewReader(skipBOM(bufio.NewReaderSize(in, 1<<16)))
	r.Comma = opt.Delimiter
	r.FieldsPerRecord = 0 // every record must have as many fields as the first
	r.ReuseRecord = true

	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", sheetName); err != nil {
		return res, err
	}
	textStyle, err := f.NewStyle(&excelize.Style{NumFmt: 49}) // 49 = "@" (text)
	if err != nil {
		return res, err
	}
	sw, err := f.NewStreamWriter(sheetName)
	if err != nil {
		return res, err
	}

	var (
		header    []string
		oversized []oversizedCell
		cells     []any
	)
	for rowIndex := 1; ; rowIndex++ {
		if rowIndex%progressEvery == 0 {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			if opt.Progress != nil {
				opt.Progress(rowIndex)
			}
		}
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return res, &badDataError{err}
		}
		if rowIndex > maxRows {
			return res, fmt.Errorf("the CSV has more than %d rows, the maximum of an Excel sheet", maxRows)
		}
		if len(record) > maxCols {
			return res, fmt.Errorf("the CSV has %d columns, more than the %d an Excel sheet can hold", len(record), maxCols)
		}
		if rowIndex == 1 {
			header = append([]string(nil), record...)
		}
		res.Rows = rowIndex

		cells = cells[:0]
		for i, value := range record {
			if n := utf16Len(value); n > maxCellChars {
				line, _ := r.FieldPos(i)
				ref, _ := excelize.CoordinatesToCellName(i+1, rowIndex)
				oversized = append(oversized, oversizedCell{
					ref:     ref,
					line:    line,
					length:  n,
					rowKey:  truncate(record[0], 40),
					header:  truncate(header[i], 60),
					preview: truncate(value, previewChars),
				})
				if opt.Overflow == OverflowTruncate {
					value = truncateUTF16(value, maxCellChars)
				}
			}
			cells = append(cells, excelize.Cell{StyleID: textStyle, Value: value})
		}
		if opt.Overflow == OverflowError && len(oversized) > 0 {
			continue // keep scanning to report every oversized value, but stop writing
		}
		ref, _ := excelize.CoordinatesToCellName(1, rowIndex)
		if err := sw.SetRow(ref, cells); err != nil {
			return res, fmt.Errorf("row %d: %w", rowIndex, err)
		}
	}
	if len(oversized) > 0 {
		if opt.Overflow == OverflowError {
			return res, &cellLimitError{oversized}
		}
		res.Truncated = oversized
	}
	if err := sw.Flush(); err != nil {
		return res, err
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	return res, saveAtomically(f, xlsxPath)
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

// truncateUTF16 cuts s to at most n UTF-16 code units without splitting a
// character.
func truncateUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		units += utf16.RuneLen(r)
		if units > n {
			return s[:i]
		}
	}
	return s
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

// readFirstLine returns the first physical line of the file (BOM and line
// ending removed), cut to maxBytes.
func readFirstLine(path string, maxBytes int) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	buf, err := io.ReadAll(io.LimitReader(skipBOM(bufio.NewReader(in)), int64(maxBytes)))
	if err != nil {
		return "", err
	}
	if i := bytes.IndexAny(buf, "\r\n"); i >= 0 {
		buf = buf[:i]
	}
	return strings.ToValidUTF8(string(buf), "�"), nil
}

// readFirstRecord parses the first CSV record with the given delimiter,
// leniently, so a preview can be shown even for files with bad quoting.
func readFirstRecord(path string, delim rune) ([]string, error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	r := csv.NewReader(skipBOM(bufio.NewReader(in)))
	r.Comma = delim
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	return r.Read()
}

// countOutsideQuotes counts each candidate delimiter in line, ignoring
// characters inside double quotes.
func countOutsideQuotes(line string) map[rune]int {
	counts := map[rune]int{}
	inQuotes := false
	for _, c := range line {
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if !inQuotes {
			counts[c]++
		}
	}
	return counts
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

// badDataLines returns the raw CSV lines around a parse error (at most 6).
func badDataLines(csvPath string, pe *csv.ParseError) string {
	from := pe.StartLine
	if pe.Line-from > 5 {
		from = pe.Line - 5
	}
	raw, _ := readLines(csvPath, from, pe.Line)
	return truncate(raw, 2000)
}

// describeOversized is a one-line description of an oversized cell.
func describeOversized(c oversizedCell) string {
	return fmt.Sprintf("Cell %s (CSV line %d, column %q, row starting with %q) is %d characters long; Excel allows at most %d (%d over).",
		c.ref, c.line, c.header, c.rowKey, c.length, maxCellChars, c.length-maxCellChars)
}

// truncate shortens s to at most n runes, marking the cut with "…".
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
