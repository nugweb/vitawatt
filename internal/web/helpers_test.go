package web

import (
	"html/template"
	"os"
)

type templateHTML = template.HTML

// readSource returns a Go source file of this package, for tests that scan code.
func readSource(name string) (string, error) {
	b, err := os.ReadFile(name)
	return string(b), err
}
