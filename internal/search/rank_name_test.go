package search_test

import "testing"

func TestRankExactDeveloperFileName(t *testing.T) {
	_, src := drive(t,
		"src/UserProfile.tsx", "export default function UserProfile() { return <main/> }",
		"src/UserProfile.test.tsx", "import UserProfile from './UserProfile'; render(<UserProfile/>);",
		"web/package.json", `{"scripts":{"build":"vite build"}}`,
		"docs/package-json.md", "Edit package.json and commit package.json with the lockfile.",
	)
	find := both(t, src)
	for query, want := range map[string]string{
		"UserProfile":  "src/UserProfile.tsx",
		"package.json": "web/package.json",
	} {
		if got := paths(find(query)); len(got) != 2 || got[0] != want {
			t.Errorf("%q: got %v, want %s first and both hits retained", query, got, want)
		}
	}
}
