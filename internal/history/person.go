package history

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Person finds who is meant by a name, a token label, "Name (label)" or a user
// id, among those who changed something since a time. When it is none of these,
// the first words of a label will do, such as claude for "Claude Code on studio".
func Person(ctx context.Context, d api.Drive, text string, since *time.Time) (user, label string, err error) {
	type key struct{ user, label string }
	found, begins, all := map[key]string{}, map[key]string{}, map[string]bool{}
	words := strings.ToLower(strings.ReplaceAll(text, "-", " ")) + " "
	for before := int64(0); ; {
		page, err := visibleHistory(ctx, d, api.HistoryOptions{Before: before, ForWriters: true, Since: since})
		if err != nil {
			return "", "", err
		}
		writers := page.Writers
		for _, c := range page.Changes {
			if since == nil || !c.Time.Before(*since) {
				writers = append(writers, c.Entry.Actor)
			}
		}
		for _, a := range writers {
			switch {
			case a.User == text || strings.EqualFold(a.Name, text):
				found[key{a.User, ""}] = a.Name + " [" + a.User + "]"
			case a.Label != "" && (strings.EqualFold(a.Label, text) || strings.EqualFold(who(a), text)):
				found[key{a.User, a.Label}] = who(a)
			default:
				all[who(a)] = true
				if strings.HasPrefix(strings.ToLower(strings.ReplaceAll(a.Label, "-", " ")), words) {
					begins[key{a.User, a.Label}] = who(a)
				}
			}
		}
		// A clock correction can leave a matching author on an older page.
		if !page.More {
			break
		}
		before = page.Next
	}
	if len(found) == 0 {
		found = begins
	}
	if len(found) == 0 {
		others := ""
		if names := slices.Sorted(maps.Keys(all)); len(names) > 10 {
			others = fmt.Sprintf(" %s and %d more did.", strings.Join(names[:10], ", "), len(names)-10)
		} else if len(names) > 0 {
			others = fmt.Sprintf(" %s did.", strings.Join(names, ", "))
		}
		return "", "", api.Errorf(api.CodeNotFound, "Nobody called %q changed anything in that time.%s", text, others)
	}
	if len(found) > 1 {
		// A name and token label can be reused after someone renames their account.
		counts := map[string]int{}
		for _, name := range found {
			counts[name]++
		}
		var names []string
		for k, name := range found {
			if counts[name] > 1 && k.user != "" {
				name += " [" + k.user + "]"
			}
			names = append(names, name)
		}
		slices.Sort(names)
		return "", "", api.Errorf(api.CodeInvalid, "%q could be %s. Say which.", text, strings.Join(names, " or "))
	}
	for k := range found {
		user, label = k.user, k.label
	}
	return user, label, nil
}
