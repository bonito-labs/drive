package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	mit = `MIT License

Copyright (c) 2020 Someone

Permission is hereby granted, free of charge, to any person obtaining a copy of
this software, to deal in it without restriction.

The above copyright notice and this permission notice shall be included in all
copies.

THE SOFTWARE IS PROVIDED "AS IS".
`
	bsd2 = `Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:
1. Redistributions of source code must retain the above copyright notice.
2. Redistributions in binary form must reproduce the above copyright notice.
`
	isc = `Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.
`
	gpl = `                    GNU GENERAL PUBLIC LICENSE
                       Version 3, 29 June 2007
`
	ofl = `SIL OPEN FONT LICENSE Version 1.1
PERMISSION & CONDITIONS
`
)

func TestClassify(t *testing.T) {
	zeroBSD := "Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted.\n"
	for _, c := range []struct{ text, ids, refused string }{
		{mit, "MIT", ""},
		{bsd2, "BSD-2-Clause", ""},
		{bsd2 + "Neither the name may be used to endorse or promote products derived from this software.", "BSD-3-Clause", ""},
		{bsd2 + "All advertising materials mentioning features must say so.", "BSD-2-Clause", "BSD-4-Clause"},
		{isc, "ISC", ""},
		{zeroBSD, "0BSD", ""},
		{"Apache License\nVersion 2.0, January 2004\n2. Grant of Copyright License.", "Apache-2.0", ""},
		{`Mozilla Public License Version 2.0. "Covered Software" ... the GNU General Public License, Version 2.0`, "MPL-2.0", ""},
		{"This is free and unencumbered software released into the public domain.", "Unlicense", ""},
		{"SQLite Is Public Domain", publicDomain, ""},
		{gpl, "", "GPL"},
		{"GNU LESSER GENERAL PUBLIC LICENSE\nVersion 2.1, February 1999", "", "LGPL"},
		{mit + "\nCommons Clause License Condition v1.0", "MIT", "Commons Clause"},
		{"You may use this on Tuesdays.", "", ""},
	} {
		if got := strings.Join(classify(c.text), " "); got != c.ids {
			t.Errorf("classify(%.40q) = %q, want %q", c.text, got, c.ids)
		}
		if got := refused(c.text); got != c.refused {
			t.Errorf("refused(%.40q) = %q, want %q", c.text, got, c.refused)
		}
	}
}

func tree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		name = filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeModule is a program that links one package of a local module, which has
// a license of its own inside another, and a package that nothing imports.
func fakeModule(t *testing.T, changes map[string]string) string {
	files := map[string]string{
		"go.mod":                         "module example.com/app\n\ngo 1.26\n\nrequire example.com/dep v1.2.3\n\nreplace example.com/dep => ./dep\n",
		"cmd/app/main.go":                "package main\n\nimport _ \"example.com/dep/used\"\n\nfunc main() {}\n",
		"dep/go.mod":                     "module example.com/dep\n\ngo 1.26\n",
		"dep/LICENSE":                    mit,
		"dep/NOTICE":                     "Dep by Someone\n",
		"dep/used/used.go":               "package used\n",
		"dep/used/LICENSE":               isc,
		"dep/unused/unused.go":           "package unused\n",
		"dep/unused/LICENSE":             gpl,
		"web/static/app.js":              "// ours\n",
		"web/static/vendor/lib.js":       "export {}\n",
		"web/static/vendor/LICENSES.txt": "Vendored.\n\n== lib-2.0.1\n" + bsd2,
		"web/static/fonts/a.woff2":       "font",
		"web/static/fonts/OFL.txt":       ofl,
	}
	for name, text := range changes {
		files[name] = text
	}
	root := t.TempDir()
	for name, text := range files {
		if text == "" {
			delete(files, name)
		}
	}
	tree(t, root, files)
	// A temporary folder may be reached through a link, which go list resolves.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func collectFake(t *testing.T, changes map[string]string) ([]component, error) {
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "off")
	return collect(fakeModule(t, changes), "./cmd/app", []string{"linux/amd64", "windows/amd64"})
}

