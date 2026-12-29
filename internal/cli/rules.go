package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/rules"
)

func init() {
	registerFiles("rules", "Say what agents may change, and where", `Usage: bonito rules [COMMAND]

  bonito rules                              show the rules of a drive
  bonito rules add append-only logs/        agents only add to files in logs
  bonito rules add never-delete             agents never delete, anywhere
  bonito rules add steering                 agents ask before changing CLAUDE.md,
                                            .vscode/tasks.json, .envrc and others
                                            that agents and programs follow
  bonito rules add steering-off             agents change those without asking
  bonito rules add --at 1 free scratch/     try this rule before the others
  bonito rules remove 2                     take the second rule away

The first rule that fits a change decides about it. Without one it is allowed.
People are not limited, unless a rule of your own says so. Sandboxes ask before
changing what agents and programs follow, and in a drive that more than one
person can open or is invited to, agents do too.
bonito rules add --help lists the ready-made rules.

`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) > 0 {
				return Usagef("there is no %q. Run bonito rules --help.", oneLine(args[0]))
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			list, err := d.Rules(ctx)
			if err != nil {
				return err
			}
			return c.showRules(list)
		}
	})
	registerFiles("rules add", "Add a rule to a drive", addRuleUsage(), func(flags *flag.FlagSet) fileRun {
		who := flags.String("who", "", "")
		what := flags.String("what", "", "")
		effect := flags.String("effect", "", "")
		name := flags.String("name", "", "")
		at := flags.Int("at", 0, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			rule := api.Rule{ID: rules.Own, Name: *name, Effect: api.Effect(*effect)}
			if *effect == "" {
				if len(args) == 0 {
					return Usagef("give a ready-made rule, or --effect for one of your own. Run bonito rules add --help.")
				}
				rule.ID, args = args[0], args[1:]
				if !slices.ContainsFunc(rules.Ready, func(r api.Rule) bool { return r.ID == rule.ID }) {
					return Usagef("%q is not a ready-made rule. Run bonito rules add --help.", oneLine(rule.ID))
				}
				if *what != "" || *name != "" {
					return Usagef("a ready-made rule has its own name and says what it is about. Use --effect to make one of your own.")
				}
			}
			for _, kind := range splitList(*who) {
				of, ok := map[string]api.TokenKind{"people": api.DeviceToken, "agents": api.AgentToken, "sandboxes": api.SandboxToken}[kind]
				if !ok {
					return Usagef("--who takes agents, sandboxes and people, not %q.", oneLine(kind))
				}
				rule.Who = append(rule.Who, of)
			}
			for _, act := range splitList(*what) {
				rule.What = append(rule.What, api.Act(act))
			}
			if err := c.each(ctx, args); err != nil {
				return err
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			for _, arg := range args {
				place, err := placeOf(ctx, d, arg)
				if err != nil {
					return err
				}
				if place == "" && len(args) > 1 {
					return Usagef("/ is the whole drive, so give no other place.")
				}
				if place != "" {
					rule.Where = append(rule.Where, place)
				}
			}
			if err := rules.Check(&rule); err != nil {
				return err
			}
			return c.changeRules(ctx, d, func(list []api.Rule) ([]api.Rule, error) {
				if rules.AboutSteering(rule) && *who == "" {
					// One turns the other off, whichever was first.
					list = slices.DeleteFunc(list, func(r api.Rule) bool { return rules.AboutSteering(r) && r.ID != rule.ID })
				}
				if !c.given("at") {
					return append(list, rule), nil
				}
				if *at < 1 || *at > len(list)+1 {
					return nil, Usagef("--at needs a number from 1 to %d.", len(list)+1)
				}
				return slices.Insert(list, *at-1, rule), nil
			})
		}
	})
	registerFiles("rules remove", "Take a rule away", `Usage: bonito rules remove NUMBER

  bonito rules remove 2

bonito rules shows the numbers.

`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) != 1 {
				return Usagef("give the number of one rule. bonito rules shows them.")
			}
			n, err := strconv.Atoi(args[0])
			if err != nil {
				return Usagef("%q is not a number. bonito rules shows them.", oneLine(args[0]))
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			return c.changeRules(ctx, d, func(list []api.Rule) ([]api.Rule, error) {
				if n < 1 || n > len(list) {
					return nil, Usagef("there is no rule %d. bonito rules shows them.", n)
				}
				return slices.Delete(list, n-1, n), nil
			})
		}
	})
}

