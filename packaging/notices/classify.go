package main

import (
	"regexp"
	"strings"
)

const publicDomain = "LicenseRef-public-domain"

var notWords = regexp.MustCompile(`[^a-z0-9]+`)

// plain drops case, punctuation and line breaks, which vary between copies of
// the same license.
func plain(text string) string {
	return " " + strings.Trim(notWords.ReplaceAllString(strings.ToLower(text), " "), " ") + " "
}

// The titles and phrases of licenses that must not ship. Naming the GPL is not
// enough: the MPL does that.
var forbidden = []struct{ name, phrase string }{
	{"GPL", "gnu general public license version 2 june 1991"},
	{"GPL", "gnu general public license version 3 29 june 2007"},
	{"GPL", "under the terms of the gnu"},
	{"LGPL", "gnu lesser general public license version 2 1 february 1999"},
	{"LGPL", "gnu lesser general public license version 3 29 june 2007"},
	{"LGPL", "gnu library general public license version 2 june 1991"},
	{"AGPL", "gnu affero general public license version 3 19 november 2007"},
	{"GPL family", "spdx license identifier gpl"},
	{"GPL family", "spdx license identifier lgpl"},
	{"GPL family", "spdx license identifier agpl"},
	{"SSPL", "server side public license"},
	{"Business Source License", "business source license"},
	{"Commons Clause", "commons clause"},
	{"Elastic License", "elastic license"},
	{"EPL", "eclipse public license"},
	{"CDDL", "common development and distribution license"},
	{"EUPL", "european union public licence"},
	{"BSD-4-Clause", "all advertising materials mentioning"},
	{"non-commercial terms", "non commercial use only"},
	{"non-commercial terms", "noncommercial purposes only"},
	{"non-commercial terms", "creative commons attribution noncommercial"},
}

// refused names the first license in text that may not ship, or "".
func refused(text string) string {
	t := plain(text)
	for _, f := range forbidden {
		if strings.Contains(t, " "+f.phrase) {
			return f.name
		}
	}
	return ""
}

// classify returns the SPDX ids of the allowed licenses whose text is in text.
func classify(text string) []string {
	t := plain(text)
	has := func(phrases ...string) bool {
		for _, p := range phrases {
			if !strings.Contains(t, " "+p+" ") {
				return false
			}
		}
		return true
	}
	var ids []string
	if has("apache license version 2 0") && (has("grant of copyright license") || has("licensed under the apache license version 2 0")) {
		ids = append(ids, "Apache-2.0")
	}
	if has("redistribution and use in source and binary forms with or without modification are permitted provided that",
		"redistributions of source code must retain", "redistributions in binary form must reproduce") {
		if has("to endorse or promote products derived from this software") {
			ids = append(ids, "BSD-3-Clause")
		} else {
			ids = append(ids, "BSD-2-Clause")
		}
	}
	if has("permission to use copy modify and or distribute this software for any purpose with or without fee is hereby granted") {
		if has("provided that the above copyright notice and this permission notice appear in all copies") {
			ids = append(ids, "ISC")
		} else {
			ids = append(ids, "0BSD")
		}
	}
	if has("permission is hereby granted free of charge to any person obtaining a copy",
		"the above copyright notice and this permission notice", "the software is provided as is") {
		ids = append(ids, "MIT")
	}
	if has("mozilla public license version 2 0", "covered software") {
		ids = append(ids, "MPL-2.0")
	}
	if has("sil open font license version 1 1", "permission conditions") {
		ids = append(ids, "OFL-1.1")
	}
	if has("this is free and unencumbered software released into the public domain") {
		ids = append(ids, "Unlicense")
	}
	// Many licenses mention the public domain in passing, so this counts only
	// for a text that is nothing else.
	if len(ids) == 0 && (has("is public domain") || has("dedicated to the public domain") ||
		has("released into the public domain") || has("placed in the public domain")) {
		ids = append(ids, publicDomain)
	}
	return ids
}