func TestCollect(t *testing.T) {
	components, err := collectFake(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range components {
		got = append(got, c.name+"@"+c.version+" "+strings.Join(c.licenses, "+"))
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{
		"example.com/dep@v1.2.3 ISC+MIT", "Go standard library@", " BSD-3-Clause",
		"lib@2.0.1 BSD-2-Clause", "web/static/fonts@ OFL-1.1",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("components lack %q:\n%s", want, all)
		}
	}
	if len(components) != 4 {
		t.Errorf("got %d components:\n%s", len(components), all)
	}
	text := render(components)
	for _, want := range []string{"Dep by Someone", "used/LICENSE", "Vendored.\n\n" + bsd2, "Copyright (c) 2020 Someone"} {
		if !bytes.Contains(text, []byte(want)) {
			t.Errorf("notices lack %q", want)
		}
	}
	if bytes.Contains(text, []byte("GNU GENERAL")) {
		t.Error("notices hold the license of a package that is not linked")
	}
	again, err := collectFake(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(text, render(again)) {
		t.Error("the same sources in another folder gave other notices")
	}
}

func TestCollectFails(t *testing.T) {
	for name, c := range map[string]struct {
		changes map[string]string
		want    string
	}{
		"unknown":        {map[string]string{"dep/LICENSE": "Ask me first.\n"}, "dep LICENSE: unknown license"},
		"gpl":            {map[string]string{"dep/LICENSE": gpl}, "dep LICENSE: GPL is not allowed"},
		"nested gpl":     {map[string]string{"dep/used/COPYING": gpl}, "used/COPYING: GPL is not allowed"},
		"font license":   {map[string]string{"dep/LICENSE": ofl}, "fonts only"},
		"missing":        {map[string]string{"dep/LICENSE": "", "dep/used/LICENSE": ""}, "no license file"},
		"vendored bare":  {map[string]string{"web/static/vendor/LICENSES.txt": ""}, "no license file beside lib.js"},
		"vendored extra": {map[string]string{"web/static/vendor/other.js": "x"}, `no license section for "other"`},
		"font bare":      {map[string]string{"web/static/fonts/OFL.txt": ""}, "no license file beside a.woff2"},
		"minified":       {map[string]string{"web/static/x.min.js": "x"}, "no license file beside x.min.js"},
		"vendored gpl":   {map[string]string{"web/static/vendor/LICENSES.txt": "== lib-1\n" + gpl}, "GPL is not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := collectFake(t, c.changes)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestSPDX(t *testing.T) {
	sums := strings.Repeat("a", 64) + "  bonito_1.0.0_linux_amd64.tar.gz\n" + strings.Repeat("b", 64) + " *bonito_1.0.0_windows_amd64.zip\n"
	components := []component{
		{name: "example.com/dep", version: "v1.2.3", purl: "pkg:golang/example.com/dep@v1.2.3", licenses: []string{"ISC", "MIT"}},
		{name: "sq", version: "1", licenses: []string{publicDomain}, files: []noticeFile{{"L", "SQLite Is Public Domain\n"}}},
	}
	doc, err := spdx(components, "1.0.0", time.Unix(1700000000, 0).UTC(), sums, "example/bonito")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"spdxVersion", "dataLicense", "SPDXID", "name", "documentNamespace", "creationInfo", "packages", "relationships", "hasExtractedLicensingInfos"} {
		if fields[name] == nil {
			t.Errorf("no %s", name)
		}
	}
	if doc.SPDXVersion != "SPDX-2.3" || doc.DataLicense != "CC0-1.0" || doc.SPDXID != "SPDXRef-DOCUMENT" ||
		doc.CreationInfo.Created != "2023-11-14T22:13:20Z" || len(doc.CreationInfo.Creators) == 0 {
		t.Errorf("header: %+v", doc)
	}
	id := regexp.MustCompile(`^SPDXRef-[A-Za-z0-9.-]+$`)
	known := map[string]bool{doc.SPDXID: true}
	for _, p := range doc.Packages {
		if !id.MatchString(p.SPDXID) || known[p.SPDXID] || p.Name == "" || p.DownloadLocation == "" ||
			p.LicenseConcluded == "" || p.LicenseDeclared == "" || p.CopyrightText == "" || p.FilesAnalyzed {
			t.Errorf("package: %+v", p)
		}
		known[p.SPDXID] = true
	}
	for _, r := range doc.Relationships {
		if !known[r.Element] || !known[r.Related] || r.Type == "" {
			t.Errorf("relationship to nothing: %+v", r)
		}
	}
	if len(doc.Packages) != 5 || doc.Packages[4].Checksums[0].Value != strings.Repeat("b", 64) {
		t.Errorf("packages: %+v", doc.Packages)
	}
	want := "https://github.com/example/bonito/releases/download/v1.0.0/bonito_1.0.0_windows_amd64.zip"
	if got := doc.Packages[4].DownloadLocation; got != want || !strings.HasPrefix(doc.DocumentNamespace, "https://github.com/example/bonito/spdx/1.0.0-") {
		t.Errorf("addresses: %q, %q", got, doc.DocumentNamespace)
	}
	nowhere, err := spdx(components, "1.0.0", time.Unix(0, 0), sums, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := nowhere.Packages[4].DownloadLocation; got != "NOASSERTION" || strings.Contains(nowhere.DocumentNamespace, "github.com") {
		t.Errorf("addresses without a repository: %q, %q", got, nowhere.DocumentNamespace)
	}
	if _, err := spdx(components, "1.0.0", time.Unix(0, 0), "junk\n", ""); err == nil {
		t.Error("accepted a bad SHA256SUMS")
	}
}