func addRuleUsage() string {
	var b strings.Builder
	b.WriteString(`Usage: bonito rules add [--at N] [--who WHO] RULE [PLACE...]
       bonito rules add --effect EFFECT [--what WHAT] [--who WHO] [--name NAME] [PLACE...]

  bonito rules add never-delete legal/ '*.pdf'
  bonito rules add --effect hold --who sandboxes --what edit,delete src/

Ready-made rules:
`)
	for _, r := range rules.Ready {
		fmt.Fprintf(&b, "  %-14s%s\n", r.ID, r.Name)
	}
	b.WriteString(`
A PLACE is a folder, a file or a pattern. A name without a slash fits at any
depth, such as '*.pdf'. ** crosses folders. Without a place it is the whole drive.
A move counts as a delete where the file was and a create where it goes.

  --at N           put the rule there in the order; the first that fits decides
  --who WHO        agents, sandboxes or people, with commas (default agents,sandboxes)
  --what WHAT      create, append, edit or delete, with commas (default all)
  --effect EFFECT  allow, propose, hold (a person has to approve) or refuse
  --name NAME      what to call it
`)
	return b.String()
}

func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

// placeOf turns what was typed into a place of a rule. The whole drive is "".
func placeOf(ctx context.Context, d api.Drive, arg string) (string, error) {
	p, err := drivePath(arg)
	if err != nil || p == "" || strings.ContainsAny(p, "*?[") {
		return p, err
	}
	e, err := d.Stat(ctx, p)
	switch {
	case err == nil && e.Kind == api.Folder:
		return e.Path + "/", nil
	case err == nil:
		return e.Path, nil
	case api.CodeOf(err) != api.CodeNotFound:
		return "", err
	case strings.HasSuffix(arg, "/"):
		return p + "/", nil
	case strings.LastIndex(path.Base(p), ".") > 0:
		return p, nil // a file that may come
	}
	return "", Usagef("there is no %s. For a folder that is not there yet type %s/, and for a file '%s*'.", oneLine(p), oneLine(p), oneLine(p))
}

func (c *fileCall) changeRules(ctx context.Context, d api.Drive, change func([]api.Rule) ([]api.Rule, error)) error {
	for try := 0; ; try++ {
		list, err := d.Rules(ctx)
		if err != nil {
			return err
		}
		if list.Rules, err = change(list.Rules); err != nil {
			return err
		}
		list, err = d.SetRules(ctx, api.Rules{Rev: list.Rev, Rules: list.Rules})
		if api.CodeOf(err) == api.CodeStale && try < 3 && !c.given("at") && c.flags.Name() == "rules add" {
			continue
		}
		if err != nil {
			return err
		}
		return c.showRules(list)
	}
}

func (c *fileCall) showRules(list api.Rules) error {
	if c.json {
		return c.printJSON(list)
	}
	out := c.buffered()
	for i, r := range list.Rules {
		fmt.Fprintf(out, "%d. %s\n", i+1, oneLine(rules.Title(r)))
		if r.ID == rules.Own && r.Name != "" {
			r.Name = ""
			fmt.Fprintf(out, "   %s\n", oneLine(rules.Title(r)))
		} else if r.ID != rules.Own && len(r.Who) > 0 {
			fmt.Fprintf(out, "   only for %s\n", oneLine(rules.Who(r)))
		}
	}
	if len(list.Rules) == 0 {
		fmt.Fprintln(out, "This drive has no rules of its own. bonito rules add --help shows some.")
	}
	if len(list.Always) > 0 {
		sayAlways(out, list)
	}
	return out.Flush()
}

// sayAlways says who has to ask before changing what steers agents, and why.
func sayAlways(w io.Writer, list api.Rules) {
	const files = "what agents and programs follow, such as CLAUDE.md, .vscode/tasks.json and .envrc"
	decided := slices.ContainsFunc(list.Rules, rules.AboutSteering)
	switch {
	case decided:
		fmt.Fprintf(w, "Unless a rule above says otherwise, sandboxes ask before changing %s.\n", files)
	case list.Shared:
		fmt.Fprintf(w, "More than one person can open this drive or is invited to it. So agents and sandboxes ask before changing %s.\nTo let agents do it without asking: bonito rules add steering-off\n", files)
	default:
		fmt.Fprintf(w, "Only one person can open this drive. So agents change %s, without asking. Sandboxes ask.\nTo make agents ask too: bonito rules add steering\n", files)
	}
}
