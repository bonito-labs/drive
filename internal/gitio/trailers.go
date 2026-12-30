package gitio

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/bonito-labs/drive/internal/names"
)

// Trailers is what an exported commit says about where it came from.
type Trailers struct {
	Seq                  int64
	Drive, User, Session string
}

// Add puts the trailers at the end of a message.
func (t Trailers) Add(message string) string {
	if message = strings.TrimRight(message, "\n"); message != "" {
		message += "\n\n"
	}
	message += fmt.Sprintf("Bonito-Commit: %d\nBonito-Drive: %s\nBonito-User: %s\n", t.Seq, t.Drive, t.User)
	if t.Session != "" {
		message += "Bonito-Session: " + t.Session + "\n"
	}
	return message
}

// Strip removes only a complete final paragraph in the format written by Add.
// Otherwise it returns the original message, including its trailing newlines.
func Strip(message string) (string, Trailers) {
	body := strings.TrimRight(message, "\n")
	at := strings.LastIndex(body, "\n\n")
	last := body
	if at >= 0 {
		last = body[at+2:]
	}
	lines := strings.SplitN(last, "\n", 5)
	if len(lines) < 3 || len(lines) > 4 {
		return message, Trailers{}
	}
	number, ok := strings.CutPrefix(lines[0], "Bonito-Commit: ")
	if !ok || number == "" || number[0] < '1' || number[0] > '9' {
		return message, Trailers{}
	}
	seq, err := strconv.ParseInt(number, 10, 64)
	if err != nil {
		return message, Trailers{}
	}
	t := Trailers{Seq: seq}
	if t.Drive, ok = strings.CutPrefix(lines[1], "Bonito-Drive: "); !ok || !trailerID(t.Drive) {
		return message, Trailers{}
	}
	// Updates from a draft's parent have a user line but no user or session.
	t.User, ok = strings.CutPrefix(lines[2], "Bonito-User: ")
	update := strings.HasPrefix(t.Drive, "dft_") && t.User == "" && len(lines) == 3
	if !ok || !update && !trailerID(t.User) {
		return message, Trailers{}
	}
	if len(lines) == 4 {
		t.Session, ok = strings.CutPrefix(lines[3], "Bonito-Session: ")
		if !ok || t.Session == "" || len(t.Session) > 200 || names.Line(t.Session) != t.Session {
			return message, Trailers{}
		}
	}
	if at < 0 {
		return "", t
	}
	return body[:at], t
}

func trailerID(s string) bool {
	return s != "" && !strings.ContainsFunc(s, unicode.IsSpace) && names.Text(s) == s
}
