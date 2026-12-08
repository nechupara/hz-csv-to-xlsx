package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func writeCSV(t *testing.T, content string) (csvPath, xlsxPath string) {
	t.Helper()
	dir := t.TempDir()
	csvPath = filepath.Join(dir, "in.csv")
	if err := os.WriteFile(csvPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return csvPath, filepath.Join(dir, "in.xlsx")
}

// convert runs Convert in the default (error on oversized values) mode.
func convert(csvPath, xlsxPath string, delim rune) error {
	_, err := Convert(context.Background(), csvPath, xlsxPath, Options{Delimiter: delim})
	return err
}

func readCell(t *testing.T, xlsxPath, ref string) string {
	t.Helper()
	f, err := excelize.OpenFile(xlsxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	v, err := f.GetCellValue(sheetName, ref)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCellLimit(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{"exactly at limit", strings.Repeat("a", maxCellChars), false},
		{"one over limit", strings.Repeat("a", maxCellChars+1), true},
		{"cyrillic over limit", strings.Repeat("ж", maxCellChars+1), true},
		// An emoji is 2 UTF-16 units in Excel: 16384 of them = 32768 units.
		{"emoji counted as UTF-16", strings.Repeat("😀", maxCellChars/2+1), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			csvPath, xlsxPath := writeCSV(t, "id;text\n1;\""+tt.value+"\"\n")
			err := convert(csvPath, xlsxPath, ';')

			var limit *cellLimitError
			if tt.wantErr {
				if !errors.As(err, &limit) {
					t.Fatalf("want cellLimitError, got %v", err)
				}
				if c := limit.cells[0]; c.ref != "B2" || c.header != "text" || c.rowKey != "1" || c.line != 2 {
					t.Errorf("unexpected report: %+v", c)
				}
				if _, err := os.Stat(xlsxPath); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("xlsx must not be written, stat err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f, err := excelize.OpenFile(xlsxPath)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			got, _ := f.GetCellValue(sheetName, "B2")
			if got != tt.value {
				t.Errorf("value changed: len %d, want %d", len(got), len(tt.value))
			}
		})
	}
}

func TestReportsAllOversizedCells(t *testing.T) {
	big := strings.Repeat("x", maxCellChars+1)
	csvPath, xlsxPath := writeCSV(t, "a,b\n"+big+",ok\nok,"+big+"\n")
	var limit *cellLimitError
	if err := convert(csvPath, xlsxPath, ','); !errors.As(err, &limit) {
		t.Fatalf("want cellLimitError, got %v", err)
	}
	if len(limit.cells) != 2 || limit.cells[0].ref != "A2" || limit.cells[1].ref != "B3" {
		t.Errorf("got %+v", limit.cells)
	}
}

func TestConvertKeepsTextAndBOM(t *testing.T) {
	csvPath, xlsxPath := writeCSV(t, "\xEF\xBB\xBFid;code;note\n1;00123;\"multi\nline; with \"\"quotes\"\"\"\n")
	if err := convert(csvPath, xlsxPath, ';'); err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenFile(xlsxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for ref, want := range map[string]string{
		"A1": "id", "B2": "00123", "C2": "multi\nline; with \"quotes\"",
	} {
		if got, _ := f.GetCellValue(sheetName, ref); got != want {
			t.Errorf("%s = %q, want %q", ref, got, want)
		}
	}
}

func TestBadData(t *testing.T) {
	for name, content := range map[string]string{
		"bare quote":          "a;b\n1;x\"y\n",
		"column count change": "a;b\n1;2;3\n",
	} {
		t.Run(name, func(t *testing.T) {
			csvPath, xlsxPath := writeCSV(t, content)
			var bad *badDataError
			if err := convert(csvPath, xlsxPath, ';'); !errors.As(err, &bad) {
				t.Fatalf("want badDataError, got %v", err)
			}
		})
	}
}

func TestDetectDelimiter(t *testing.T) {
	tests := map[string]rune{
		"a;b;c\n1;2;3\n":                 ';',
		"a,b,c\n1,2,3\n":                 ',',
		"a\tb\n1\t2\n":                   '\t',
		"a;b\n\"x,y,z\";2\n\"p,q\";3\n":  ';', // commas inside quotes ignored
		"id;name\n1;\"a\nb,c,d\"\n2;e\n": ';', // quoted newline doesn't split a line
	}
	for content, want := range tests {
		csvPath, _ := writeCSV(t, content)
		got, err := detectDelimiter(csvPath)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", content, got, err, want)
		}
	}
}

func TestParseDelimiter(t *testing.T) {
	for in, want := range map[string]rune{";": ';', `\t`: '\t', "tab": '\t', "|": '|'} {
		if got, err := parseDelimiter(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", ";;", `"`, "\n"} {
		if _, err := parseDelimiter(in); err == nil {
			t.Errorf("%q: want error", in)
		}
	}
}

func TestTruncateMode(t *testing.T) {
	tests := []struct {
		name, value, want string
	}{
		{"ascii", strings.Repeat("a", maxCellChars+10), strings.Repeat("a", maxCellChars)},
		{"cyrillic", strings.Repeat("ж", maxCellChars+1), strings.Repeat("ж", maxCellChars)},
		// 32766 units of 'a' + emoji (2 units) would be 32768: the emoji must
		// be dropped whole, not split into half a surrogate pair.
		{"no split surrogate", strings.Repeat("a", maxCellChars-1) + "😀", strings.Repeat("a", maxCellChars-1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			csvPath, xlsxPath := writeCSV(t, "id;text\n1;\""+tt.value+"\"\n2;short\n")
			res, err := Convert(context.Background(), csvPath, xlsxPath, Options{Delimiter: ';', Overflow: OverflowTruncate})
			if err != nil {
				t.Fatal(err)
			}
			if res.Rows != 3 || len(res.Truncated) != 1 || res.Truncated[0].ref != "B2" {
				t.Errorf("result = %+v", res)
			}
			if got := readCell(t, xlsxPath, "B2"); got != tt.want {
				t.Errorf("B2 has %d UTF-16 units, want %d", utf16Len(got), utf16Len(tt.want))
			}
			if got := readCell(t, xlsxPath, "B3"); got != "short" {
				t.Errorf("B3 = %q", got)
			}
		})
	}
}

func TestConvertCancel(t *testing.T) {
	csvPath, xlsxPath := writeCSV(t, strings.Repeat("a;b\n", progressEvery*2))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Convert(ctx, csvPath, xlsxPath, Options{Delimiter: ';'}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if fileExists(xlsxPath) {
		t.Error("xlsx must not be written")
	}
}

func TestReadFirstLine(t *testing.T) {
	csvPath, _ := writeCSV(t, "\xEF\xBB\xBFa;\"b\";c\r\n1;2;3\n")
	got, err := readFirstLine(csvPath, 1024)
	if err != nil || got != `a;"b";c` {
		t.Errorf("got %q, %v", got, err)
	}
}
