package lsp

import "embed"

//go:embed testdata
var testdata embed.FS

// testFile is a source of the tests, from testdata.
func testFile(name string) string {
	b, err := testdata.ReadFile("testdata/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}
