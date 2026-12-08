// Command hz-csv-to-xlsx converts a CSV file to an .xlsx workbook next to it
// (same name, .xlsx extension). Every cell is written as text (number format
// "@"), so values like 00123 or 1E5 are kept exactly as they appear in the CSV.
//
// It is a Go port of the C# CsvToExcelConverter tool. A value longer than
// Excel's cell limit (32,767 characters) is reported as an error, or, if
// chosen, truncated to the limit.
//
// Usage:
//
//	hz-csv-to-xlsx                                   # TUI: pick a CSV in the current directory
//	hz-csv-to-xlsx [-truncate] <csv-file> [delimiter] # command-line mode
package main

import (
	"errors"
	"fmt"
	"os"
)

const usage = `Usage:
  hz-csv-to-xlsx                                     interactive TUI: pick a .csv in the current directory
  hz-csv-to-xlsx [-truncate] <csv-file> [delimiter]  convert one file

  delimiter  a single character, e.g. ";" (use "\t" or "tab" for a tab);
             detected from the file when omitted
  -truncate  cut values longer than 32,767 characters instead of failing
`

func main() {
	var (
		positional []string
		overflow   = OverflowError
	)
	for _, a := range os.Args[1:] {
		switch a {
		case "-truncate", "--truncate":
			overflow = OverflowTruncate
		case "-h", "-help", "--help":
			fmt.Print(usage)
			return
		default:
			positional = append(positional, a)
		}
	}

	var err error
	switch {
	case len(positional) == 0:
		if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
			fmt.Fprint(os.Stderr, "The TUI needs a terminal; pass a CSV file to convert without it.\n\n"+usage)
			os.Exit(2)
		}
		err = runTUI(overflow)
	case len(positional) <= 2:
		err = runCLI(positional[0], positional[1:], overflow)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	switch {
	case err == nil:
	case errors.Is(err, errAborted):
		fmt.Println("Aborted by user")
	default:
		printError(err)
		os.Exit(1)
	}
}
