package merge

import (
	"strings"
	"testing"
)

func TestQuotedKeys(t *testing.T) {
	// A Python dictionary silently keeps the last of two equal keys.
	const start = "queues = {\n"
	const middle = "    'login': 'support',\n    'invoice': 'billing',\n"
	const end = "}\n"
	const base = start + middle + end
	for _, key := range []string{"default", "/refund", "card declined", "退回", "@source", ""} {
		t.Run("key="+key, func(t *testing.T) {
			first := "    '" + key + "': 'risk',\n"
			last := "    \"" + key + "\":\"billing\",\n"
			a, b := start+first+middle+end, start+middle+last+end
			for range 2 {
				got, why := merge("routes.py", []byte(base), []byte(a), []byte(b))
				if got != nil || !strings.HasPrefix(why, "Both added ") {
					t.Errorf("got %q (%s), want a duplicate key conflict", got, why)
				}
				a, b = b, a
			}
		})
	}
	const left = "    'default': 'risk',\n"
	const right = "    '/refund': 'billing',\n"
	both(t, "routes.py", base, start+left+middle+end, start+middle+right+end, start+left+middle+right+end)

	// The same key can be used in separate dictionaries.
	const second = "archive = {\n"
	const other = second + middle + end
	const field = "    '@source': 'billing',\n"
	const first = start + "    '@source': 'risk',\n" + middle + end
	const last = second + middle + field + end
	both(t, "routes.py", base+other, first+other, base+last, first+last)
}
