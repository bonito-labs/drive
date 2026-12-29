package api

import "slices"

// Act is what a change does to one file or folder. A move is a delete at the
// old place and a create at the new one, and so is a rename.
type Act string

const (
	ActCreate Act = "create" // also what brings something back
	ActAppend Act = "append" // an edit that only adds to the end
	ActEdit   Act = "edit"
	ActDelete Act = "delete"
)

// Effect is what a rule does with a change. When the changes of one commit meet
// several, the strictest counts for all of it: refuse, then hold, then propose.
type Effect string

const (
	RuleAllow   Effect = "allow"
	RulePropose Effect = "propose" // it goes into a draft that a person accepts
	RuleHold    Effect = "hold"    // it waits for a person
	RuleRefuse  Effect = "refuse"
)

// Rule says what happens to some changes. The first rule that fits a change
// decides about it, and a change that none fits is allowed.
type Rule struct {
	ID     string      `json:"id"`              // the kind of a ready-made rule, or "own"
	Name   string      `json:"name,omitempty"`  // for people; a ready-made rule has its own
	Who    []TokenKind `json:"who,omitempty"`   // empty means agents and sandboxes
	What   []Act       `json:"what,omitempty"`  // empty means everything
	Where  []string    `json:"where,omitempty"` // "notes/" is all that is in notes; others are globs; empty means the whole drive
	Effect Effect      `json:"effect"`
}

const (
	MaxRules     = 100
	MaxRulePaths = 50 // in Where
)

// Rules are the rules of a drive, in the order they are tried.
type Rules struct {
	Rev   int64  `json:"rev"` // goes up with every change
	Rules []Rule `json:"rules"`
	// Always are rules that every drive has. They are tried after the others, so
	// that an earlier rule can allow what they stop. They depend on Shared.
	Always []Rule `json:"always,omitempty"`
	// Shared is whether more than one person can open the drive or is invited to it.
	Shared bool `json:"shared,omitempty"`
}

// HeldCommit is one commit of a hold. Its content can be read by its blocks.
type HeldCommit struct {
	Actor   Actor  `json:"actor"`
	Message string `json:"message,omitempty"`
	Ops     []Op   `json:"ops"`

	// Only for someone who can decide. A stale commit is skipped in full.
	// Otherwise Outcomes follows Ops. An unchanged folder can still lose
	// files inside it. Older servers send neither field.
	Stale    bool      `json:"stale,omitempty"`
	Outcomes []Outcome `json:"outcomes,omitempty"`
}

// Asked leaves out what a commit only expects, which is no change to decide about.
func Asked(ops []Op) []Op {
	return slices.DeleteFunc(slices.Clone(ops), hiddenOp)
}

func hiddenOp(op Op) bool {
	// Moving an entry to its own path only checks that it is still there.
	return op.Kind == OpExpect || op.Kind == OpMove && op.Path != "" && op.Path == op.To
}

// Preview pairs each visible change with its outcome in the trial. Leave out
// the trial entries themselves, whose new ids and revisions are provisional.
func (c *HeldCommit) Preview(ops []Op, done CommitResult) {
	c.Outcomes = make([]Outcome, 0, len(c.Ops))
	for i, op := range ops {
		if !hiddenOp(op) {
			c.Outcomes = append(c.Outcomes, done.Results[i].Outcome)
		}
	}
}
