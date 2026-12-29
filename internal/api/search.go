package api

const (
	// MaxHits is the most files one ranked search returns.
	MaxHits = 100
	// MaxHitLines is the most lines it shows of each.
	MaxHitLines = 5
)

// SearchOptions is a ranked search for words. Every file that has one of the
// words is an answer, and those that have all of them come first. A file without
// the words in "double quotes", one after another, or with a -word is left out.
// Case, accents and common English endings do not matter.
type SearchOptions struct {
	Query  string `json:"query"`
	Folder string `json:"folder,omitempty"`
	Glob   string `json:"glob,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// Hit is one file, with the lines that say most about the query.
type Hit struct {
	Path  string    `json:"path"`
	ID    string    `json:"id"`
	Rev   int64     `json:"rev"`
	Score float64   `json:"score"` // compares only with others of the same search
	Lines []HitLine `json:"lines,omitempty"`
	// Format is set when the text was taken out of a document such as a PDF:
	// "docx", "pptx", "xlsx" or "pdf". Lines then count in that text.
	Format string `json:"format,omitempty"`
}

// HitLine is a line or, when it is long, the part of it with the words.
type HitLine struct {
	Line  int    `json:"line"` // from 1
	Text  string `json:"text"`
	Place string `json:"place,omitempty"` // in a document, such as "page 3" or "Budget!B7"
}

// SearchPage is the answer to a ranked search.
type SearchPage struct {
	Hits  []Hit `json:"hits"`
	Total int   `json:"total"` // files that matched, also those past Limit
	// More is set when there may be more than Total. The hits are the best all
	// the same if Complete is set.
	More bool `json:"more,omitempty"`
	// Complete is false when the time ran out before every file was looked at.
	Complete bool `json:"complete"`
	// Unread counts files whose text could not be had: a damaged or locked
	// document, a scan without text, or one that is too large. Files that hold
	// no text by nature, such as images, do not count.
	Unread int `json:"unread,omitempty"`
}
