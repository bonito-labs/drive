package merge

import "testing"

func TestIncomparableKeys(t *testing.T) {
	for _, tc := range []struct{ name, file, base, a, b string }{
		{"offsets in records", "ops.jsonl", "{\"id\":\"a\",\"at\":\"2026-12-24T08:00:00+02:00\"}\n", "{\"id\":\"b\",\"at\":\"2026-12-24T10:00:00+02:00\"}\n", "{\"id\":\"c\",\"at\":\"2026-12-24T10:20:00+04:00\"}\n"},
		{"earlier offset", "ops.log", "2026-12-24T10:00:00+02:00 ready\n", "2026-12-24T10:10:00+03:00 launch\n", "2026-12-24T10:20:00+03:00 leave\n"},
		{"different clocks", "ops.jsonl", "{\"sent\":\"09:00\"}\n", "{\"sent\":\"09:10\"}\n", "{\"received\":\"09:05\"}\n"},
		{"nested identifiers", "chat.jsonl", "{\"room\":{\"id\":1},\"text\":\"hello\"}\n", "{\"room\":{\"id\":3},\"text\":\"ready?\"}\n", "{\"room\":{\"id\":2},\"text\":\"yes\"}\n"},
		{"unrelated keys", "orders.jsonl", "{\"id\":1}\n", "{\"id\":3}\n", "{\"sku\":2}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := checkMerge(t, tc.file, versions{tc.base, tc.base + tc.a, tc.base + tc.b}); ok {
				t.Fatalf("ambiguous additions merged:\n%s", got)
			}
		})
	}
}

func TestUniformLogZone(t *testing.T) {
	const base = "2026-12-24 01:00:00 UTC begin\n"
	const a, b = "2026-12-24 02:00:00 UTC prepare\n", "2026-12-24 03:00:00 UTC launch\n"
	if got, ok := checkMerge(t, "build.log", versions{base, base + b, base + a}); !ok || got != base+a+b {
		t.Fatalf("comparable times out of order: %q", got)
	}
}

func TestUniformNumericOffset(t *testing.T) {
	const base = "2026-12-24T01:00:00+02:00 begin\n"
	const a, b = "2026-12-24T02:00:00+02:00 prepare\n", "2026-12-24T03:00:00+02:00 launch\n"
	if got, ok := checkMerge(t, "build.log", versions{base, base + b, base + a}); !ok || got != base+a+b {
		t.Fatalf("comparable times out of order: %q", got)
	}
}
