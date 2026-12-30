// Command gen writes the tables of the numeric wire: the wire dictionary of the
// server, corrected where it does not say what the codec does.
//
// It is run by `go generate` in internal/schema and in CI, which compares the
// result with the committed file.
package main

import (
	"fmt"
	"os"
)

const (
	dictionaryPath  = "../../testdata/contract/docs/guide-docs/client-server-protocol-spec/wire-dictionary.json"
	correctionsPath = "data/corrections.txt"
	tablesPath      = "data/tables.txt"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "schema generator:", err)
		os.Exit(1)
	}
}

func run() error {
	dictionary, err := os.ReadFile(dictionaryPath)
	if err != nil {
		return err
	}
	corrections, err := os.ReadFile(correctionsPath)
	if err != nil {
		return err
	}
	tables, err := generate(dictionary, string(corrections))
	if err != nil {
		return err
	}
	return os.WriteFile(tablesPath, []byte(tables), 0o644)
}

// generate gives the text of the tables.
func generate(dictionary []byte, corrections string) (string, error) {
	types, err := readDictionary(dictionary)
	if err != nil {
		return "", fmt.Errorf("wire dictionary: %w", err)
	}
	if err := types.correct(corrections); err != nil {
		return "", err
	}
	if err := types.checkNames(); err != nil {
		return "", err
	}
	return types.render(), nil
}
