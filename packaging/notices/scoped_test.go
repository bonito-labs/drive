package main

import (
	"strings"
	"testing"
)

func TestScopedWebComponent(t *testing.T) {
	root := t.TempDir()
	dir := "web/static/vendor/@example/"
	tree(t, root, map[string]string{
		dir + "picker.min.js": "export {}\n",
		dir + "LICENSES.txt":  "== @example/picker-1.2.3\n" + bsd2,
	})
	got, err := webComponents(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].name != "@example/picker" || got[0].purl != "pkg:npm/%40example/picker@1.2.3" {
		t.Fatalf("scoped package = %+v", got)
	}
	tree(t, root, map[string]string{dir + "LICENSES.txt": "== picker-1.2.3\n" + bsd2})
	if _, err := webComponents(root); err == nil || !strings.Contains(err.Error(), `no license section for "@example/picker"`) {
		t.Fatalf("unscoped license accepted or wrong error: %v", err)
	}
}
