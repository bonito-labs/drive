package merge

import "testing"

func TestMarkdownInlineHeadingLinks(t *testing.T) {
	const head = "Pack a bag.\n"
	const old, renamed = "\n## Install\n", "\n## Remove\n"
	const base, other = head + old, head + renamed
	const plain = "See [steps](#install).\n"
	for _, line := range []string{
		`See [steps](#install "details").`,
		"See [steps](<#install>).",
		"See [steps](#install 'details').",
		"See [steps](#install (details)).",
		`See [steps](<#install> "details").`,
	} {
		add := line + "\n"
		both(t, "guide.md", base, other, head+add+old, "")
		// Adding a title or brackets leaves the existing use count alone.
		both(t, "guide.md", head+plain+old, head+plain+renamed, head+add+old, head+add+renamed)
		// Removing the old link must not hide the new plain link.
		both(t, "guide.md", add+base, add+other, head+plain+old, "")
	}
	for _, line := range []string{
		`See [steps](#other "details").`,
		`See [steps](guide.md#install "details").`,
		"See [steps](<https://example.org/#install>).",
		`See [steps](#install "unfinished).`,
		"See [steps](<#install).",
		`See \[steps](#install "details").`,
		"See `[steps](<#install>)`.",
		"See ![steps](<#install>).",
		"<!-- [steps](<#install>) -->",
		"<!--\nSee [steps](<#install>).\n-->",
		"<pre>\nSee [steps](<#install>).\n</pre>",
		"`Example\nSee [steps](<#install>).\nEnd`",
		`See [example](/help "Try [steps](<#install>)").`,
		"~~~\n[steps](<#install>)\n~~~",
	} {
		add := line + "\n"
		both(t, "guide.md", base, other, head+add+old, head+add+renamed)
	}
}
