package gitio

import (
	"fmt"
	"strconv"
	"strings"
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

// Strip takes the trailers off a message. A message without them is left as it is.
func Strip(message string) (string, Trailers) {
	body := strings.TrimRight(message, "\n")
	at := strings.LastIndex(body, "\n\n")
	last := body
	if at >= 0 {
		last = body[at+2:]
	}
	var t Trailers
	for line := range strings.SplitSeq(last, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		switch {
		case ok && key == "Bonito-Commit":
			t.Seq, _ = strconv.ParseInt(value, 10, 64)
		case ok && key == "Bonito-Drive":
			t.Drive = value
		case ok && key == "Bonito-User":
			t.User = value
		case ok && key == "Bonito-Session":
			t.Session = value
		default:
			return message, Trailers{}
		}
	}
	if t.Seq <= 0 {
		return message, Trailers{}
	}
	if at < 0 {
		return "", t
	}
	return body[:at], t
}
