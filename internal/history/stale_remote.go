package history

import (
	"context"

	"github.com/bonito-labs/drive/internal/api"
)

// staleScanner is a drive whose server can run StaleWith next to its history.
type staleScanner interface {
	// ScanStale decodes a StaleReply into reply. It returns false if the scan
	// has to be done here instead.
	ScanStale(ctx context.Context, folder string, limit int, all, coverage bool, reply any) (bool, error)
}

// StaleReply is a StaleReport on its way to a client. Many outputs can come
// from one commit or name the same input, so each of those is sent once.
type StaleReply struct {
	Outputs      []staleOutput `json:"outputs"` // never null
	Commits      []api.Commit  `json:"commits"`
	Inputs       []Input       `json:"inputs"`
	Hidden       int           `json:"hidden"`
	More         bool          `json:"more"`
	Checked      bool          `json:"checked"`
	AtLimit      bool          `json:"at_limit"`
	MissingHints bool          `json:"missing_hints"`
	Unresolved   []api.Entry   `json:"unresolved,omitempty"`
}

// staleOutput is an Origin that has changed.
type staleOutput struct {
	Entry  api.Entry `json:"entry"`
	Commit int       `json:"commit"` // place in Commits
	Inputs []int     `json:"inputs"` // places in Inputs
}

// Reply packs a report for ScanStale.
func (r StaleReport) Reply() StaleReply {
	p := StaleReply{
		Outputs: make([]staleOutput, len(r.Outputs)), Commits: []api.Commit{}, Inputs: []Input{},
		Hidden: r.Hidden, More: r.More, Checked: r.Checked, AtLimit: r.AtLimit, MissingHints: r.MissingHints, Unresolved: r.Unresolved,
	}
	commits, inputs := map[int64]int{}, map[Input]int{}
	for i, o := range r.Outputs {
		at, ok := commits[o.Entry.Rev]
		if !ok {
			at = len(p.Commits)
			commits[o.Entry.Rev] = at
			p.Commits = append(p.Commits, o.Commit)
		}
		out := staleOutput{o.Entry, at, make([]int, len(o.Inputs))}
		for k, in := range o.Inputs {
			at, ok := inputs[in]
			if !ok {
				at = len(p.Inputs)
				inputs[in] = at
				p.Inputs = append(p.Inputs, in)
			}
			out.Inputs[k] = at
		}
		p.Outputs[i] = out
	}
	return p
}

// report undoes Reply. It returns false if this is not a whole reply.
func (p StaleReply) report() (StaleReport, bool) {
	r := StaleReport{Hidden: p.Hidden, More: p.More, Checked: p.Checked, AtLimit: p.AtLimit, MissingHints: p.MissingHints, Unresolved: p.Unresolved}
	for _, out := range p.Outputs {
		if out.Commit < 0 || out.Commit >= len(p.Commits) {
			return StaleReport{}, false
		}
		o := Origin{Entry: out.Entry, Commit: p.Commits[out.Commit], Inputs: make([]Input, len(out.Inputs)), Changed: true}
		for k, at := range out.Inputs {
			if at < 0 || at >= len(p.Inputs) {
				return StaleReport{}, false
			}
			o.Inputs[k] = p.Inputs[at]
		}
		r.Outputs = append(r.Outputs, o)
	}
	return r, p.Outputs != nil
}

// staleNear leaves the scan to the server, which needs no request per output.
func staleNear(ctx context.Context, d api.Drive, opt StaleOptions) (StaleReport, bool, error) {
	near, ok := d.(staleScanner)
	if !ok {
		return StaleReport{}, false, nil
	}
	var reply StaleReply
	ok, err := near.ScanStale(ctx, opt.Folder, opt.Limit, opt.All, opt.RequireCoverage, &reply)
	if !ok || err != nil {
		return StaleReport{}, false, err
	}
	r, ok := reply.report()
	return r, ok, nil
}
