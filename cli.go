package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// errAborted means the user chose not to continue; it is not a failure.
var errAborted = errors.New("aborted by user")

var stdin = bufio.NewReader(os.Stdin)

// runCLI is the non-interactive-ish mode used when a CSV path is given on the
// command line. It mirrors the original C# tool.
func runCLI(csvPath string, rest []string, overflow OverflowMode) error {
	fmt.Printf("csvPath: %s\n", csvPath)

	if ext := strings.ToLower(filepath.Ext(csvPath)); ext != ".csv" {
		return fmt.Errorf("wrong file extension: %q", ext)
	}
	if fi, err := os.Stat(csvPath); err != nil {
		return fmt.Errorf("there is no such file: %s", csvPath)
	} else if fi.IsDir() {
		return fmt.Errorf("%s is a directory", csvPath)
	}

	xlsxPath := xlsxPathFor(csvPath)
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
		fmt.Println(colorize(os.Stdout, ansiGreen, "Delimiter was passed via arguments: "+delimiterName(delim)))
		return convertAndReport(csvPath, xlsxPath, Options{Delimiter: delim, Overflow: overflow})
	}

	// Try with delimiter detection.
	err := func() error {
		delim, err := detectDelimiter(csvPath)
		if err != nil {
			return err
		}
		fmt.Println("Detected delimiter: " + delimiterName(delim))
		return convertAndReport(csvPath, xlsxPath, Options{Delimiter: delim, Overflow: overflow})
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
	fmt.Println("Entered delimiter: " + delimiterName(delim))
	if err := convertAndReport(csvPath, xlsxPath, Options{Delimiter: delim, Overflow: overflow}); err != nil {
		if errors.As(err, &bad) {
			return fmt.Errorf("error parsing csv with user defined delimiter %s: %w", delimiterName(delim), err)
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

// convertAndReport converts the file and prints what went wrong, or the
// result.
func convertAndReport(csvPath, xlsxPath string, opt Options) error {
	fmt.Println("Parsing has been started, please wait...")
	res, err := Convert(context.Background(), csvPath, xlsxPath, opt)

	var limit *cellLimitError
	if errors.As(err, &limit) {
		for _, c := range limit.cells {
			printOversized(c)
		}
	}
	var bad *badDataError
	var parseErr *csv.ParseError
	if errors.As(err, &bad) && errors.As(err, &parseErr) {
		fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, fmt.Sprintf("Bad data found on line %d", parseErr.Line)))
		if raw := badDataLines(csvPath, parseErr); raw != "" {
			fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, "Bad data row:"))
			fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiYellow, raw))
		}
	}
	if err != nil {
		return err
	}
	if n := len(res.Truncated); n > 0 {
		fmt.Println(colorize(os.Stdout, ansiYellow, fmt.Sprintf("%d value(s) were truncated to %d characters", n, maxCellChars)))
	}
	fmt.Println(colorize(os.Stdout, ansiGreen, fmt.Sprintf("Successfully converted %d rows to: %s", res.Rows, xlsxPath)))
	return nil
}

func printOversized(c oversizedCell) {
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, "<<<<<<<<<<<"))
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, describeOversized(c)))
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, fmt.Sprintf("DATA (first %d characters):", previewChars)))
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiYellow, c.preview))
	fmt.Fprintln(os.Stderr, colorize(os.Stderr, ansiRed, ">>>>>>>>>>>>>"))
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
	if _, ok := os.LookupEnv("NO_COLOR"); ok || !isTerminal(f) {
		return msg
	}
	return color + msg + ansiReset
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
